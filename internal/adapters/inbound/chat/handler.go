// Package chat atiende el WebSocket de la app.
package chat

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/jalocompany/orbit/internal/core/ports"
	"github.com/jalocompany/orbit/internal/core/protocol"
)

// Códigos de cierre propios. Ver «Cierre de la conexión» en el contrato.
const (
	statusTokenExpired websocket.StatusCode = 4401
	statusUnresponsive websocket.StatusCode = 4408
	statusRateLimited  websocket.StatusCode = 4429
)

const (
	maxFrame = 16 << 10
	maxText  = 2000
)

// Config son los tiempos y límites de una conexión.
type Config struct {
	PingInterval time.Duration
	PongTimeout  time.Duration
	WriteTimeout time.Duration
	// Queue es cuántos eventos sin leer se guardan antes de cerrar.
	Queue int
	// Rate y Burst limitan los eventos que manda cada persona.
	Rate  rate.Limit
	Burst int
	// Strikes es cuántos rate_limited seguidos se toleran antes de cerrar.
	Strikes int
}

// DefaultConfig son los valores de verdad; las pruebas usan otros más cortos. La ráfaga deja
// reenviar de una vez lo que quedó pendiente sin conexión.
func DefaultConfig() Config {
	return Config{
		PingInterval: 30 * time.Second, PongTimeout: 10 * time.Second, WriteTimeout: 10 * time.Second,
		Queue: 128, Rate: 2, Burst: 20, Strikes: 10,
	}
}

// Handler abre las conexiones.
type Handler struct {
	hub    *Hub
	tokens ports.TokenVerifier
	store  ports.MessageStore
	bus    ports.Bus
}

// NewHandler conecta las piezas y pone al hub a escuchar el bus.
func NewHandler(hub *Hub, tokens ports.TokenVerifier, store ports.MessageStore, bus ports.Bus) *Handler {
	bus.Subscribe(hub.Deliver)
	return &Handler{hub: hub, tokens: tokens, store: store, bus: bus}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	// El token solo se acepta en la cabecera: las URL quedan en los registros.
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "bearer") || token == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	who, err := h.tokens.Verify(ctx, token)
	switch {
	case errors.Is(err, ports.ErrKeysUnavailable):
		// Un 401 haría que la app renueve un token que quizá sirve.
		slog.ErrorContext(ctx, "token not checked", "error", err)
		http.Error(w, "Service Unavailable", http.StatusServiceUnavailable)
		return
	case err != nil:
		slog.WarnContext(ctx, "token rejected", "error", err)
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	// Cualquier origen: sin cookies, otra página no puede conectarse en nombre de nadie.
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		slog.WarnContext(ctx, "websocket not accepted", "error", err)
		return
	}
	cfg := h.hub.cfg
	c := &conn{
		id: uuid.NewString(), userID: who.UserID, ws: ws, cfg: cfg, store: h.store, bus: h.bus,
		out: make(chan []byte, cfg.Queue), inbox: make(chan protocol.Send, cfg.Burst),
	}
	// Antes de registrarse, para que siempre sea el primer evento.
	c.system(ctx, protocol.EventReady, protocol.Ready{UserID: who.UserID, ExpiresAt: who.ExpiresAt.UTC()})
	if !h.hub.add(c) {
		_ = ws.Close(websocket.StatusGoingAway, "restart")
		return
	}
	defer h.hub.remove(c)
	start := time.Now()
	slog.InfoContext(ctx, "device connected", "user_id", c.userID, "connection_id", c.id)
	c.serve(ctx, who.ExpiresAt)
	slog.InfoContext(ctx, "device disconnected", "user_id", c.userID, "connection_id", c.id,
		"reason", c.reason, "duration_ms", time.Since(start).Milliseconds())
}
