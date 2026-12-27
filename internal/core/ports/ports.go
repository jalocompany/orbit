// Package ports son las interfaces entre el chat y lo que lo rodea.
package ports

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jalocompany/orbit/internal/core/protocol"
)

// Identity es lo que Orbit sabe de quien se conecta.
type Identity struct {
	UserID    int64
	ExpiresAt time.Time
}

// ErrKeysUnavailable dice que no se pudo consultar con qué llaves firma core-api, así que no se
// sabe si el token vale.
var ErrKeysUnavailable = errors.New("signing keys are unavailable")

// TokenVerifier valida el access token de core-api.
type TokenVerifier interface {
	Verify(ctx context.Context, token string) (Identity, error)
}

// Outgoing es un mensaje por guardar.
type Outgoing struct {
	SenderID int64
	TraceID  string
	protocol.Send
}

// Saved es un mensaje guardado y a quién entregarlo.
type Saved struct {
	Message      json.RawMessage `json:"message"`
	RecipientIDs []int64         `json:"recipient_ids"`
}

// MessageStore guarda los mensajes. Si no lo guardó, el error es un *protocol.Error.
type MessageStore interface {
	Save(ctx context.Context, message Outgoing) (Saved, error)
}

// Delivery es un evento ya serializado y a quién va.
type Delivery struct {
	UserIDs []int64
	// ExceptConn es la conexión que no lo recibe: la que envió el mensaje.
	ExceptConn string
	Frame      []byte
}

// Bus lleva cada entrega a todas las instancias de Orbit.
type Bus interface {
	Publish(ctx context.Context, delivery Delivery) error
	// Subscribe registra a quien entrega. No debe bloquear.
	Subscribe(deliver func(Delivery))
	// Health falla si el bus no puede entregar.
	Health() error
	Close() error
}
