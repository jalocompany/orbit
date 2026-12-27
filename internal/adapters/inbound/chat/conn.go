package chat

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"golang.org/x/time/rate"

	"github.com/jalocompany/orbit/internal/core/ports"
	"github.com/jalocompany/orbit/internal/core/protocol"
)

// conn es un dispositivo conectado.
type conn struct {
	id      string
	userID  int64
	ws      *websocket.Conn
	cfg     Config
	store   ports.MessageStore
	bus     ports.Bus
	limiter *rate.Limiter

	// out es lo pendiente de escribir. inbox es lo recibido y pendiente de guardar: se
	// atiende en orden y aparte, para que core-api no detenga la lectura ni los ping.
	out   chan []byte
	inbox chan protocol.Send

	dropped atomic.Bool // Ya no recibe eventos.
	closing sync.Once
	reason  string
}

// enqueue deja un evento por escribir. Si la cola está llena, el cliente lee demasiado lento.
func (c *conn) enqueue(frame []byte) {
	if c.dropped.Load() {
		return
	}
	select {
	case c.out <- frame:
	default:
		if c.dropped.CompareAndSwap(false, true) {
			go c.close(statusUnresponsive, "too_slow")
		}
	}
}

func (c *conn) system(ctx context.Context, event string, data any) {
	frame, err := protocol.Encode(protocol.TypeSystem, event, data)
	if err != nil {
		slog.ErrorContext(ctx, "event not encoded", "event", event, "error", err, "connection_id", c.id)
		return
	}
	c.enqueue(frame)
}

func (c *conn) fail(ctx context.Context, err *protocol.Error, clientID string) {
	answer := *err
	answer.ClientID = clientID
	c.system(ctx, protocol.EventError, answer)
}

// close cierra una sola vez, con el primer motivo. Espera la respuesta del cliente unos
// segundos.
func (c *conn) close(code websocket.StatusCode, reason string) {
	c.closing.Do(func() {
		c.reason = reason
		_ = c.ws.Close(code, reason)
	})
}

// serve atiende la conexión hasta que se cierra.
func (c *conn) serve(ctx context.Context, expires time.Time) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	expiry := time.AfterFunc(time.Until(expires), func() { c.close(statusTokenExpired, "token_expired") })
	defer expiry.Stop()

	var writers, saver sync.WaitGroup
	writers.Go(func() { c.write(ctx) })
	writers.Go(func() { c.ping(ctx) })
	// Lo que ya se recibió se guarda y se entrega aunque el dispositivo se vaya.
	saver.Go(func() { c.save(context.WithoutCancel(ctx)) })

	c.read(ctx)
	close(c.inbox)
	saver.Wait()
	cancel()
	writers.Wait()
	c.closing.Do(func() { c.reason = "client_closed" })
	_ = c.ws.CloseNow()
}

func (c *conn) write(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-c.out:
			timeout, cancel := context.WithTimeout(ctx, c.cfg.WriteTimeout)
			err := c.ws.Write(timeout, websocket.MessageText, frame)
			slow := errors.Is(timeout.Err(), context.DeadlineExceeded)
			cancel()
			if err != nil {
				if slow {
					c.close(statusUnresponsive, "too_slow")
				}
				return // La conexión ya no sirve: read termina también.
			}
		}
	}
}

func (c *conn) ping(ctx context.Context) {
	ticker := time.NewTicker(c.cfg.PingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			timeout, cancel := context.WithTimeout(ctx, c.cfg.PongTimeout)
			err := c.ws.Ping(timeout)
			silent := errors.Is(timeout.Err(), context.DeadlineExceeded)
			cancel()
			if err != nil {
				if silent {
					c.close(statusUnresponsive, "no_pong")
				}
				return
			}
		}
	}
}

func (c *conn) read(ctx context.Context) {
	c.ws.SetReadLimit(maxFrame) // Si lo pasa, la librería cierra con 1009.
	strikes := 0
	for {
		kind, frame, err := c.ws.Read(ctx)
		if err != nil {
			return
		}
		send, problem := parse(kind, frame)
		if wait := c.wait(); wait > 0 {
			if strikes++; strikes > c.cfg.Strikes {
				c.close(statusRateLimited, "rate_limited")
				return
			}
			c.fail(ctx, protocol.RateLimited(int(math.Ceil(wait.Seconds()))), send.ClientID)
			continue
		}
		strikes = 0
		if problem != nil {
			c.fail(ctx, problem, send.ClientID)
			continue
		}
		select {
		case c.inbox <- send:
		default:
			c.fail(ctx, protocol.RateLimited(1), send.ClientID)
		}
	}
}

// wait devuelve cuánto falta para poder enviar, o 0 si ya se puede.
func (c *conn) wait() time.Duration {
	reservation := c.limiter.Reserve()
	delay := reservation.Delay()
	if delay > 0 {
		reservation.Cancel()
	}
	return delay
}

// parse revisa un evento de la app. Devuelve el client_id cuando se puede leer, también si
// hay un problema.
func parse(kind websocket.MessageType, frame []byte) (protocol.Send, *protocol.Error) {
	invalid := protocol.NewError(protocol.CodeInvalidMessage)
	var envelope protocol.Envelope
	if kind != websocket.MessageText || !utf8.Valid(frame) || json.Unmarshal(frame, &envelope) != nil {
		return protocol.Send{}, invalid
	}
	var send protocol.Send
	err := json.Unmarshal(envelope.Data, &send)
	if len(send.ClientID) != 36 || uuid.Validate(send.ClientID) != nil {
		send.ClientID = ""
	}
	if envelope.Type != protocol.TypeMessage || envelope.Event != protocol.EventSend {
		return send, protocol.NewError(protocol.CodeUnknownEvent)
	}
	length := utf8.RuneCountInString(strings.TrimSpace(send.Text))
	if err != nil || send.ClientID == "" || len(send.ConversationID) != 36 || uuid.Validate(send.ConversationID) != nil ||
		length == 0 || length > maxText {
		return send, invalid
	}
	return send, nil
}

// save guarda los mensajes en el orden en que llegaron y los entrega.
func (c *conn) save(ctx context.Context) {
	for send := range c.inbox {
		trace := uuid.NewString()
		log := slog.With("user_id", c.userID, "conversation_id", send.ConversationID, "client_id", send.ClientID, "trace_id", trace)
		saved, err := c.store.Save(ctx, ports.Outgoing{SenderID: c.userID, TraceID: trace, Send: send})
		if err != nil {
			rejected := (*protocol.Error)(nil)
			if !errors.As(err, &rejected) {
				rejected = protocol.NewError(protocol.CodeUnavailable)
			}
			log.WarnContext(ctx, "message rejected", "code", rejected.Code)
			c.fail(ctx, rejected, send.ClientID)
			continue
		}
		data := protocol.Message{Message: saved.Message}
		c.system(ctx, protocol.EventAck, data)
		frame, err := protocol.Encode(protocol.TypeMessage, protocol.EventNew, data)
		if err == nil {
			err = c.bus.Publish(ctx, ports.Delivery{UserIDs: saved.RecipientIDs, ExceptConn: c.id, Frame: frame})
		}
		if err != nil {
			// Ya está guardado: los demás lo recuperan del historial.
			log.ErrorContext(ctx, "message saved but not delivered", "error", err)
			continue
		}
		log.InfoContext(ctx, "message delivered")
	}
}
