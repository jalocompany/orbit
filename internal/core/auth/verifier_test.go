package auth_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/jalocompany/orbit/internal/adapters/outbound/jwks"
	"github.com/jalocompany/orbit/internal/core/auth"
	"github.com/jalocompany/orbit/internal/core/ports"
)

// issuer publica sus llaves y firma como core-api.
type issuer struct {
	url  string
	hits atomic.Int64
	down atomic.Bool

	mu   sync.Mutex
	keys map[string]*rsa.PrivateKey
}

func newIssuer(t *testing.T) *issuer {
	t.Helper()
	i := &issuer{keys: map[string]*rsa.PrivateKey{}}
	i.add(t, "k1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		i.hits.Add(1)
		if i.down.Load() {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		i.mu.Lock()
		defer i.mu.Unlock()
		list := []any{}
		for id, key := range i.keys {
			list = append(list, map[string]any{"kty": "RSA", "use": "sig", "alg": "RS256", "kid": id, "key_ops": []string{"verify"},
				"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes())})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": list})
	}))
	t.Cleanup(server.Close)
	i.url = server.URL
	return i
}

func (i *issuer) add(t *testing.T, id string) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys[id] = key
}

// token firma un access token con los mismos claims que core-api, más los cambios. Un valor
// nil quita el claim.
func (i *issuer) token(t *testing.T, kid string, changes jwt.MapClaims) string {
	t.Helper()
	claims := jwt.MapClaims{
		"iss": "jalo-api", "aud": []string{"jalo-api"}, "sub": "42", "user_id": "42", "token_use": "access", "is_verified": true,
		"iat": time.Now().Unix(), "exp": time.Now().Add(15 * time.Minute).Unix(), "sid": "c2Vzc2lvbg==", "jti": "id",
	}
	maps.Copy(claims, changes)
	maps.DeleteFunc(claims, func(_ string, v any) bool { return v == nil })
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = kid
	i.mu.Lock()
	defer i.mu.Unlock()
	text, err := token.SignedString(i.keys[kid])
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func verifier(i *issuer) *auth.Verifier {
	return auth.NewVerifier(jwks.New(i.url), "jalo-api", "jalo-api")
}

func TestAcceptsACoreAPIAccessToken(t *testing.T) {
	i := newIssuer(t)
	expires := time.Now().Add(15 * time.Minute).Truncate(time.Second)
	who, err := verifier(i).Verify(context.Background(), i.token(t, "k1", jwt.MapClaims{"exp": expires.Unix()}))
	if err != nil || who.UserID != 42 || !who.ExpiresAt.Equal(expires) {
		t.Fatalf("identidad = %+v, %v", who, err)
	}
}

func TestRejectsOtherTokens(t *testing.T) {
	i := newIssuer(t)
	v := verifier(i)
	hmac := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"iss": "jalo-api", "aud": "jalo-api", "user_id": "42", "token_use": "access", "exp": time.Now().Add(time.Hour).Unix()})
	hmac.Header["kid"] = "k1"
	symmetric, err := hmac.SignedString([]byte("k1"))
	if err != nil {
		t.Fatal(err)
	}
	other := newIssuer(t)
	for name, token := range map[string]string{
		"vencido":         i.token(t, "k1", jwt.MapClaims{"exp": time.Now().Add(-time.Second).Unix()}),
		"sin vencimiento": i.token(t, "k1", jwt.MapClaims{"exp": nil}),
		// Un refresh de core-api tampoco trae iss, aud ni user_id; aquí se aísla token_use.
		"refresh":              i.token(t, "k1", jwt.MapClaims{"token_use": "refresh"}),
		"refresh de core-api":  i.token(t, "k1", jwt.MapClaims{"token_use": "refresh", "iss": nil, "aud": nil, "user_id": nil}),
		"otro emisor":          i.token(t, "k1", jwt.MapClaims{"iss": "accounts"}),
		"otra audiencia":       i.token(t, "k1", jwt.MapClaims{"aud": []string{"studio"}}),
		"sin user_id":          i.token(t, "k1", jwt.MapClaims{"user_id": nil}),
		"user_id no es número": i.token(t, "k1", jwt.MapClaims{"user_id": "ana"}),
		"firmado con otra":     other.token(t, "k1", nil),
		"HS256":                symmetric,
		"basura":               "a.b.c",
	} {
		if who, err := v.Verify(context.Background(), token); err == nil {
			t.Errorf("%s: aceptó a %+v", name, who)
		}
	}
}

func TestANewKeyIsPickedUp(t *testing.T) {
	i := newIssuer(t)
	keys := jwks.New(i.url)
	clock := time.Now()
	keys.SetClock(func() time.Time { return clock })
	v := auth.NewVerifier(keys, "jalo-api", "jalo-api")
	if _, err := v.Verify(context.Background(), i.token(t, "k1", nil)); err != nil {
		t.Fatal(err)
	}
	i.add(t, "k2")
	clock = clock.Add(time.Minute)
	if _, err := v.Verify(context.Background(), i.token(t, "k2", nil)); err != nil {
		t.Fatalf("no refrescó las llaves: %v", err)
	}
}

func TestInventedKeysDoNotFloodCoreAPI(t *testing.T) {
	i := newIssuer(t)
	fake := newIssuer(t)
	fake.add(t, "inventada")
	v, token := verifier(i), fake.token(t, "inventada", nil)
	var wg sync.WaitGroup
	for range 200 {
		wg.Go(func() {
			if _, err := v.Verify(context.Background(), token); !errors.Is(err, jwks.ErrUnknownKey) {
				t.Errorf("err = %v", err)
			}
		})
	}
	wg.Wait()
	if hits := i.hits.Load(); hits != 1 {
		t.Fatalf("pidió las llaves %d veces", hits)
	}
}

func TestKeysSurviveACoreAPIOutage(t *testing.T) {
	i := newIssuer(t)
	keys := jwks.New(i.url)
	clock := time.Now()
	keys.SetClock(func() time.Time { return clock })
	v := auth.NewVerifier(keys, "jalo-api", "jalo-api")
	if _, err := v.Verify(context.Background(), i.token(t, "k1", nil)); err != nil {
		t.Fatal(err)
	}
	i.down.Store(true)
	clock = clock.Add(2 * time.Hour)
	if _, err := v.Verify(context.Background(), i.token(t, "k1", nil)); err != nil {
		t.Fatalf("debía usar las llaves que ya tenía: %v", err)
	}
	// Sin haberlas leído nunca no se puede decir que el token sea malo.
	if _, err := verifier(i).Verify(context.Background(), i.token(t, "k1", nil)); !errors.Is(err, ports.ErrKeysUnavailable) {
		t.Fatalf("err = %v", err)
	}
}
