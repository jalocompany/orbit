package chat_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/fundathyon/base/core/customctx"
	"github.com/fundathyon/base/core/eventbus"
	"github.com/fundathyon/base/core/result"
	"github.com/fundathyon/base/infrastructure/eventbus/inmemory"
	"github.com/golang-jwt/jwt/v4"

	"github.com/jalocompany/orbit/internal/adapters/inbound/middlewares"
	"github.com/jalocompany/orbit/internal/adapters/inbound/websocket/chat"
	"github.com/jalocompany/orbit/internal/core/auth"
	"github.com/jalocompany/orbit/internal/core/entities"
	chatSvc "github.com/jalocompany/orbit/internal/core/services/chat"
	"github.com/jalocompany/orbit/internal/core/services/multiplexer"
	"github.com/jalocompany/orbit/internal/core/services/notifier"
	"github.com/jalocompany/orbit/internal/core/settings"
)

const waitTimeout = 5 * time.Second

// readyBus avisa cuándo el handler ya está suscrito. El bus en memoria descarta
// lo que se publica antes de que haya un suscriptor.
type readyBus struct {
	eventbus.EventBus
	once  sync.Once
	ready chan struct{}
}

func (b *readyBus) Consume(ctx *customctx.CustomContext, event eventbus.Event) result.Result[eventbus.DeliveryChannel] {
	res := b.EventBus.Consume(ctx, event)
	b.once.Do(func() { close(b.ready) })
	return res
}

// recordingStore guarda en memoria lo que Orbit manda a persistir.
type recordingStore struct {
	saved chan entities.SessionMessage
}

func (s *recordingStore) SaveMessage(_ *customctx.CustomContext, msg entities.SessionMessage) error {
	s.saved <- msg
	return nil
}

type testServer struct {
	url     string
	key     *rsa.PrivateKey
	handler *chat.Handler
	store   *recordingStore
}

// newTestServer levanta el endpoint de chat con los mismos middlewares que cmd/main.go.
func newTestServer(t *testing.T) *testServer {
	t.Helper()

	key := newKey(t)
	previous := settings.Settings
	settings.Settings.JWT_PUBLIC_KEY = publicPEM(t, key)
	t.Cleanup(func() { settings.Settings = previous })

	bus := &readyBus{EventBus: inmemory.NewEventBus(), ready: make(chan struct{})}
	t.Cleanup(func() { _ = bus.Close() })

	store := &recordingStore{saved: make(chan entities.SessionMessage, 10)}
	handler := chat.NewHandler(
		chatSvc.NewChatService(bus),
		notifier.NewUserNotifierMock(),
		store,
		multiplexer.NewMultiplexerMock(),
		bus,
	)

	select {
	case <-bus.ready:
	case <-time.After(waitTimeout):
		t.Fatal("el handler no se suscribió al bus")
	}

	server := httptest.NewServer(middlewares.NewChain(
		middlewares.WebSocketLoggerMiddleware,
		middlewares.JWTAuthMiddleware,
	).Then(handler.ServeHTTP))
	t.Cleanup(server.Close)

	return &testServer{url: server.URL, key: key, handler: handler, store: store}
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generar llave: %v", err)
	}
	return key
}

func publicPEM(t *testing.T, key *rsa.PrivateKey) string {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatalf("serializar llave pública: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}))
}

func signToken(t *testing.T, key *rsa.PrivateKey, userID string) string {
	t.Helper()
	token, err := jwt.NewWithClaims(jwt.SigningMethodRS256, auth.JWTClaims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)),
		},
	}).SignedString(key)
	if err != nil {
		t.Fatalf("firmar token: %v", err)
	}
	return token
}

// dial abre el WebSocket con el token dado; sin token si está vacío.
func (s *testServer) dial(t *testing.T, token string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()

	header := http.Header{}
	if token != "" {
		header.Set("Authorization", "Bearer "+token)
	}
	conn, resp, err := websocket.Dial(ctx, s.url, &websocket.DialOptions{HTTPHeader: header})
	if err == nil {
		t.Cleanup(func() { _ = conn.CloseNow() })
	}
	return conn, resp, err
}

// connect abre la conexión de un usuario y espera a que quede registrada.
func (s *testServer) connect(t *testing.T, userID string) *websocket.Conn {
	t.Helper()
	conn, _, err := s.dial(t, signToken(t, s.key, userID))
	if err != nil {
		t.Fatalf("conectar a %s: %v", userID, err)
	}
	s.waitSession(t, userID, true)
	return conn
}

