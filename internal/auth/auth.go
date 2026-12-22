package auth

import (
	"context"
	"errors"
	"github.com/golang-jwt/jwt/v5"
	"net/http"
	"strings"
	"time"
)

type Role string

const (
	Customer   Role = "customer"
	Restaurant Role = "restaurant"
	Rider      Role = "rider"
	Admin      Role = "admin"
)

type Principal struct {
	ID   string
	Role Role
}
type claims struct {
	Role Role `json:"role"`
	jwt.RegisteredClaims
}
type Tokens struct{ secret []byte }

var ErrInvalid = errors.New("invalid credentials")

func NewTokens(secret string) (*Tokens, error) {
	if len(secret) < 32 {
		return nil, errors.New("JWT secret requires at least 32 bytes")
	}
	return &Tokens{[]byte(secret)}, nil
}
func (p Principal) valid() bool {
	return p.ID != "" && (p.Role == Customer || p.Role == Restaurant || p.Role == Rider || p.Role == Admin)
}
func (t *Tokens) Issue(p Principal, ttl time.Duration) (string, error) {
	if !p.valid() || ttl <= 0 {
		return "", ErrInvalid
	}
	c := claims{p.Role, jwt.RegisteredClaims{Subject: p.ID, Issuer: "tomato-live", ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl))}}
	return jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.secret)
}
func (t *Tokens) Verify(raw string) (Principal, error) {
	var c claims
	token, err := jwt.ParseWithClaims(raw, &c, func(*jwt.Token) (any, error) { return t.secret, nil }, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuer("tomato-live"))
	p := Principal{c.Subject, c.Role}
	if err != nil || !token.Valid || !p.valid() {
		return Principal{}, ErrInvalid
	}
	return p, nil
}

type key struct{}

func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(key{}).(Principal)
	return p, ok
}
func (t *Tokens) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Fields(r.Header.Get("Authorization"))
		if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") {
			if p, err := t.Verify(parts[1]); err == nil {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), key{}, p)))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(401)
		_, _ = w.Write([]byte(`{"error":{"code":"UNAUTHORIZED","message":"Valid bearer token required","details":{}}}`))
	})
}
