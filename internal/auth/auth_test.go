package auth

import (
	"github.com/golang-jwt/jwt/v5"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestBearer(t *testing.T) {
	tokens, err := NewTokens(strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	p := Principal{"r", Rider}
	raw, err := tokens.Issue(p, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	expired, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{Rider, jwt.RegisteredClaims{Subject: "r", Issuer: "tomato-live", ExpiresAt: jwt.NewNumericDate(time.Now().Add(-time.Hour))}}).SignedString(tokens.secret)
	if err != nil {
		t.Fatal(err)
	}
	handler := tokens.Require(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got, ok := FromContext(r.Context()); !ok || got != p {
			t.Fatal("principal missing")
		}
		w.WriteHeader(204)
	}))
	for token, want := range map[string]int{raw: 204, expired: 401, "": 401, raw + "bad": 401} {
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Errorf("got %d want %d", w.Code, want)
		}
	}
}
