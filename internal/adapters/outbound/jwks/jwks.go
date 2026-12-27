// Package jwks obtiene las llaves públicas con las que core-api firma sus tokens.
package jwks

import (
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/jalocompany/orbit/internal/core/ports"
)

const (
	timeout = 5 * time.Second
	// maxAge obliga a releer las llaves de vez en cuando, para olvidar las retiradas.
	maxAge = time.Hour
	// minInterval es lo mínimo entre dos lecturas: un token con una llave inventada no debe
	// convertirse en una petición a core-api.
	minInterval = 10 * time.Second
	minKeyBits  = 2048
)

// ErrUnknownKey dice que core-api no publica esa llave.
var ErrUnknownKey = errors.New("unknown signing key")

// Keys guarda las llaves y las vuelve a leer cuando hace falta.
type Keys struct {
	url    string
	client *http.Client
	now    func() time.Time

	fetching sync.Mutex // Una sola lectura a la vez.

	mu        sync.RWMutex
	keys      map[string]*rsa.PublicKey
	loadedAt  time.Time // Última lectura buena.
	triedAt   time.Time // Última lectura, buena o mala.
	lastError error
}

// New crea el lector. No hace ninguna petición hasta que se necesita una llave.
func New(url string) *Keys {
	return &Keys{url: url, client: &http.Client{Timeout: timeout}, now: time.Now}
}

// Key devuelve la llave con ese id.
func (k *Keys) Key(ctx context.Context, id string) (*rsa.PublicKey, error) {
	if key, fresh := k.cached(id); key != nil && fresh {
		return key, nil
	}
	k.refresh(ctx)
	k.mu.RLock()
	defer k.mu.RUnlock()
	if key := k.keys[id]; key != nil {
		return key, nil // Si core-api no responde, sirven las que ya había.
	}
	if k.lastError != nil {
		return nil, ports.ErrKeysUnavailable
	}
	return nil, ErrUnknownKey
}

// Health falla si no hay ninguna llave con la que validar.
func (k *Keys) Health(ctx context.Context) error {
	k.mu.RLock()
	loaded := len(k.keys) > 0
	k.mu.RUnlock()
	if loaded {
		return nil
	}
	k.refresh(ctx)
	k.mu.RLock()
	defer k.mu.RUnlock()
	if len(k.keys) == 0 {
		return ports.ErrKeysUnavailable
	}
	return nil
}

func (k *Keys) cached(id string) (key *rsa.PublicKey, fresh bool) {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.keys[id], k.now().Sub(k.loadedAt) < maxAge
}

func (k *Keys) refresh(ctx context.Context) {
	k.fetching.Lock()
	defer k.fetching.Unlock()
	k.mu.RLock()
	recent := !k.triedAt.IsZero() && k.now().Sub(k.triedAt) < minInterval
	k.mu.RUnlock()
	if recent {
		return
	}
	// Que se vaya quien preguntó no debe cancelar una lectura que sirve a todos.
	keys, err := k.fetch(context.WithoutCancel(ctx))
	k.mu.Lock()
	defer k.mu.Unlock()
	k.triedAt, k.lastError = k.now(), err
	if err != nil {
		slog.ErrorContext(ctx, "signing keys not refreshed", "error", err)
		return
	}
	k.keys, k.loadedAt = keys, k.triedAt
}

func (k *Keys) fetch(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, k.url, nil)
	if err != nil {
		return nil, err
	}
	response, err := k.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", response.StatusCode)
	}
	var set struct {
		Keys []struct {
			Kty, Use, Alg, Kid, N, E string
		}
	}
	if err := json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(&set); err != nil {
		return nil, fmt.Errorf("decode: %w", err)
	}
	keys := map[string]*rsa.PublicKey{}
	for _, raw := range set.Keys {
		if raw.Kty != "RSA" || raw.Kid == "" || raw.Use != "" && raw.Use != "sig" || raw.Alg != "" && raw.Alg != "RS256" {
			continue
		}
		key, err := publicKey(raw.N, raw.E)
		if err != nil {
			return nil, fmt.Errorf("key %s: %w", raw.Kid, err)
		}
		keys[raw.Kid] = key
	}
	if len(keys) == 0 {
		return nil, errors.New("no usable keys")
	}
	return keys, nil
}

func publicKey(n, e string) (*rsa.PublicKey, error) {
	modulus, err := base64.RawURLEncoding.DecodeString(n)
	if err != nil {
		return nil, fmt.Errorf("n: %w", err)
	}
	exponent, err := base64.RawURLEncoding.DecodeString(e)
	if err != nil {
		return nil, fmt.Errorf("e: %w", err)
	}
	key := &rsa.PublicKey{N: new(big.Int).SetBytes(modulus)}
	exp := new(big.Int).SetBytes(exponent)
	if key.N.BitLen() < minKeyBits || !exp.IsInt64() || exp.Int64() < 3 || exp.Int64() > 1<<31-1 {
		return nil, errors.New("weak or invalid key")
	}
	key.E = int(exp.Int64())
	return key, nil
}

// SetClock cambia el reloj. Solo para pruebas.
func (k *Keys) SetClock(now func() time.Time) { k.now = now }
