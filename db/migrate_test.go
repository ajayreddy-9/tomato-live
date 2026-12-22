package db

import (
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"testing"
	"time"
)

func TestSchema(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("test_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	run := func(q string) {
		t.Helper()
		if _, err := p.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	run("CREATE SCHEMA " + schema)
	defer run("DROP SCHEMA " + schema + " CASCADE")
	for range 2 {
		if err := Migrate(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	run(`INSERT INTO actors(role) VALUES ('customer'),('rider'),('restaurant');
 INSERT INTO riders(id,capacity) SELECT id,1 FROM actors WHERE role='rider';
 INSERT INTO restaurants(id,lat,lng) SELECT id,17,78 FROM actors WHERE role='restaurant';`)
	create := `INSERT INTO orders(customer_id,restaurant_id,total,delivery_lat,delivery_lng,idempotency_key,request_hash,creation_response)
 SELECT a.id,r.id,500,17,78,'key','hash','{}' FROM actors a,restaurants r WHERE a.role='customer'`
	run(create)
	reject := func(q, code string) {
		t.Helper()
		_, err := p.Exec(ctx, q)
		var e *pgconn.PgError
		if !errors.As(err, &e) || e.Code != code {
			t.Fatalf("expected %s, got %v", code, err)
		}
	}
	reject(create, "23505")
	reject("UPDATE orders SET status='ACCEPTED'", "23514")
	reject("INSERT INTO webhook_events(event_id,order_id,amount) SELECT 'a',id,501 FROM orders", "23503")
	run("INSERT INTO webhook_events(event_id,order_id,amount) SELECT 'a',id,500 FROM orders")
	reject("INSERT INTO webhook_events(event_id,order_id,amount) SELECT 'b',id,500 FROM orders", "23505")
	run("UPDATE orders SET payment_status='SUCCEEDED',status='READY'")
	offer := "INSERT INTO dispatch_offers(order_id,rider_id) SELECT o.id,r.id FROM orders o,riders r"
	run(offer)
	reject(offer, "23505")
	run("UPDATE riders SET reserved_count=1")
	reject("UPDATE riders SET active_order_count=1", "23514")
	run("UPDATE riders SET reserved_count=0,active_order_count=1")
	// One active delivery, two remaining slots, 32 concurrent claimants.
	run("UPDATE riders SET capacity=3")
	results := make(chan error, 32)
	start := make(chan struct{})
	for range 32 {
		go func() {
			<-start
			_, err := p.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count+1")
			results <- err
		}()
	}
	close(start)
	successes := 0
	for range 32 {
		err := <-results
		if err == nil {
			successes++
			continue
		}
		var e *pgconn.PgError
		if !errors.As(err, &e) || e.Code != "23514" {
			t.Error(err)
		}
	}
	if successes != 2 {
		t.Fatalf("reserved %d slots, expected 2", successes)
	}
}
