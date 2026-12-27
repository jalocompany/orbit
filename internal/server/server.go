// Package server arma Orbit y maneja su arranque y apagado.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/jalocompany/orbit/internal/adapters/inbound/chat"
	"github.com/jalocompany/orbit/internal/adapters/inbound/internalapi"
	"github.com/jalocompany/orbit/internal/adapters/outbound/bus"
	"github.com/jalocompany/orbit/internal/adapters/outbound/coreapi"
	"github.com/jalocompany/orbit/internal/adapters/outbound/jwks"
	"github.com/jalocompany/orbit/internal/core/auth"
	"github.com/jalocompany/orbit/internal/core/ports"
	"github.com/jalocompany/orbit/internal/core/settings"
)

const (
	// shutdownTimeout deja terminar de guardar lo recibido. Debe caber en el
	// stop_grace_period del compose.
	shutdownTimeout = 15 * time.Second
	healthTimeout   = 3 * time.Second
	healthCache     = 5 * time.Second
)

// Orbit es el servicio completo.
type Orbit struct {
	// Public atiende a la app. Internal, a core-api.
	Public, Internal http.Handler

	hub *chat.Hub
	bus ports.Bus
}

// New conecta las piezas.
func New(cfg settings.Config, limits chat.Config) (*Orbit, error) {
	events, err := bus.New(cfg.EVENT_BUS)
	if err != nil {
		return nil, err
	}
	keys := jwks.New(cfg.CORE_API_URL + "/api/v1/auth/jwks.json")
	store := coreapi.New(cfg.CORE_API_MESSAGES_URL, cfg.MESSAGING_API_KEY)
	hub := chat.NewHub(limits)

	public := http.NewServeMux()
	public.Handle("GET /v1/chat", chat.NewHandler(hub, auth.NewVerifier(keys, cfg.JWT_ISSUER, cfg.JWT_AUDIENCE), store, events))
	public.Handle("GET /health", &health{checks: map[string]func(context.Context) error{
		"bus":             func(context.Context) error { return events.Health() },
		"core_api":        store.Health,
		"core_api_tokens": keys.Health,
	}})
	// /live solo dice que el proceso responde: reiniciar Orbit no arregla a core-api.
	public.HandleFunc("GET /live", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	internal := http.NewServeMux()
	internal.Handle("POST /internal/v1/events", internalapi.Events(cfg.ORBIT_API_KEY, events))
	return &Orbit{Public: public, Internal: internal, hub: hub, bus: events}, nil
}

// Close avisa a los clientes que reconecten y deja de entregar.
func (o *Orbit) Close(ctx context.Context) error {
	return errors.Join(o.hub.Close(ctx), o.bus.Close())
}

// Run atiende hasta que se cancele ctx y apaga en orden.
func Run(ctx context.Context, cfg settings.Config) error {
	orbit, err := New(cfg, chat.DefaultConfig())
	if err != nil {
		return err
	}
	servers := []*http.Server{newServer(cfg.PORT, orbit.Public), newServer(cfg.INTERNAL_PORT, orbit.Internal)}
	failed := make(chan error, len(servers))
	for _, s := range servers {
		listener, err := net.Listen("tcp", s.Addr)
		if err != nil {
			return err
		}
		go func() { failed <- s.Serve(listener) }()
	}
	slog.InfoContext(ctx, "orbit ready", "port", cfg.PORT, "internal_port", cfg.INTERNAL_PORT, "event_bus", cfg.EVENT_BUS)
	select {
	case err := <-failed:
		return err
	case <-ctx.Done():
	}
	slog.InfoContext(ctx, "shutting down")
	timeout, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	// Shutdown deja de aceptar conexiones, pero no toca los WebSocket: los cierra Orbit.
	var wg sync.WaitGroup
	for _, s := range servers {
		wg.Go(func() { _ = s.Shutdown(timeout) })
	}
	err = orbit.Close(timeout)
	wg.Wait()
	return err
}

func newServer(port int, handler http.Handler) *http.Server {
	// Los plazos no afectan a los WebSocket: al abrirse dejan de ser del servidor HTTP.
	return &http.Server{
		Addr: fmt.Sprintf(":%d", port), Handler: handler,
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second, IdleTimeout: 120 * time.Second,
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelWarn),
	}
}

// health responde 200 si Orbit puede hacer su trabajo y 503 si no. Guarda el resultado unos
// segundos, porque la ruta es pública.
type health struct {
	checks map[string]func(context.Context) error

	mu      sync.Mutex
	checked time.Time
	status  int
	body    []byte
}

func (h *health) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, body := h.check(r.Context())
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (h *health) check(ctx context.Context) (int, []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if time.Since(h.checked) < healthCache {
		return h.status, h.body
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), healthTimeout)
	defer cancel()
	answer := map[string]string{"status": "ok"}
	h.status = http.StatusOK
	for name, check := range h.checks {
		answer[name] = "ok"
		if err := check(ctx); err != nil {
			slog.ErrorContext(ctx, "health check failed", "check", name, "error", err)
			answer[name], answer["status"], h.status = "unavailable", "unavailable", http.StatusServiceUnavailable
		}
	}
	h.body, _ = json.Marshal(answer)
	h.checked = time.Now()
	return h.status, h.body
}
