package observability

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRateLimit(t *testing.T) {
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		t.Skip("set REDIS_ADDR")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	defer client.Close()
	peer := time.Now().String()
	key := "limit:peer:" + digest(peer)
	ctx := context.Background()
	defer client.Del(ctx, key)
	if err := client.Set(ctx, key, 20000, time.Minute).Err(); err != nil {
		t.Fatal(err)
	}
	handler := RateLimit(client, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	req := httptest.NewRequest("GET", "/api/orders", nil)
	req.RemoteAddr = peer
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != 429 || res.Header().Get("Retry-After") == "" {
		t.Fatalf("got %d", res.Code)
	}
}

func TestRateLimitExemptsWebhookAndNonAPI(t *testing.T) {
	handler := RateLimit(nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/api/payments/webhook"} {
		req := httptest.NewRequest("POST", path, nil)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != 204 {
			t.Fatalf("%s got %d, want 204", path, res.Code)
		}
	}
}
