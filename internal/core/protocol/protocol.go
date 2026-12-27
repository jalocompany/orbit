// Package protocol define los eventos que Orbit y la app se mandan por el WebSocket.
// El contrato completo está en docs/contrato-chat.md.
package protocol

import (
	"encoding/json"
	"time"
)

// Type es la categoría de un evento: lo primero que mira la app.
type Type string

const (
	TypeMessage Type = "message"
	TypeSilent  Type = "silent"
	TypeSystem  Type = "system"
)

const (
	EventSend  = "message.send"
	EventNew   = "message.new"
	EventAck   = "message.ack"
	EventReady = "connection.ready"
	EventError = "error"
)

// Códigos del evento error.
const (
	CodeInvalidMessage       = "invalid_message"
	CodeUnknownEvent         = "unknown_event"
	CodeConversationNotFound = "conversation_not_found"
	CodeNotAllowed           = "messaging_not_allowed"
	CodeClientIDConflict     = "client_id_conflict"
	CodeRateLimited          = "rate_limited"
	CodeUnavailable          = "unavailable"
)

// Envelope es el sobre de todos los eventos, en los dos sentidos.
type Envelope struct {
	Type  Type            `json:"type"`
	Event string          `json:"event"`
	Data  json.RawMessage `json:"data"`
}

// Send es la data de message.send.
type Send struct {
	ClientID       string `json:"client_id"`
	ConversationID string `json:"conversation_id"`
	Text           string `json:"text"`
}

// Ready es la data de connection.ready.
type Ready struct {
	UserID    int64     `json:"user_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Message es la data de message.new y message.ack. El mensaje pasa tal como lo devolvió
// core-api, sin interpretarlo.
type Message struct {
	Message json.RawMessage `json:"message"`
}

// Error es la data del evento error. También se usa como error de Go.
type Error struct {
	Code       string `json:"code"`
	Text       string `json:"message"`
	Retryable  bool   `json:"retryable"`
	RetryAfter int    `json:"retry_after,omitempty"`
	ClientID   string `json:"client_id,omitempty"`
}

func (e *Error) Error() string { return e.Code }

var texts = map[string]string{
	CodeInvalidMessage:       "El mensaje no es válido.",
	CodeUnknownEvent:         "Evento desconocido.",
	CodeConversationNotFound: "La conversación no existe.",
	CodeNotAllowed:           "No puedes escribir en esta conversación.",
	CodeClientIDConflict:     "Ese client_id ya se usó con otro mensaje.",
	CodeRateLimited:          "Demasiados mensajes seguidos.",
	CodeUnavailable:          "El chat no está disponible.",
}

// NewError crea el error de un código.
func NewError(code string) *Error {
	return &Error{Code: code, Text: texts[code], Retryable: code == CodeRateLimited || code == CodeUnavailable}
}

// RateLimited es un rate_limited con los segundos que hay que esperar.
func RateLimited(retryAfter int) *Error {
	e := NewError(CodeRateLimited)
	e.RetryAfter = max(1, retryAfter)
	return e
}

// Encode serializa un evento listo para enviarse.
func Encode(kind Type, event string, data any) ([]byte, error) {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{Type: kind, Event: event, Data: raw})
}
