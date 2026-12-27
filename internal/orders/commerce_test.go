package orders_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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
	"tomato-live/internal/payments"
)

const secret = "test-only-payment-secret"

func signature(ts int64, body string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	fmt.Fprintf(mac, "%d.%s", ts, body)
	return fmt.Sprintf("t=%d,v1=%x", ts, mac.Sum(nil))
}

func TestRejectedRequests(t *testing.T) {
	r := chi.NewRouter()
	tokens, _ := auth.NewTokens(strings.Repeat("x", 32))
	orders.Register(r, nil, tokens)
	payments.Register(r, nil, []byte(secret))
	now := time.Now().Unix()
	for _, sig := range []string{"", signature(now, "{} "), signature(now-301, "{}"), signature(now+310, "{}")} {
		req := httptest.NewRequest("POST", "/api/payments/webhook", strings.NewReader("{}"))
		req.Header.Set("X-Signature", sig)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatal(w.Code)
		}
	}
	for _, role := range []auth.Role{auth.Restaurant, auth.Rider, auth.Admin} {
		token, _ := tokens.Issue(auth.Principal{ID: "other", Role: role}, time.Hour)
		req := httptest.NewRequest("POST", "/api/orders", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
}

func TestCommerce(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := pgxpool.ParseConfig(url)
	must(err)
	schema := fmt.Sprintf("commerce_%d", time.Now().UnixNano())
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	defer pool.Close()
	exec := func(sql string, args ...any) { t.Helper(); _, err := pool.Exec(ctx, sql, args...); must(err) }
	exec("CREATE SCHEMA " + schema)
	defer exec("DROP SCHEMA " + schema + " CASCADE")
	must(db.Migrate(ctx, pool))
	tokens, err := auth.NewTokens(strings.Repeat("x", 32))
	must(err)
	r := chi.NewRouter()
	orders.Register(r, pool, tokens)
	payments.Register(r, pool, []byte(secret))
	actor := func(role auth.Role) (string, string) {
		var id string
		must(pool.QueryRow(ctx, "INSERT INTO actors(role) VALUES($1) RETURNING id", role).Scan(&id))
		token, err := tokens.Issue(auth.Principal{ID: id, Role: role}, time.Hour)
		must(err)
		return id, token
	}
	_, customer := actor(auth.Customer)
	_, other := actor(auth.Customer)
	rest, restaurant := actor(auth.Restaurant)
	rid, rider := actor(auth.Rider)
	exec("INSERT INTO restaurants(id,lat,lng) VALUES($1,1,2)", rest)
	exec("INSERT INTO riders(id,capacity) VALUES($1,2)", rid)
	const base = "/api/orders"
	const hook = "/api/payments/webhook"
	call := func(token, path, body, key string) *httptest.ResponseRecorder {
		method := "POST"
		if body == "" {
			method = "GET"
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("X-Signature", signature(time.Now().Unix(), body))
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	expect := func(w *httptest.ResponseRecorder, code int) string {
		t.Helper()
		if w.Code != code {
			t.Fatalf("want %d got %d %s", code, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	parallel := func(token, path, body, key string) []*httptest.ResponseRecorder {
		start := make(chan struct{})
		results := make(chan *httptest.ResponseRecorder, 8)
		for range cap(results) {
			go func() { <-start; results <- call(token, path, body, key) }()
		}
		close(start)
		var list []*httptest.ResponseRecorder
		for range cap(results) {
			list = append(list, <-results)
		}
		return list
	}
	check := func(sql string, args ...any) {
		t.Helper()
		var ok bool
		must(pool.QueryRow(ctx, sql, args...).Scan(&ok))
		if !ok {
			t.Fatal(sql)
		}
	}
	body := fmt.Sprintf(`{"restaurant_id":"%s","total":125,"delivery_address":{"lat":1,"lng":2}}`, rest)
	for i, end := range []string{"DELIVERED", "CANCELLED", "CANCELLED", "CANCELLED"} {
		key := fmt.Sprint(i)
		responses := parallel(customer, base, body, key)
		first := expect(responses[0], 201)
		for _, w := range responses {
			if expect(w, 201) != first {
				t.Fatal("different replay")
			}
		}
		var o orders.Order
		must(json.Unmarshal([]byte(first), &o))
		path := base + "/" + o.ID
		expect(call(other, path, "", ""), 404)
		expect(call(customer, path, "", ""), 200)
		expect(call(customer, base, strings.Replace(body, ":125,", ":126,", 1), key), 409)
		status := func(token, to string, code int) {
			t.Helper()
			expect(call(token, path+"/status", `{"status":"`+to+`"}`, ""), code)
		}
		status(restaurant, "ACCEPTED", 409)
		if i == 3 {
			status(customer, "CANCELLED", 200)
		}
		event := fmt.Sprintf(`{"id":"event%s","type":"payment.succeeded","data":{"order_id":"%s","amount":125}}`, key, o.ID)
		expect(call("", hook, strings.Replace(event, "125}", "124}", 1), ""), 400)
		paymentWins := 0
		for _, w := range parallel("", hook, event, "") {
			if w.Code == 200 {
				paymentWins++
			} else {
				expect(w, 409)
			}
		}
		if paymentWins != 1 {
			t.Fatalf("got %d successful webhook responses, want one", paymentWins)
		}
		expect(call("", hook, event, ""), 409)
		expect(call("", hook, strings.Replace(event, "event", "different", 1), ""), 409)
		expect(call("", hook, strings.Replace(event, "125}", "126}", 1), ""), 409)
		check("SELECT count(*)=1 FROM webhook_events WHERE order_id=$1", o.ID)
		if i == 3 {
			check("SELECT refund_required FROM orders WHERE id=$1", o.ID)
			continue
		}
		status(customer, "ACCEPTED", 403)
		status(restaurant, "ACCEPTED", 200)
		status(restaurant, "READY", 200)
		check("SELECT count(*)=1 FROM outbox WHERE topic='dispatch:attempt' AND payload->>'order_id'=$1 AND payload ? 'traceparent' AND payload ? 'request_id'", o.ID)
		token := restaurant
		if i == 1 {
			exec("INSERT INTO dispatch_offers(order_id,rider_id) VALUES($1,$2)", o.ID, rid)
			exec("UPDATE riders SET reserved_count=1 WHERE id=$1", rid)
		} else {
			exec("INSERT INTO dispatch_offers(order_id,rider_id,status) VALUES($1,$2,'ACCEPTED')", o.ID, rid)
			exec("UPDATE riders SET active_order_count=1 WHERE id=$1", rid)
			exec("UPDATE orders SET assigned_rider_id=$2 WHERE id=$1", o.ID, rid)
			if i == 0 {
				status(rider, "PICKED_UP", 200)
				token = rider
			}
		}
		wins := 0
		for _, w := range parallel(token, path+"/status", `{"status":"`+end+`"}`, "") {
			if w.Code == 200 {
				wins++
			} else {
				expect(w, 409)
			}
		}
		if wins != 1 {
			t.Fatal(wins)
		}
		check("SELECT reserved_count=0 AND active_order_count=0 FROM riders WHERE id=$1", rid)
		if expect(call(customer, base, " "+body, key), 201) != first {
			t.Fatal("changed creation response")
		}
	}
}