func (s *testServer) waitSession(t *testing.T, userID string, connected bool) {
	t.Helper()
	deadline := time.Now().Add(waitTimeout)
	for time.Now().Before(deadline) {
		s.handler.Mu.Lock()
		_, exists := s.handler.Sessions[userID]
		s.handler.Mu.Unlock()
		if exists == connected {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("la sesión de %s no llegó a connected=%t", userID, connected)
}

func send(t *testing.T, conn *websocket.Conn, msg entities.MessageReceived) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	if err := wsjson.Write(ctx, conn, msg); err != nil {
		t.Fatalf("enviar mensaje: %v", err)
	}
}

func receive(t *testing.T, conn *websocket.Conn) entities.MessageReceived {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTimeout)
	defer cancel()
	var msg entities.MessageReceived
	if err := wsjson.Read(ctx, conn, &msg); err != nil {
		t.Fatalf("recibir mensaje: %v", err)
	}
	return msg
}

func (s *testServer) nextSaved(t *testing.T) entities.SessionMessage {
	t.Helper()
	select {
	case msg := <-s.store.saved:
		return msg
	case <-time.After(waitTimeout):
		t.Fatal("el mensaje no se mandó a guardar")
		return entities.SessionMessage{}
	}
}

func TestRejectsConnectionWithoutValidToken(t *testing.T) {
	server := newTestServer(t)

	tests := map[string]string{
		"sin token":              "",
		"token mal formado":      "no-es-un-token",
		"firmado por otra llave": signToken(t, newKey(t), "ana"),
	}
	for name, token := range tests {
		t.Run(name, func(t *testing.T) {
			_, resp, err := server.dial(t, token)
			if err == nil {
				t.Fatal("la conexión debía rechazarse")
			}
			if resp == nil || resp.StatusCode != http.StatusUnauthorized {
				t.Fatalf("se esperaba 401, llegó %v (%v)", resp, err)
			}
		})
	}
}

func TestDeliversDirectMessageBothWays(t *testing.T) {
	server := newTestServer(t)
	ana := server.connect(t, "ana")
	beto := server.connect(t, "beto")

	steps := []struct {
		from, to  string
		sender    *websocket.Conn
		recipient *websocket.Conn
		text      string
	}{
		{"ana", "beto", ana, beto, "hola beto"},
		{"beto", "ana", beto, ana, "hola ana"},
	}
	for _, step := range steps {
		send(t, step.sender, entities.MessageReceived{
			Type: chat.MessageTypeDirect, TargetID: step.to, Text: step.text,
		})

		got := receive(t, step.recipient)
		if got.SenderID != step.from || got.TargetID != step.to {
			t.Errorf("llegó de %q para %q, se esperaba de %q para %q", got.SenderID, got.TargetID, step.from, step.to)
		}
		// Hoy Orbit antepone un prefijo al texto; aquí solo importa que llegue el original.
		if !strings.HasSuffix(got.Text, step.text) {
			t.Errorf("texto = %q, debía terminar en %q", got.Text, step.text)
		}

		saved := server.nextSaved(t)
		if saved.Message.SenderID != step.from || saved.RecipientID != step.to {
			t.Errorf("se guardó de %q para %q, se esperaba de %q para %q", saved.Message.SenderID, saved.RecipientID, step.from, step.to)
		}
	}
}

func TestSenderComesFromToken(t *testing.T) {
	server := newTestServer(t)
	ana := server.connect(t, "ana")
	beto := server.connect(t, "beto")

	send(t, ana, entities.MessageReceived{
		Type: chat.MessageTypeDirect, SenderID: "carla", TargetID: "beto", Text: "hola",
	})

	if got := receive(t, beto); got.SenderID != "ana" {
		t.Errorf("remitente = %q, debía salir del token (ana)", got.SenderID)
	}
}

func TestStoresMessageWhenRecipientIsOffline(t *testing.T) {
	server := newTestServer(t)
	ana := server.connect(t, "ana")

	send(t, ana, entities.MessageReceived{
		Type: chat.MessageTypeDirect, TargetID: "beto", Text: "¿estás?",
	})
	if saved := server.nextSaved(t); saved.RecipientID != "beto" {
		t.Errorf("destinatario guardado = %q, se esperaba beto", saved.RecipientID)
	}

	// La conexión de quien envía sigue sirviendo.
	beto := server.connect(t, "beto")
	send(t, ana, entities.MessageReceived{
		Type: chat.MessageTypeDirect, TargetID: "beto", Text: "ahora sí",
	})
	if got := receive(t, beto); !strings.HasSuffix(got.Text, "ahora sí") {
		t.Errorf("texto = %q, debía terminar en %q", got.Text, "ahora sí")
	}
}

func TestRemovesSessionOnDisconnect(t *testing.T) {
	server := newTestServer(t)
	ana := server.connect(t, "ana")

	if err := ana.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatalf("cerrar conexión: %v", err)
	}
	server.waitSession(t, "ana", false)
}
