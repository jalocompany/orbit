package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/jalocompany/orbit/internal/adapters/inbound/chat"
	"github.com/jalocompany/orbit/internal/core/protocol"
	"github.com/jalocompany/orbit/internal/core/settings"
)

const (
	waitTime     = 10 * time.Second
	messagesKey  = "llave-de-orbit-para-core-api-0001"
	eventsKey    = "llave-de-core-api-para-orbit-0001"
	conversation = "5a0c3a52-2c55-4c0e-8f5e-3f1f2f1f7b10"
)

var signingKey = sync.OnceValue(func() *rsa.PrivateKey {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		panic(err)
	}
	return key
})

// stored es un mensaje como lo devuelve core-api.
type stored struct {
	ID             string `json:"id"`
	ConversationID string `json:"conversation_id"`
	Seq            int    `json:"seq"`
	ClientID       string `json:"client_id"`
	SenderID       int64  `json:"sender_id"`
	Text           string `json:"text"`
}

// fakeCore es core-api: publica sus llaves y guarda mensajes entre las personas 1 y 2.
type fakeCore struct {
	*httptest.Server

	mu       sync.Mutex
	saved    []stored
	status   int // Distinto de 0: responde esto en vez de guardar.
	code     string
	header   http.Header
	requests int
	block    chan struct{} // Si existe, guarda pero no responde hasta que se cierre.
	arrived  chan struct{}
}

func newCore(t *testing.T) *fakeCore {
	t.Helper()
	f := &fakeCore{header: http.Header{}, arrived: make(chan struct{}, 1000)}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/auth/jwks.json", func(w http.ResponseWriter, _ *http.Request) {
		key := signingKey()
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": "k1",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("POST /internal/v1/messages", f.save)
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	return f
}

