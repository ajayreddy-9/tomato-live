// Package auth validates bearer tokens and carries authenticated identities through HTTP requests.
package auth

import (
	"context"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	"net/http"
	"strings"
	"time"
)

// Role identifies the permissions assigned to an actor.
type Role string

// Supported actor roles.
const (
	Customer   Role = "customer"
	Restaurant Role = "restaurant"
	Rider      Role = "rider"
	Admin      Role = "admin"
)

// Principal binds an authenticated actor ID to its role.
type Principal struct {
	ID   string
	Role Role
}
type claims struct {
	Role Role `json:"role"`
	jwt.RegisteredClaims
}

// Tokens signs and verifies expiring Tomato Live credentials.
type Tokens struct{ secret []byte }

// ErrInvalid indicates invalid claims, expiry or signature.
var ErrInvalid = errors.New("invalid credentials")

// NewTokens requires at least 32 bytes of signing material.
func NewTokens(secret string) (*Tokens, error) {
	if len(secret) < 32 {
		return nil, errors.New("JWT secret requires at least 32 bytes")
	}
	return &Tokens{[]byte(secret)}, nil
}
func (p Principal) valid() bool {
	return p.ID != "" && (p.Role == Customer || p.Role == Restaurant || p.Role == Rider || p.Role == Admin)
}

// Issue signs a principal for the specified positive lifetime.
func (t *Tokens) Issue(p Principal, ttl time.Duration) (string, error) {
	if !p.valid() || ttl <= 0 {
		return "", ErrInvalid
	}
	c := claims{p.Role, jwt.RegisteredClaims{Subject: p.ID, Issuer: "tomato-live", ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl))}}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.secret)
}

// Verify checks the issuer, signing algorithm, expiry and identity.
func (t *Tokens) Verify(raw string) (Principal, error) {
	p, _, err := t.verify(raw)
	return p, err
}
func (t *Tokens) verify(raw string) (Principal, time.Time, error) {
	var c claims
	token, err := jwt.ParseWithClaims(raw, &c, func(*jwt.Token) (any, error) { return t.secret, nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuer("tomato-live"))
	p := Principal{c.Subject, c.Role}
	if err != nil || !token.Valid || !p.valid() {
		return Principal{}, time.Time{}, ErrInvalid
	}
	return p, c.ExpiresAt.Time, nil
}

type key struct{}

// FromContext returns the authenticated principal when middleware has established one.
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(key{}).(Principal)
	return p, ok
}

// Require rejects invalid bearer tokens and bounds request lifetime by token expiry.
func (t *Tokens) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if p, expires, err := t.verify(parts[1]); err == nil {
				ctx, cancel := context.WithDeadline(r.Context(), expires)
				defer cancel()
				next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, key{}, p)))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHORIZED","message":"Valid bearer token required","details":{}}}`))
	})
}
