// Command simulate drives a city of moving riders through the public HTTP contract.
package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"sync"
	"time"
)

type actor struct {
	ID, Token string
	Capacity  int
}
type offer struct {
	ID    string `json:"offer_id"`
	Order string `json:"order_id"`
}
type point struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
}
type object = map[string]any

var base = flag.String("base", "http://127.0.0.1:8080", "isolated test server URL")
var count = flag.Int("orders", 200, "number of orders")
var window = flag.Duration("window", 5*time.Second, "spread order releases over this duration")
var pickupWait = flag.Duration("pickup-wait", 0, "maximum wait for a compatible second assignment before pickup")
var hold = flag.Duration("delivery", 10*time.Second, "simulated time until delivery")
var secret = os.Getenv("WEBHOOK_SECRET")
var client = &http.Client{Timeout: 15 * time.Second, Transport: &http.Transport{MaxIdleConns: 128, MaxIdleConnsPerHost: 128}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

type responseError struct {
	method, path string
	status       int
}

func (e *responseError) Error() string { return fmt.Sprintf("%s %s: %d", e.method, e.path, e.status) }

func call(ctx context.Context, path string, a actor, data any, key string, out any) error {
	method := "GET"
	var body []byte
	if data != nil {
		method = "POST"
		var err error
		body, err = json.Marshal(data)
		if err != nil {
			return err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, *base+"/api/"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if a.Token != "" {
		req.Header.Set("Authorization", "Bearer "+a.Token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if path == "payments/webhook" {
		stamp := time.Now().Unix()
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "%d.", stamp)
		mac.Write(body)
		req.Header.Set("X-Signature", fmt.Sprintf("t=%d,v1=%x", stamp, mac.Sum(nil)))
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &responseError{method, path, resp.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	_, err = io.Copy(io.Discard, resp.Body)
	return err
}

type stats struct {
	sync.Mutex
	ready                                                  map[string]time.Time
	assigned                                               map[string]string
	active                                                 map[string]int
	observed, accepted                                     []int64
	peak, duplicates, overflow, delivered, pings, failures int
}

func (s *stats) fail(err error) {
	s.Lock()
	defer s.Unlock()
	if s.failures < 5 {
		fmt.Fprintln(os.Stderr, err)
	}
	s.failures++
}
func status(ctx context.Context, id string, a actor, to string) error {
	return call(ctx, "orders/"+id+"/status", a, object{"status": to}, "", nil)
}
func (s *stats) create(ctx context.Context, c, shop actor, i int) error {
	var order struct{ ID string }
	if err := call(ctx, "orders", c, object{"restaurant_id": shop.ID, "total": 12500, "delivery_address": point{17.44, 78.45}}, fmt.Sprintf("%s-%d", c.ID, i), &order); err != nil {
		return err
	}
	id := order.ID
	if err := call(ctx, "payments/webhook", actor{}, object{"id": id, "type": "payment.succeeded", "data": object{"order_id": id, "amount": 12500}}, "", nil); err != nil {
		return err
	}
	if err := status(ctx, id, shop, "ACCEPTED"); err != nil {
		return err
	}
	// The first offer can be observed before the READY response arrives.
	s.Lock()
	s.ready[id] = time.Now()
	s.Unlock()
	if err := status(ctx, id, shop, "READY"); err != nil {
		s.Lock()
		delete(s.ready, id)
		s.Unlock()
		return err
	}
	return nil
}
func (s *stats) accept(ctx context.Context, r actor, o offer, seen time.Time) error {
	var result struct {
		ID    string
		Rider string `json:"assigned_rider_id"`
	}
	if err := call(ctx, "riders/"+r.ID+"/offers/"+o.ID+"/accept", r, object{}, "", &result); err != nil {
		return err
	}
	if result.ID != o.Order || result.Rider != r.ID {
		return fmt.Errorf("incorrect assignment")
	}
	s.Lock()
	defer s.Unlock()
	if _, ok := s.assigned[o.Order]; ok {
		s.duplicates++
	}
	s.assigned[o.Order] = r.ID
	s.active[r.ID]++
	if s.active[r.ID] > r.Capacity {
		s.overflow++
	}
	s.peak = max(s.peak, s.active[r.ID])
	if start, ok := s.ready[o.Order]; ok {
		s.observed = append(s.observed, seen.Sub(start).Milliseconds())
		s.accepted = append(s.accepted, time.Since(start).Milliseconds())
	}
	return nil
}

func (s *stats) ride(ctx context.Context, r actor, i int, started *sync.WaitGroup) {
	prefix := "riders/" + r.ID
	ping := func() {
		angle := float64(i) + float64(time.Now().UnixMilli()%600000)*2*math.Pi/600000
		radius := 0.001 + 0.00012*float64(i)
		err := call(ctx, prefix+"/location", r, point{17.42 + radius*math.Cos(angle), 78.45 + radius*math.Sin(angle)}, "", nil)
		if err != nil {
			if ctx.Err() == nil {
				s.fail(err)
			}
			return
		}
		s.Lock()
		s.pings++
		s.Unlock()
	}
	ping()
	started.Done()
	gps := time.NewTicker(5 * time.Second)
	defer gps.Stop()
	// Stagger polling to avoid synchronizing every client.
	time.Sleep(time.Duration(i) * 5 * time.Millisecond)
	poll := time.NewTicker(500 * time.Millisecond)
	defer poll.Stop()
	due := map[string]time.Time{}
	waiting := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-gps.C:
			ping()
		case <-poll.C:
			for id, at := range due {
				if time.Now().Before(at) {
					continue
				}
				if err := status(ctx, id, r, "DELIVERED"); err != nil {
					s.fail(err)
					continue
				}
				delete(due, id)
				s.Lock()
				s.delivered++
				s.active[r.ID]--
				s.Unlock()
			}
			var list struct{ Offers []offer }
			if err := call(ctx, prefix+"/offers", r, nil, "", &list); err != nil {
				if ctx.Err() == nil {
					s.fail(err)
				}
				continue
			}
			seen := time.Now()
			for _, o := range list.Offers {
				if err := s.accept(ctx, r, o, seen); err != nil {
					// A stale offer can be rejected between polling and acceptance.
					var response *responseError
					if !errors.As(err, &response) || response.status != http.StatusConflict {
						s.fail(err)
					}
					continue
				}
				waiting[o.Order] = time.Now().Add(*pickupWait)
			}
			// Accept every available offer before collecting any food. A lone order
			// leaves after a bounded wait even when it has no compatible partner.
			fullBatch := len(waiting) >= min(r.Capacity, 2)
			for orderID, deadline := range waiting {
				if !fullBatch && time.Now().Before(deadline) {
					continue
				}
				if err := status(ctx, orderID, r, "PICKED_UP"); err != nil {
					s.fail(err)
					continue
				}
				delete(waiting, orderID)
				due[orderID] = time.Now().Add(*hold)
			}
		}
	}
}
func latency(v []int64) []int64 {
	if len(v) == 0 {
		return nil
	}
	sort.Slice(v, func(i, j int) bool { return v[i] < v[j] })
	return []int64{v[(len(v)-1)/2], v[(95*len(v)-1)/100], v[len(v)-1]}
}
func main() {
	flag.Parse()
	if secret == "" || *count < 1 || *count > 1000 || *window < 0 || *hold < 0 || *pickupWait < 0 {
		fmt.Fprintln(os.Stderr, "Set WEBHOOK_SECRET, 1–1000 orders and nonnegative durations")
		os.Exit(2)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var group struct{ Riders, Restaurants, Customers []actor }
	if err := call(ctx, "eval/actors", actor{}, object{"riders": 100, "restaurants": 10, "customers": *count, "near": point{17.42, 78.45}, "rider_capacity": 2}, "", &group); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if len(group.Riders) != 100 || len(group.Restaurants) != 10 || len(group.Customers) != *count {
		panic("unexpected actor counts")
	}
	s := stats{ready: map[string]time.Time{}, active: map[string]int{}, assigned: map[string]string{}}
	var started, drivers, orders sync.WaitGroup
	started.Add(100)
	for i, r := range group.Riders {
		drivers.Go(func() { s.ride(ctx, r, i, &started) })
	}
	started.Wait()
	start := time.Now()
	for i, c := range group.Customers {
		time.Sleep(time.Until(start.Add(*window * time.Duration(i) / time.Duration(*count))))
		orders.Go(func() {
			if err := s.create(ctx, c, group.Restaurants[i%10], i); err != nil {
				s.fail(err)
			}
		})
	}
	orders.Wait()
	created := time.Since(start)
	deadline := time.Now().Add(*hold + *pickupWait + 60*time.Second)
	for time.Now().Before(deadline) {
		s.Lock()
		done := s.delivered == *count
		s.Unlock()
		if done {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	drivers.Wait()
	json.NewEncoder(os.Stdout).Encode(object{"ready": len(s.ready), "assigned": len(s.assigned), "delivered": s.delivered, "backlog": *count - s.delivered, "pings": s.pings, "peak_active_per_rider": s.peak, "duplicates": s.duplicates, "over_capacity": s.overflow, "errors": s.failures, "ready_window_ms": created.Milliseconds(), "elapsed_ms": time.Since(start).Milliseconds(), "observed_offer_ms_p50_p95_max": latency(s.observed), "accepted_ms_p50_p95_max": latency(s.accepted)})
	if s.delivered != *count || len(s.assigned) != *count || len(s.observed) != *count || s.failures+s.duplicates+s.overflow != 0 {
		os.Exit(1)
	}
}