func (f *fakeCore) save(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SenderID       int64  `json:"sender_id"`
		ClientID       string `json:"client_id"`
		ConversationID string `json:"conversation_id"`
		Text           string `json:"text"`
	}
	err := json.NewDecoder(r.Body).Decode(&in)
	f.mu.Lock()
	f.requests++
	if err != nil || r.Header.Get("X-API-Key") != messagesKey || r.Header.Get("X-Trace-ID") == "" {
		f.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if f.status != 0 {
		status, code := f.status, f.code
		for name := range f.header {
			w.Header().Set(name, f.header.Get(name))
		}
		f.mu.Unlock()
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"status":%d,"errors":[{"code":%q,"message":"no","param":null}]}`, status, code)
		return
	}
	status := http.StatusOK
	i := 0
	for i < len(f.saved) && (f.saved[i].SenderID != in.SenderID || f.saved[i].ClientID != in.ClientID) {
		i++
	}
	if i == len(f.saved) {
		status = http.StatusCreated
		f.saved = append(f.saved, stored{ID: uuid.NewString(), ConversationID: in.ConversationID, Seq: i + 1, ClientID: in.ClientID, SenderID: in.SenderID, Text: in.Text})
	}
	message, block := f.saved[i], f.block
	f.mu.Unlock()
	f.arrived <- struct{}{}
	if block != nil {
		<-block
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"message": message, "recipient_ids": []int64{1, 2}})
}

func (f *fakeCore) reject(status int, code string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.code = status, code
}

func (f *fakeCore) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.saved)
}

type world struct {
	t        *testing.T
	core     *fakeCore
	orbit    *Orbit
	public   *httptest.Server
	internal *httptest.Server
}

// limits son los de verdad, sin límite de frecuencia: lo ponen las pruebas que lo revisan.
func limits() chat.Config {
	cfg := chat.DefaultConfig()
	cfg.Rate, cfg.Burst = 1e6, 1000
	return cfg
}

func start(t *testing.T, core *fakeCore, cfg chat.Config) *world {
	t.Helper()
	orbit, err := New(settings.Config{
		CORE_API_URL: core.URL, CORE_API_MESSAGES_URL: core.URL, MESSAGING_API_KEY: messagesKey, ORBIT_API_KEY: eventsKey,
		JWT_ISSUER: "jalo-api", JWT_AUDIENCE: "jalo-api", EVENT_BUS: "memory",
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t, core: core, orbit: orbit, public: httptest.NewServer(orbit.Public), internal: httptest.NewServer(orbit.Internal)}
	t.Cleanup(w.public.Close)
	t.Cleanup(w.internal.Close)
	return w
}

func sign(t *testing.T, userID int64, ttl time.Duration) string {
	t.Helper()
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": "jalo-api", "aud": []string{"jalo-api"}, "user_id": strconv.FormatInt(userID, 10), "token_use": "access",
		"exp": float64(time.Now().Add(ttl).UnixMilli()) / 1000,
	})
	token.Header["kid"] = "k1"
	text, err := token.SignedString(signingKey())
	if err != nil {
		t.Fatal(err)
	}
	return text
}

type device struct {
	t  *testing.T
	ws *websocket.Conn
}

func (w *world) dial(token string) (*websocket.Conn, *http.Response, error) {
	ctx, cancel := context.WithTimeout(context.Background(), waitTime)
	defer cancel()
	return websocket.Dial(ctx, w.public.URL+"/v1/chat", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
}

// connect abre un dispositivo y espera connection.ready.
func (w *world) connect(userID int64) *device { return w.connectFor(userID, 15*time.Minute) }

func (w *world) connectFor(userID int64, ttl time.Duration) *device {
	w.t.Helper()
	ws, _, err := w.dial(sign(w.t, userID, ttl))
	if err != nil {
		w.t.Fatal(err)
	}
	w.t.Cleanup(func() { _ = ws.CloseNow() })
	d := &device{t: w.t, ws: ws}
	var ready protocol.Ready
	d.expect(protocol.TypeSystem, "connection.ready", &ready)
	if ready.UserID != userID || !ready.ExpiresAt.After(time.Now()) {
		w.t.Fatalf("ready = %+v", ready)
	}
	return d
}

func (d *device) write(frame string) {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTime)
	defer cancel()
	if err := d.ws.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) send(clientID, text string) {
	d.t.Helper()
	frame, err := protocol.Encode(protocol.TypeMessage, "message.send", protocol.Send{ClientID: clientID, ConversationID: conversation, Text: text})
	if err != nil {
		d.t.Fatal(err)
	}
	d.write(string(frame))
}

func (d *device) next() protocol.Envelope {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), waitTime)
	defer cancel()
	_, frame, err := d.ws.Read(ctx)
	if err != nil {
		d.t.Fatalf("leer: %v", err)
	}
	var e protocol.Envelope
	if err := json.Unmarshal(frame, &e); err != nil {
		d.t.Fatal(err)
	}
	return e
}

func (d *device) expect(kind protocol.Type, event string, data any) {
	d.t.Helper()
	e := d.next()
	if e.Type != kind || e.Event != event {
		d.t.Fatalf("llegó %s %s %s, se esperaba %s %s", e.Type, e.Event, e.Data, kind, event)
	}
	if err := json.Unmarshal(e.Data, data); err != nil {
		d.t.Fatal(err)
	}
}

func (d *device) expectMessage(kind protocol.Type, event string) stored {
	d.t.Helper()
	var data struct{ Message stored }
	d.expect(kind, event, &data)
	return data.Message
}

func (d *device) expectError(code, clientID string) protocol.Error {
	d.t.Helper()
	var e protocol.Error
	d.expect(protocol.TypeSystem, "error", &e)
	if e.Code != code || e.ClientID != clientID || e.Text == "" {
		d.t.Fatalf("error = %+v, se esperaba %s de %s", e, code, clientID)
	}
	return e
}

// expectNothing comprueba que no llegó nada antes de un evento que se manda ahora. Evita
// esperar un tiempo fijo.
func (w *world) expectNothing(d *device, userID int64) {
	w.t.Helper()
	if status := w.post(eventsKey, fmt.Sprintf(`{"event":"test.marker","user_ids":[%d],"data":{}}`, userID)); status != http.StatusAccepted {
		w.t.Fatalf("status = %d", status)
	}
	var data struct{}
	d.expect(protocol.TypeSilent, "test.marker", &data)
}

func (d *device) expectClose(code websocket.StatusCode) {
	d.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*waitTime)
	defer cancel()
	for {
		if _, _, err := d.ws.Read(ctx); err != nil {
			if got := websocket.CloseStatus(err); got != code {
				d.t.Fatalf("cierre = %d (%v), se esperaba %d", got, err, code)
			}
			return
		}
	}
}

func (w *world) post(key, body string) int {
	w.t.Helper()
	request, err := http.NewRequest(http.MethodPost, w.internal.URL+"/internal/v1/events", strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	request.Header.Set("X-API-Key", key)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		w.t.Fatal(err)
	}
	_ = response.Body.Close()
	return response.StatusCode
}

func (w *world) get(path string) (int, string) {
	w.t.Helper()
	response, err := http.Get(w.public.URL + path)
	if err != nil {
		w.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var body bytes.Buffer
	_, _ = body.ReadFrom(response.Body)
	return response.StatusCode, body.String()
}

func TestAConnectionNeedsAValidToken(t *testing.T) {
	w := start(t, newCore(t), limits())
	for name, token := range map[string]string{"vencido": sign(t, 1, -time.Minute), "vacío": "", "basura": "x"} {
		if _, response, err := w.dial(token); err == nil || response == nil || response.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: no respondió 401", name)
		}
	}
	// El token en la URL no vale, aunque sea bueno.
	if status, _ := w.get("/v1/chat?access_token=" + sign(t, 1, time.Minute)); status != http.StatusUnauthorized {
		t.Errorf("status = %d", status)
	}
}

func TestWithoutKeysTheTokenIsNotBlamed(t *testing.T) {
	core := newCore(t)
	w := start(t, core, limits())
	core.Close()
	if _, response, err := w.dial(sign(t, 1, time.Minute)); err == nil || response == nil || response.StatusCode != http.StatusServiceUnavailable {
		t.Fatal("debía responder 503")
	}
}

func TestAMessageReachesEveryOtherDevice(t *testing.T) {
	w := start(t, newCore(t), limits())
	phone, tablet := w.connect(1), w.connect(1)
	other, otherTablet, stranger := w.connect(2), w.connect(2), w.connect(3)
	id, text := uuid.NewString(), "  ¿Vas al jale? 🎉 <b>&\"\n\u2028[x]  "
	phone.send(id, text)
	ack := phone.expectMessage(protocol.TypeSystem, "message.ack")
	if ack.ID == "" || ack.ClientID != id || ack.SenderID != 1 || ack.Text != text {
		t.Fatalf("ack = %+v", ack)
	}
	for _, d := range []*device{tablet, other, otherTablet} {
		if got := d.expectMessage(protocol.TypeMessage, "message.new"); got != ack {
			t.Fatalf("mensaje = %+v, se esperaba %+v", got, ack)
		}
	}
	w.expectNothing(phone, 1) // Quien envió solo recibe la confirmación.
	w.expectNothing(stranger, 3)

	// Cerrar uno no afecta al otro.
	if err := other.ws.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	phone.send(uuid.NewString(), "sigue")
	if got := otherTablet.expectMessage(protocol.TypeMessage, "message.new"); got.Text != "sigue" {
		t.Fatalf("mensaje = %+v", got)
	}
}

func TestARetryIsDeliveredAgainWithTheSameID(t *testing.T) {
	w := start(t, newCore(t), limits())
	a, b := w.connect(1), w.connect(2)
	id := uuid.NewString()
	a.send(id, "hola")
	a.send(id, "hola")
	first, second := a.expectMessage(protocol.TypeSystem, "message.ack"), a.expectMessage(protocol.TypeSystem, "message.ack")
	if first != second || w.core.count() != 1 {
		t.Fatalf("%+v y %+v, guardados %d", first, second, w.core.count())
	}
	if b.expectMessage(protocol.TypeMessage, "message.new") != first || b.expectMessage(protocol.TypeMessage, "message.new") != first {
		t.Fatal("no se entregó otra vez")
	}
}

func TestARejectedMessageIsReportedAndNotDelivered(t *testing.T) {
	for name, tt := range map[string]struct {
		status     int
		code, want string
		retryable  bool
	}{
		"400":              {400, "invalid", "invalid_message", false},
		"401":              {401, "not_authenticated", "unavailable", true},
		"403 por la regla": {403, "messaging_not_allowed", "messaging_not_allowed", false},
		"403 por la llave": {403, "permission_denied", "unavailable", true},
		"404":              {404, "not_found", "conversation_not_found", false},
		"409":              {409, "client_id_conflict", "client_id_conflict", false},
		"429":              {429, "throttled", "rate_limited", true},
		"500":              {500, "error", "unavailable", true},
		"503":              {503, "unavailable", "unavailable", true},
	} {
		t.Run(name, func(t *testing.T) {
			w := start(t, newCore(t), limits())
			a, b := w.connect(1), w.connect(2)
			w.core.header.Set("Retry-After", "7")
			w.core.reject(tt.status, tt.code)
			id := uuid.NewString()
			a.send(id, "hola")
			got := a.expectError(tt.want, id)
			if got.Retryable != tt.retryable || (tt.status == 429) != (got.RetryAfter == 7) {
				t.Fatalf("error = %+v", got)
			}
			w.expectNothing(b, 2)
			// La conexión sigue sirviendo.
			w.core.reject(0, "")
			a.send(id, "hola")
			a.expectMessage(protocol.TypeSystem, "message.ack")
		})
	}
}

func TestAnUnreachableCoreAPIIsReported(t *testing.T) {
	w := start(t, newCore(t), limits())
	a, b := w.connect(1), w.connect(2)
	w.core.Close()
	id := uuid.NewString()
	a.send(id, "hola")
	a.expectError("unavailable", id)
	w.expectNothing(b, 2)
}

func TestAStuckCoreAPIIsReportedAfterFiveSeconds(t *testing.T) {
	w := start(t, newCore(t), limits())
	block := make(chan struct{})
	w.core.block = block
	a, b := w.connect(1), w.connect(2)
	id, began := uuid.NewString(), time.Now()
	a.send(id, "hola")
	a.expectError("unavailable", id)
	if elapsed := time.Since(began); elapsed < 4500*time.Millisecond || elapsed > 7*time.Second {
		t.Errorf("respondió a los %s", elapsed)
	}
	w.expectNothing(b, 2)
	close(block)
}

func TestInvalidEventsAreAnswered(t *testing.T) {
	w := start(t, newCore(t), limits())
	a := w.connect(1)
	id := uuid.NewString()
	valid := func(kind, event, client, conv, text string) string {
		return fmt.Sprintf(`{"type":%q,"event":%q,"data":{"client_id":%q,"conversation_id":%q,"text":%q}}`, kind, event, client, conv, text)
	}
	for _, tt := range []struct{ name, frame, code, client string }{
		{"no es JSON", "hola", "invalid_message", ""},
		{"UTF-8 roto", "{\"type\":\"message\xff\"}", "invalid_message", ""},
		{"otro evento", valid("message", "message.edit", id, conversation, "x"), "unknown_event", id},
		{"otro tipo", valid("silent", "message.send", id, conversation, "x"), "unknown_event", id},
		{"sin client_id", valid("message", "message.send", "", conversation, "x"), "invalid_message", ""},
		{"client_id malo", valid("message", "message.send", "1", conversation, "x"), "invalid_message", ""},
		{"conversación mala", valid("message", "message.send", id, "1", "x"), "invalid_message", id},
		{"vacío", valid("message", "message.send", id, conversation, "  \n "), "invalid_message", id},
		{"muy largo", valid("message", "message.send", id, conversation, strings.Repeat("ñ", 2001)), "invalid_message", id},
		{"data de otro tipo", `{"type":"message","event":"message.send","data":[1]}`, "invalid_message", ""},
	} {
		a.write(tt.frame)
		var e protocol.Error
		a.expect(protocol.TypeSystem, "error", &e)
		if e.Code != tt.code || e.ClientID != tt.client || e.Retryable {
			t.Errorf("%s: error = %+v", tt.name, e)
		}
	}
	if w.core.requests != 0 {
		t.Fatalf("core-api recibió %d", w.core.requests)
	}
	a.send(id, strings.Repeat("ñ", 2000))
	a.expectMessage(protocol.TypeSystem, "message.ack")
}

func TestAHundredMessagesArriveInOrder(t *testing.T) {
	w := start(t, newCore(t), limits())
	a, b := w.connect(1), w.connect(2)
	for i := range 100 {
		a.send(uuid.NewString(), strconv.Itoa(i))
	}
	for i := range 100 {
		if got := b.expectMessage(protocol.TypeMessage, "message.new"); got.Text != strconv.Itoa(i) || got.Seq != i+1 {
			t.Fatalf("mensaje %d = %+v", i, got)
		}
		a.expectMessage(protocol.TypeSystem, "message.ack")
	}
}

func TestASlowClientDoesNotStopTheOthers(t *testing.T) {
	cfg := limits()
	cfg.Queue, cfg.WriteTimeout = 16, time.Second
	w := start(t, newCore(t), cfg)
	slow, fast := w.connect(2), w.connect(2)
	data := strings.Repeat("x", 4000)
	const total = 3000 // Unos 12 MB: no caben en los búferes de la red.
	for i := range total {
		if status := w.post(eventsKey, fmt.Sprintf(`{"event":"test.filler","user_ids":[2],"data":{"i":%d,"x":%q}}`, i, data)); status != http.StatusAccepted {
			t.Fatalf("status = %d", status)
		}
		var got struct{ I int }
		fast.expect(protocol.TypeSilent, "test.filler", &got)
		if got.I != i {
			t.Fatalf("llegó %d, se esperaba %d", got.I, i)
		}
	}
	// El lento queda desconectado: leer lo que tenía en la red termina en un cierre.
	ctx, cancel := context.WithTimeout(context.Background(), 2*waitTime)
	defer cancel()
	received := 0
	for {
		if _, _, err := slow.ws.Read(ctx); err != nil {
			if ctx.Err() != nil {
				t.Fatal("el cliente lento sigue conectado")
			}
			break
		}
		received++
	}
	if received >= total {
		t.Fatal("el cliente lento lo recibió todo: la prueba no lo frenó")
	}
}

func TestDeliveryContinuesAfterARestart(t *testing.T) {
	core := newCore(t)
	w := start(t, core, limits())
	a, b := w.connect(1), w.connect(2)
	a.send(uuid.NewString(), "antes")
	b.expectMessage(protocol.TypeMessage, "message.new")

	// Orbit se apaga con un mensaje a medio guardar: nadie lo recibe, pero queda guardado.
	block := make(chan struct{})
	core.mu.Lock()
	core.block = block
	core.mu.Unlock()
	<-core.arrived
	lost := uuid.NewString()
	a.send(lost, "perdido")
	<-core.arrived
	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), waitTime)
		defer cancel()
		closed <- w.orbit.Close(ctx)
	}()
	b.expectClose(websocket.StatusGoingAway)
	a.expectClose(websocket.StatusGoingAway)
	if _, _, err := w.dial(sign(t, 1, time.Minute)); err == nil {
		// Se acepta y se cierra enseguida con 1001.
		t.Log("conexión cerrada durante el apagado")
	}
	close(block)
	if err := <-closed; err != nil {
		t.Fatalf("no esperó a guardar: %v", err)
	}
	core.mu.Lock()
	core.block = nil
	core.mu.Unlock()
	if core.count() != 2 {
		t.Fatalf("guardados = %d", core.count())
	}

	again := start(t, core, limits())
	a, b = again.connect(1), again.connect(2)
	a.send(lost, "perdido") // La app reenvía lo que no se confirmó.
	if ack := a.expectMessage(protocol.TypeSystem, "message.ack"); ack.Seq != 2 {
		t.Fatalf("ack = %+v", ack)
	}
	if got := b.expectMessage(protocol.TypeMessage, "message.new"); got.Text != "perdido" || core.count() != 2 {
		t.Fatalf("mensaje = %+v", got)
	}
}

func TestAMessageIsDeliveredEvenIfTheSenderLeaves(t *testing.T) {
	w := start(t, newCore(t), limits())
	w.core.block = make(chan struct{})
	a, b := w.connect(1), w.connect(2)
	a.send(uuid.NewString(), "adiós")
	<-w.core.arrived
	_ = a.ws.CloseNow()
	close(w.core.block)
	if got := b.expectMessage(protocol.TypeMessage, "message.new"); got.Text != "adiós" {
		t.Fatalf("mensaje = %+v", got)
	}
}

func TestAConnectionWithoutPongIsClosed(t *testing.T) {
	cfg := limits()
	cfg.PingInterval, cfg.PongTimeout = 50*time.Millisecond, 100*time.Millisecond
	w := start(t, newCore(t), cfg)
	silent := w.connect(1) // Sin leer, el cliente no contesta los ping.
	alive := w.connect(2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		// Al vencer ctx, la librería cierra la conexión: lo que importa es que aguantó.
		if _, _, err := alive.ws.Read(ctx); ctx.Err() == nil {
			t.Errorf("cerró a quien sí contesta: %v", err)
		}
	}()
	time.Sleep(400 * time.Millisecond)
	silent.expectClose(4408)
	<-done
}

func TestTheConnectionEndsWithTheToken(t *testing.T) {
	w := start(t, newCore(t), limits())
	began := time.Now()
	w.connectFor(1, 1500*time.Millisecond).expectClose(4401)
	if elapsed := time.Since(began); elapsed < 400*time.Millisecond || elapsed > 4*time.Second {
		t.Fatalf("cerró a los %s", elapsed)
	}
}

func TestABigFrameClosesTheConnection(t *testing.T) {
	w := start(t, newCore(t), limits())
	a := w.connect(1)
	a.write(strings.Repeat("x", 16<<10+1))
	a.expectClose(websocket.StatusMessageTooBig)
}

func TestTooManyMessagesAreLimited(t *testing.T) {
	cfg := limits()
	cfg.Rate, cfg.Burst, cfg.Strikes = 0.5, 3, 4
	w := start(t, newCore(t), cfg)
	a, tablet := w.connect(1), w.connect(1)
	for range 3 {
		a.send(uuid.NewString(), "x")
		a.expectMessage(protocol.TypeSystem, "message.ack")
		tablet.expectMessage(protocol.TypeMessage, "message.new")
	}
	id := uuid.NewString()
	// El límite es de la persona: otro dispositivo no lo evita.
	tablet.send(id, "x")
	if e := tablet.expectError("rate_limited", id); !e.Retryable || e.RetryAfter < 1 || e.RetryAfter > 2 {
		t.Fatalf("error = %+v", e)
	}
	// Tampoco reconectar.
	_ = tablet.ws.CloseNow()
	_ = a.ws.Close(websocket.StatusNormalClosure, "")
	a = w.connect(1)
	for range 4 {
		a.send(id, "x")
		a.expectError("rate_limited", id)
	}
	a.send(id, "x")
	a.expectClose(4429)
	if w.core.count() != 3 {
		t.Fatalf("guardados = %d", w.core.count())
	}
}

func TestHealthFollowsCoreAPI(t *testing.T) {
	core := newCore(t)
	w := start(t, core, limits())
	if status, body := w.get("/health"); status != http.StatusOK || !strings.Contains(body, `"core_api":"ok"`) {
		t.Fatalf("health = %d %s", status, body)
	}
	down := newCore(t)
	w = start(t, down, limits())
	down.Close()
	if status, body := w.get("/health"); status != http.StatusServiceUnavailable || !strings.Contains(body, `"core_api":"unavailable"`) || !strings.Contains(body, `"bus":"ok"`) {
		t.Fatalf("health = %d %s", status, body)
	}
	if status, _ := w.get("/live"); status != http.StatusNoContent {
		t.Fatalf("live = %d", status)
	}
	w = start(t, core, limits())
	_ = w.orbit.bus.Close()
	if status, body := w.get("/health"); status != http.StatusServiceUnavailable || !strings.Contains(body, `"bus":"unavailable"`) {
		t.Fatalf("health = %d %s", status, body)
	}
}

func TestASilentEventReachesEveryDevice(t *testing.T) {
	w := start(t, newCore(t), limits())
	phone, tablet, other := w.connect(7), w.connect(7), w.connect(8)
	if status := w.post(eventsKey, `{"event":"notification.created","user_ids":[7,7,9],"data":{"notification_id":"n1"}}`); status != http.StatusAccepted {
		t.Fatalf("status = %d", status)
	}
	for _, d := range []*device{phone, tablet} {
		var data map[string]string
		d.expect(protocol.TypeSilent, "notification.created", &data)
		if data["notification_id"] != "n1" {
			t.Fatalf("data = %v", data)
		}
	}
	w.expectNothing(phone, 7) // Repetido en user_ids, llega una vez.
	w.expectNothing(other, 8)
	if status := w.post(eventsKey, `{"event":"notification.created","user_ids":[99],"data":{}}`); status != http.StatusAccepted {
		t.Fatalf("sin nadie conectado: status = %d", status)
	}
}

func TestTheEventsRouteRejects(t *testing.T) {
	w := start(t, newCore(t), limits())
	d := w.connect(7)
	ids := func(n int) string { return strings.TrimSuffix(strings.Repeat("7,", n), ",") }
	event := func(name, users, data string) string {
		return fmt.Sprintf(`{"event":%q,"user_ids":[%s],"data":%s}`, name, users, data)
	}
	for _, key := range []string{"", "otra", messagesKey} {
		if status := w.post(key, event("notification.created", "7", "{}")); status != http.StatusUnauthorized {
			t.Errorf("llave %q: status = %d", key, status)
		}
	}
	object := func(size int) string { return `{"x":"` + strings.Repeat("x", size-8) + `"}` }
	for name, body := range map[string]string{
		"un mensaje del chat": event("message.new", "7", "{}"),
		"otro type":           `{"type":"message","event":"notification.created","user_ids":[7],"data":{}}`,
		"evento mal escrito":  event("Hola", "7", "{}"),
		"sin destinatarios":   event("notification.created", "", "{}"),
		"501 destinatarios":   event("notification.created", ids(501), "{}"),
		"id inválido":         event("notification.created", "0", "{}"),
		"sin data":            `{"event":"notification.created","user_ids":[7]}`,
		"data no es objeto":   event("notification.created", "7", "[1]"),
		"data de más":         event("notification.created", "7", object(4097)),
		"cuerpo enorme":       event("notification.created", "7", object(64<<10)),
		"no es JSON":          "hola",
		"dos objetos":         event("notification.created", "7", "{}") + "{}",
	} {
		if status := w.post(eventsKey, body); status != http.StatusBadRequest {
			t.Errorf("%s: status = %d", name, status)
		}
	}
	w.expectNothing(d, 7)
	if status := w.post(eventsKey, event("notification.created", ids(500), object(4096))); status != http.StatusAccepted {
		t.Fatalf("en el límite: status = %d", status)
	}
}

// El puerto de la app no debe ofrecer la ruta interna.
func TestTheInternalRouteIsNotPublic(t *testing.T) {
	w := start(t, newCore(t), limits())
	response, err := http.Post(w.public.URL+"/internal/v1/events", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", response.StatusCode)
	}
}

func TestLogsCarryNoContent(t *testing.T) {
	var mu sync.Mutex
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logs.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	w := start(t, newCore(t), limits())
	token := sign(t, 1, time.Minute)
	ws, _, err := w.dial(token)
	if err != nil {
		t.Fatal(err)
	}
	a := &device{t: t, ws: ws}
	a.next()
	id := uuid.NewString()
	a.send(id, "texto-secreto")
	a.expectMessage(protocol.TypeSystem, "message.ack")
	w.core.reject(500, "x")
	a.send(uuid.NewString(), "texto-secreto")
	a.next()
	expired := sign(t, 1, -time.Minute)
	_, _, _ = w.dial(expired)
	w.post("llave-equivocada", "{}")
	w.post(eventsKey, `{"event":"notification.created","user_ids":[1],"data":{"x":"texto-secreto"}}`)
	mu.Lock()
	defer mu.Unlock()
	text := logs.String()
	if !strings.Contains(text, id) || !strings.Contains(text, `"trace_id"`) || !strings.Contains(text, "token rejected") {
		t.Fatalf("faltan datos para seguir el mensaje: %s", text)
	}
	for _, secret := range []string{"texto-secreto", token, expired, messagesKey, eventsKey, "llave-equivocada"} {
		if strings.Contains(text, secret) {
			t.Errorf("los logs repiten %q", secret[:12])
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
