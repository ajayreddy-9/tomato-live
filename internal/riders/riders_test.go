package riders

import (
	"crypto/rand"
	"fmt"
	"math"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/redis/go-redis/v9"

	"tomato-live/internal/auth"
)

const riderID = "00000000-0000-4000-8000-000000000001"

func TestValidation(t *testing.T) {
	s := NewStore(nil)
	for _, p := range [][2]float64{{math.NaN(), 0}, {0, math.Inf(1)}, {-85.05112879, 0}, {0, -181}} {
		if s.Update(t.Context(), "a", p[0], p[1]) == nil {
			t.Errorf("accepted %v", p)
		}
		if _, err := s.Nearby(t.Context(), p[0], p[1], 5); err == nil {
			t.Errorf("searched %v", p)
		}
	}
	for _, radius := range []float64{0, -1, math.NaN(), math.Inf(1)} {
		if _, err := s.Nearby(t.Context(), 0, 0, radius); err == nil {
			t.Errorf("radius %v", radius)
		}
	}
	if !validPoint(85.05112878, -180) {
		t.Fatal("boundary rejected")
	}
}

func TestLocation(t *testing.T) {
	ctx := t.Context()
	addr := os.Getenv("REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:6379"
	}
	c := redis.NewClient(&redis.Options{Addr: addr})
	defer c.Close()
	if err := c.Ping(ctx).Err(); err != nil {
		if os.Getenv("REDIS_ADDR") == "" {
			t.Skipf("local Redis unavailable: %v", err)
		}
		t.Fatal(err)
	}
	s := NewStore(c)
	s.prefix = fmt.Sprintf("test:riders:%x:", rand.Text())
	geo := s.prefix + "geo:riders"
	keys := []string{geo}
	for _, id := range []string{riderID, "far", "outside", "expired"} {
		base := s.prefix + "rider:" + id
		keys = append(keys, base+":online", base+":location")
	}
	defer func() {
		if err := c.Del(ctx, keys...).Err(); err != nil {
			t.Error(err)
		}
	}()
	tokens, err := auth.NewTokens(strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	Register(router, s, tokens)
	const body = `{"lat":0,"lng":0.01}`
	post := func(role auth.Role, id, payload string, want int) {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/riders/"+riderID+"/location", strings.NewReader(payload))
		if role != "" {
			token, err := tokens.Issue(auth.Principal{ID: id, Role: role}, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s got %d want %d: %s", payload, w.Code, want, w.Body)
		}
	}
	post("", "", body, 401)
	post(auth.Customer, riderID, body, 403)
	post(auth.Rider, "other", body, 403)
	for _, bad := range []string{`{"lat":0}`, `{"lat":null,"lng":0}`, `{"lat":86,"lng":0}`, `{"lat":0,"lng":181}`, `{"lat":1e999,"lng":0}`, body + body} {
		post(auth.Rider, riderID, bad, 400)
	}
	if c.Exists(ctx, geo).Val() != 0 {
		t.Fatal("invalid request wrote location")
	}
	seed := func(id string, lng float64) {
		t.Helper()
		if err := s.Update(ctx, id, 0, lng); err != nil {
			t.Fatal(err)
		}
	}
	seed("far", 0.03)
	seed("outside", 0.1)
	seed("expired", 0)
	seed(riderID, 0.2)
	base := s.prefix + "rider:" + riderID
	online := base + ":online"
	if err := c.Expire(ctx, online, time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	post(auth.Rider, riderID, body, 204)
	if ttl := c.PTTL(ctx, online).Val(); ttl < 58*time.Second || ttl > 60*time.Second {
		t.Fatalf("TTL %v", ttl)
	}
	loc := base + ":location"
	if c.HGet(ctx, loc, "lat").Val() != "0" || c.HGet(ctx, loc, "lng").Val() != "0.01" {
		t.Fatal("latest point missing")
	}
	if ms, err := c.HGet(ctx, loc, "last_seen_ms").Int64(); err != nil || ms <= 0 {
		t.Fatal("missing timestamp", err)
	}
	if err := c.Expire(ctx, s.prefix+"rider:expired:online", 0).Err(); err != nil {
		t.Fatal(err)
	}
	got, err := s.Nearby(ctx, 0, 0, 5)
	if err != nil || len(got) != 2 || got[0].RiderID != riderID || got[1].RiderID != "far" || math.Abs(got[0].DistanceKM-1.112) > 0.01 || got[1].DistanceKM <= got[0].DistanceKM {
		t.Fatalf("nearby %+v %v", got, err)
	}
	if err := c.ZScore(ctx, geo, "expired").Err(); err != redis.Nil {
		t.Fatalf("stale member: %v", err)
	}
}
