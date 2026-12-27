// Package internalapi son las rutas que core-api llama por la red interna.
package internalapi

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/jalocompany/orbit/internal/core/ports"
	"github.com/jalocompany/orbit/internal/core/protocol"
)

const (
	maxUsers = 500
	maxData  = 4 << 10
	maxBody  = 32 << 10 // 500 ids y la data caben de sobra.
)

// eventName es como "notification.created".
var eventName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}\.[a-z][a-z0-9_]{0,31}$`)

// reserved son los eventos que solo manda el propio chat.
var reserved = map[string]bool{
	protocol.EventSend: true, protocol.EventNew: true, protocol.EventAck: true, protocol.EventReady: true,
}

type event struct {
	Event   string          `json:"event"`
	UserIDs []int64         `json:"user_ids"`
	Data    json.RawMessage `json:"data"`
}

// Events atiende POST /internal/v1/events: entrega un evento silencioso.
func Events(key string, bus ports.Bus) http.Handler {
	want := sha256.Sum256([]byte(key))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		log := slog.With("trace_id", r.Header.Get("X-Trace-ID"))
		got := sha256.Sum256([]byte(r.Header.Get("X-API-Key")))
		if key == "" || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			log.WarnContext(ctx, "event rejected", "reason", "bad_api_key")
			fail(w, http.StatusUnauthorized, "not_authenticated", "Llave incorrecta.")
			return
		}
		e, err := decode(http.MaxBytesReader(w, r.Body, maxBody))
		if err != nil {
			log.WarnContext(ctx, "event rejected", "reason", err.Error())
			fail(w, http.StatusBadRequest, "invalid", err.Error())
			return
		}
		// El tipo lo pone Orbit: por aquí no puede salir un mensaje del chat.
		frame, err := protocol.Encode(protocol.TypeSilent, e.Event, e.Data)
		if err == nil {
			err = bus.Publish(ctx, ports.Delivery{UserIDs: e.UserIDs, Frame: frame})
		}
		if err != nil {
			log.ErrorContext(ctx, "event not delivered", "event", e.Event, "error", err)
			fail(w, http.StatusServiceUnavailable, "unavailable", "Orbit no puede entregar ahora.")
			return
		}
		log.InfoContext(ctx, "event accepted", "event", e.Event, "users", len(e.UserIDs))
		w.WriteHeader(http.StatusAccepted)
	})
}

// decode lee y valida el cuerpo. Sus errores no repiten lo recibido.
func decode(body io.Reader) (event, error) {
	var e event
	decoder := json.NewDecoder(body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&e); err != nil {
		return e, errors.New("the body is not valid")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return e, errors.New("the body is not valid")
	}
	if !eventName.MatchString(e.Event) || reserved[e.Event] {
		return e, errors.New("event is not valid")
	}
	if len(e.UserIDs) == 0 || len(e.UserIDs) > maxUsers {
		return e, errors.New("user_ids must have from 1 to 500 ids")
	}
	for _, id := range e.UserIDs {
		if id <= 0 {
			return e, errors.New("user_ids is not valid")
		}
	}
	if len(e.Data) == 0 || e.Data[0] != '{' || len(e.Data) > maxData {
		return e, errors.New("data must be an object of up to 4 KB")
	}
	return e, nil
}

// fail responde con el formato de errores de core-api.
func fail(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"status": status, "errors": []any{map[string]any{"code": code, "message": message, "param": nil}},
	})
}
