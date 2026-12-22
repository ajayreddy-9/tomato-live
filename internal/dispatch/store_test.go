package dispatch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/db"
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
}
