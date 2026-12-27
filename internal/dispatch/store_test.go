package dispatch

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/db"
	"tomato-live/internal/auth"
	"tomato-live/internal/orders"
	"tomato-live/internal/riders"
)

type ranked []riders.Candidate

func (m ranked) Nearby(context.Context, float64, float64, float64) ([]riders.Candidate, error) {
	return m, nil
}
func (m ranked) Online(context.Context, string) (bool, error) { return true, nil }

func TestDispatchRace(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("dispatch_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	one := func(q string, args ...any) string {
		t.Helper()
		var id string
		if err := pool.QueryRow(ctx, q, args...).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO actors(role) VALUES ('customer'),('restaurant'),('rider'),('rider');
 INSERT INTO restaurants(id,lat,lng) SELECT id,17,78 FROM actors WHERE role='restaurant';
 INSERT INTO riders(id,capacity) SELECT id,1 FROM actors WHERE role='rider'`)
	makeOrder := func() string {
		return one(`INSERT INTO orders(customer_id,restaurant_id,total,delivery_lat,delivery_lng,idempotency_key,request_hash,creation_response,status,payment_status)
 SELECT a.id,r.id,100,17,78,gen_random_uuid()::text,'hash','{}','READY','SUCCEEDED' FROM actors a,restaurants r WHERE a.role='customer' RETURNING id`)
	}
	first := one("SELECT id FROM riders ORDER BY id LIMIT 1")
	second := one("SELECT id FROM riders ORDER BY id DESC LIMIT 1")
	s := New(pool, ranked{{RiderID: first}, {RiderID: second}}, 5)
	id := makeOrder()
	race := func(n int, fn func(int) error, want int) {
		t.Helper()
		start := make(chan struct{})
		ch := make(chan error, n)
		for i := range n {
			go func() { <-start; ch <- fn(i) }()
		}
		close(start)
		wins := 0
		for range n {
			err := <-ch
			if err == nil {
				wins++
			} else if !errors.Is(err, conflict) {
				t.Error(err)
			}
		}
		if wins != want {
			t.Fatalf("got %d successes, want %d", wins, want)
		}
	}
	race(16, func(int) error { return s.reconcile(ctx, id) }, 16)
	list, err := s.Offers(ctx, first)
	if err != nil || len(list) != 1 {
		t.Fatalf("offers %v: %v", list, err)
	}
	old := list[0].ID
	exec("UPDATE dispatch_offers SET created_at=now()-interval '31 seconds',expires_at=now() WHERE id=$1", old)
	if _, err := s.Accept(ctx, first, old); !errors.Is(err, conflict) {
		t.Fatalf("late accept: %v", err)
	}
	race(12, func(int) error { return s.reconcile(ctx, id) }, 12)
	list, err = s.Offers(ctx, second)
	if err != nil || len(list) != 1 {
		t.Fatalf("redispatch %v: %v", list, err)
	}
	race(32, func(int) error { _, err := s.Accept(ctx, second, list[0].ID); return err }, 1)
	if one("SELECT assigned_rider_id FROM orders WHERE id=$1", id) != second {
		t.Fatal("wrong assignment")
	}
	if one("SELECT active_order_count::text||':'||reserved_count FROM riders WHERE id=$1", second) != "1:0" {
		t.Fatal("failed reservation conversion")
	}
	ids := make([]string, 24)
	for i := range ids {
		ids[i] = makeOrder()
	}
	race(len(ids), func(i int) error { return s.reconcile(ctx, ids[i]) }, len(ids))
	if one("SELECT count(*)::text FROM dispatch_offers WHERE status='PENDING'") != "1" {
		t.Fatal("expected one remaining slot")
	}
	if one("SELECT reserved_count::text FROM riders WHERE id=$1", first) != "1" {
		t.Fatal("invalid reservation count")
	}
	if err := s.recoverOrders(ctx); err != nil {
		t.Fatal(err)
	}
	t.Run("expired partner cannot invalidate a live offer", func(t *testing.T) {
		rider := one("INSERT INTO actors(role) VALUES ('rider') RETURNING id")
		exec("INSERT INTO riders(id,capacity) VALUES($1,2)", rider)
		store := New(pool, ranked{{RiderID: rider}}, 5)
		older, newer := makeOrder(), makeOrder()
		for _, id := range []string{older, newer} {
			if err := store.reconcile(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
		// Simulate delayed expiry cleanup and a route that would fail the batch check.
		exec("UPDATE dispatch_offers SET created_at=now()-interval '31 seconds', expires_at=now() WHERE order_id=$1", older)
		exec("UPDATE orders SET delivery_lat=18 WHERE id=$1", older)
		live := one("SELECT id FROM dispatch_offers WHERE order_id=$1", newer)
		if _, err := store.Accept(ctx, rider, live); err != nil {
			t.Fatal(err)
		}
		if err := store.reconcile(ctx, older); err != nil {
			t.Fatal(err)
		}
		if one("SELECT active_order_count::text||':'||reserved_count FROM riders WHERE id=$1", rider) != "1:0" {
			t.Fatal("expected one assignment and no reservations after cleanup")
		}
	})
	// A second order can share a rider only while both pickups and drops are compatible.
	batchRider := one(`INSERT INTO actors(role) VALUES ('rider') RETURNING id`)
	exec("INSERT INTO riders(id,capacity) VALUES($1,2)", batchRider)
	batch := New(pool, ranked{{RiderID: batchRider}}, 5)
	firstOrder := makeOrder()
	if err := batch.reconcile(ctx, firstOrder); err != nil {
		t.Fatal(err)
	}
	offers, err := batch.Offers(ctx, batchRider)
	if err != nil || len(offers) != 1 {
		t.Fatalf("first batch offer %v %v", offers, err)
	}

	firstOffer := offers[0].ID
	incompatible := makeOrder()
	exec("UPDATE orders SET delivery_lat=18 WHERE id=$1", incompatible)
	if err := batch.reconcile(ctx, incompatible); err != nil {
		t.Fatal(err)
	}
	offers, err = batch.Offers(ctx, batchRider)
	if err != nil || len(offers) != 1 || offers[0].ID != firstOffer {
		t.Fatalf("incompatible order used the remaining reservation: %v %v", offers, err)
	}
	compatible := makeOrder()
	if err := batch.reconcile(ctx, compatible); err != nil {
		t.Fatal(err)
	}
	offers, err = batch.Offers(ctx, batchRider)
	if err != nil || len(offers) != 2 {
		t.Fatalf("expected two compatible pending offers: %v %v", offers, err)
	}
	var secondOffer string
	for _, offer := range offers {
		if offer.OrderID == compatible {
			secondOffer = offer.ID
		}
	}
	if secondOffer == "" {
		t.Fatal("missing second batch reservation")
	}
	if _, err := batch.Accept(ctx, batchRider, firstOffer); err != nil {
		t.Fatal(err)
	}
	exec("UPDATE orders SET delivery_lat=18 WHERE id=$1", compatible)
	if _, err := batch.Accept(ctx, batchRider, secondOffer); !errors.Is(err, conflict) {
		t.Fatalf("changed route accepted: %v", err)
	}
	exec("UPDATE orders SET delivery_lat=17 WHERE id=$1", compatible)
	if err := batch.reconcile(ctx, compatible); err != nil {
		t.Fatal(err)
	}
	offers, err = batch.Offers(ctx, batchRider)
	if err != nil || len(offers) != 1 {
		t.Fatalf("retry offer %v %v", offers, err)
	}
	if _, err := batch.Accept(ctx, batchRider, offers[0].ID); err != nil {
		t.Fatal(err)
	}
	if one("SELECT active_order_count::text||':'||reserved_count FROM riders WHERE id=$1", batchRider) != "2:0" {
		t.Fatal("invalid batch capacity")
	}

	surgeRider := one(`INSERT INTO actors(role) VALUES ('rider') RETURNING id`)
	idleRider := one(`INSERT INTO actors(role) VALUES ('rider') RETURNING id`)
	exec("INSERT INTO riders(id,capacity) VALUES($1,2),($2,2)", surgeRider, idleRider)
	single := New(pool, ranked{{RiderID: surgeRider}}, 5)
	pickupOrder := makeOrder()
	if err := single.reconcile(ctx, pickupOrder); err != nil {
		t.Fatal(err)
	}
	offers, err = single.Offers(ctx, surgeRider)
	if err != nil || len(offers) != 1 {
		t.Fatalf("surge setup %v %v", offers, err)
	}
	if _, err = single.Accept(ctx, surgeRider, offers[0].ID); err != nil {
		t.Fatal(err)
	}
	surge := New(pool, ranked{{RiderID: idleRider, DistanceKM: 0}, {RiderID: surgeRider, DistanceKM: 0.3}}, 5)
	order := makeOrder()
	if err := surge.reconcile(ctx, order); err != nil {
		t.Fatal(err)
	}
	offers, err = surge.Offers(ctx, idleRider)
	if err != nil || len(offers) != 1 || offers[0].OrderID != order {
		t.Fatalf("farther rider selected %v %v", offers, err)
	}
	tiedRider := one(`INSERT INTO actors(role) VALUES ('rider') RETURNING id`)
	exec("INSERT INTO riders(id,capacity) VALUES($1,2)", tiedRider)
	tied := New(pool, ranked{{RiderID: tiedRider, DistanceKM: 0.3}, {RiderID: surgeRider, DistanceKM: 0.3}}, 5)
	order = makeOrder()
	if err := tied.reconcile(ctx, order); err != nil {
		t.Fatal(err)
	}
	offers, err = tied.Offers(ctx, surgeRider)
	if err != nil || len(offers) != 1 || offers[0].OrderID != order {
		t.Fatalf("surge tie preference %v %v", offers, err)
	}

	// Hold the rider row as batch acceptance would, and prove pickup waits for it.
	batchOffer := offers[0].ID
	tokens, err := auth.NewTokens(strings.Repeat("x", 32))
	if err != nil {
		t.Fatal(err)
	}
	token, err := tokens.Issue(auth.Principal{ID: surgeRider, Role: auth.Rider}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	orders.Register(router, pool, tokens)
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback(ctx)
	var blockerPID int32
	if err := lock.QueryRow(ctx, "SELECT pg_backend_pid() FROM riders WHERE id=$1 FOR UPDATE", surgeRider).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	pickupCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pickup := make(chan int, 1)
	go func() {
		req := httptest.NewRequest(http.MethodPost, "/api/orders/"+pickupOrder+"/status", strings.NewReader(`{"status":"PICKED_UP"}`)).WithContext(pickupCtx)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, req)
		pickup <- response.Code
	}()
	for {
		var blocked bool
		err := pool.QueryRow(pickupCtx, `SELECT EXISTS (
            SELECT FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))
        )`, blockerPID).Scan(&blocked)
		if err != nil {
			t.Fatalf("pickup did not wait for rider lock: %v", err)
		}
		if blocked {
			break
		}
		select {
		case status := <-pickup:
			t.Fatalf("pickup completed before rider lock was released: %d", status)
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case status := <-pickup:
		if status != http.StatusOK {
			t.Fatalf("pickup returned %d", status)
		}
	case <-pickupCtx.Done():
		t.Fatal(pickupCtx.Err())
	}
	if _, err := tied.Accept(ctx, surgeRider, batchOffer); !errors.Is(err, conflict) {
		t.Fatalf("batch accepted after pickup: %v", err)
	}
	if one("SELECT reserved_count::text FROM riders WHERE id=$1", surgeRider) != "0" {
		t.Fatal("invalidated batch retained its reservation")
	}

}
