// Package coreapi guarda los mensajes en core-api.
package coreapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/jalocompany/orbit/internal/core/ports"
	"github.com/jalocompany/orbit/internal/core/protocol"
)

const (
	// timeout es lo que se espera a core-api antes de responder unavailable.
	timeout     = 5 * time.Second
	maxResponse = 1 << 20
)

// Client implementa ports.MessageStore.
type Client struct {
	url    string
	key    string
	client *http.Client
}

// New crea el cliente. url es la dirección del puerto de mensajes de core-api, sin ruta.
func New(url, key string) *Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = 32
	return &Client{url: url, key: key, client: &http.Client{Timeout: timeout, Transport: transport,
		// Una redirección llevaría la llave a otro lugar.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Save implementa ports.MessageStore. No reintenta: lo hace la app con el mismo client_id.
func (c *Client) Save(ctx context.Context, message ports.Outgoing) (ports.Saved, error) {
	saved, err := c.save(ctx, message)
	if err == nil {
		return saved, nil
	}
	if rejected := (*protocol.Error)(nil); errors.As(err, &rejected) {
		return ports.Saved{}, rejected
	}
	slog.ErrorContext(ctx, "message not saved", "error", err, "user_id", message.SenderID,
		"conversation_id", message.ConversationID, "client_id", message.ClientID, "trace_id", message.TraceID)
	return ports.Saved{}, protocol.NewError(protocol.CodeUnavailable)
}

func (c *Client) save(ctx context.Context, message ports.Outgoing) (saved ports.Saved, err error) {
	body, err := json.Marshal(struct {
		SenderID int64 `json:"sender_id"`
		protocol.Send
	}{message.SenderID, message.Send})
	if err != nil {
		return saved, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url+"/internal/v1/messages", bytes.NewReader(body))
	if err != nil {
		return saved, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-API-Key", c.key)
	request.Header.Set("X-Trace-ID", message.TraceID)
	response, err := c.client.Do(request)
	if err != nil {
		return saved, err
	}
	defer func() { _ = response.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(response.Body, maxResponse))
	if err != nil {
		return saved, err
	}
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusCreated {
		return saved, failure(response, answer)
	}
	if json.Unmarshal(answer, &saved) != nil || len(saved.Message) == 0 || saved.Message[0] != '{' || len(saved.RecipientIDs) == 0 {
		return saved, errors.New("unexpected response body") // Sin el detalle: podría repetir el texto.
	}
	return saved, nil
}

// failure traduce la respuesta: un *protocol.Error si core-api rechazó el mensaje a propósito,
// y otro error si algo anda mal.
func failure(response *http.Response, body []byte) error {
	switch response.StatusCode {
	case http.StatusBadRequest:
		return protocol.NewError(protocol.CodeInvalidMessage)
	case http.StatusForbidden:
		var answer struct {
			Errors []struct {
				Code string `json:"code"`
			} `json:"errors"`
		}
		if json.Unmarshal(body, &answer) == nil && len(answer.Errors) > 0 && answer.Errors[0].Code == protocol.CodeNotAllowed {
			return protocol.NewError(protocol.CodeNotAllowed)
		}
	case http.StatusNotFound:
		return protocol.NewError(protocol.CodeConversationNotFound)
	case http.StatusConflict:
		return protocol.NewError(protocol.CodeClientIDConflict)
	case http.StatusTooManyRequests:
		seconds, _ := strconv.Atoi(response.Header.Get("Retry-After"))
		return protocol.RateLimited(seconds)
	}
	return fmt.Errorf("status %d", response.StatusCode)
}

// Health falla si core-api no contesta en ese puerto. Basta con que conteste algo: la ruta
// puede no existir.
func (c *Client) Health(ctx context.Context) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url+"/health", nil)
	if err != nil {
		return err
	}
	response, err := c.client.Do(request)
	if err != nil {
		return err
	}
	_ = response.Body.Close()
	if response.StatusCode >= http.StatusInternalServerError {
		return fmt.Errorf("status %d", response.StatusCode)
	}
	return nil
}
