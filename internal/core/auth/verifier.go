// Package auth valida los access token de core-api.
package auth

import (
	"context"
	"crypto/rsa"
	"errors"
	"strconv"

	"github.com/golang-jwt/jwt/v5"

	"github.com/jalocompany/orbit/internal/core/ports"
)

// Keys busca la llave pública con la que se firmó un token.
type Keys interface {
	Key(ctx context.Context, id string) (*rsa.PublicKey, error)
}

// Verifier implementa ports.TokenVerifier.
type Verifier struct {
	keys   Keys
	parser *jwt.Parser
}

// NewVerifier exige firma RS256, ese emisor, esa audiencia y fecha de vencimiento.
func NewVerifier(keys Keys, issuer, audience string) *Verifier {
	return &Verifier{keys: keys, parser: jwt.NewParser(
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithIssuer(issuer), jwt.WithAudience(audience), jwt.WithExpirationRequired(),
	)}
}

type claims struct {
	TokenUse string `json:"token_use"`
	UserID   string `json:"user_id"`
	jwt.RegisteredClaims
}

// Verify implementa ports.TokenVerifier.
func (v *Verifier) Verify(ctx context.Context, token string) (ports.Identity, error) {
	var c claims
	_, err := v.parser.ParseWithClaims(token, &c, func(t *jwt.Token) (any, error) {
		id, _ := t.Header["kid"].(string)
		if id == "" {
			return nil, errors.New("missing kid")
		}
		return v.keys.Key(ctx, id)
	})
	if err != nil {
		return ports.Identity{}, err
	}
	// Un refresh token vive semanas: no debe servir para conectarse.
	if c.TokenUse != "access" {
		return ports.Identity{}, errors.New("not an access token")
	}
	userID, err := strconv.ParseInt(c.UserID, 10, 64)
	if err != nil || userID <= 0 {
		return ports.Identity{}, errors.New("missing or invalid user_id")
	}
	return ports.Identity{UserID: userID, ExpiresAt: c.ExpiresAt.Time}, nil
}
