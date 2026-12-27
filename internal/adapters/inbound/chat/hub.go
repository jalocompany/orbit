package chat

import (
	"context"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/time/rate"

	"github.com/jalocompany/orbit/internal/core/ports"
)

// Hub sabe qué dispositivos tiene conectados cada persona en esta instancia.
type Hub struct {
	cfg Config

	mu      sync.RWMutex
	users   map[int64]*user
	closing bool
	active  sync.WaitGroup
}

type user struct {
	conns map[string]*conn
	// limiter es de la persona, no de la conexión: abrir más no da más mensajes.
	limiter *rate.Limiter
}

// NewHub crea el registro de conexiones.
func NewHub(cfg Config) *Hub {
	return &Hub{cfg: cfg, users: map[int64]*user{}}
}

// Deliver entrega un evento a los dispositivos conectados de cada destinatario. Nunca espera
// a un cliente: el que no lee a tiempo se desconecta.
func (h *Hub) Deliver(d ports.Delivery) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	seen := make(map[int64]bool, len(d.UserIDs))
	for _, id := range d.UserIDs {
		u := h.users[id]
		if u == nil || seen[id] {
			continue
		}
		seen[id] = true
		for _, c := range u.conns {
			if c.id != d.ExceptConn {
				c.enqueue(d.Frame)
			}
		}
	}
}

// add registra una conexión, o devuelve false si Orbit se está apagando.
func (h *Hub) add(c *conn) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return false
	}
	u := h.users[c.userID]
	if u == nil {
		u = &user{conns: map[string]*conn{}, limiter: rate.NewLimiter(h.cfg.Rate, h.cfg.Burst)}
		h.users[c.userID] = u
	}
	u.conns[c.id] = c
	c.limiter = u.limiter
	h.active.Add(1)
	return true
}

func (h *Hub) remove(c *conn) {
	defer h.active.Done()
	h.mu.Lock()
	defer h.mu.Unlock()
	u := h.users[c.userID]
	delete(u.conns, c.id)
	if len(u.conns) > 0 {
		return
	}
	// El límite se conserva hasta que se recupera: reconectar no lo reinicia.
	refill := time.Duration(float64(h.cfg.Burst) / float64(h.cfg.Rate) * float64(time.Second))
	time.AfterFunc(refill, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.users[c.userID] == u && len(u.conns) == 0 && u.limiter.Tokens() >= float64(h.cfg.Burst) {
			delete(h.users, c.userID)
		}
	})
}

// Close avisa a todos que Orbit se reinicia y espera a que se terminen de guardar los
// mensajes ya recibidos, hasta que venza ctx.
func (h *Hub) Close(ctx context.Context) error {
	h.mu.Lock()
	h.closing = true
	for _, u := range h.users {
		for _, c := range u.conns {
			go c.close(websocket.StatusGoingAway, "restart")
		}
	}
	h.mu.Unlock()
	done := make(chan struct{})
	go func() { h.active.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
