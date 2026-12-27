package tracking

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"
	"tomato-live/internal/observability"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"github.com/redis/go-redis/v9"
	"tomato-live/internal/auth"
)

var active = promauto.NewGauge(prometheus.GaugeOpts{Name: "tomato_tracking_streams", Help: "Active customer SSE connections."})

// Gateway combines authorized routes with Redis presence and update notifications.
type Gateway struct {
	Routes RouteReader
	Cache  *redis.Client
}

func channel(id string) string { return "order:" + id + ":track" }

// Changed publishes an order invalidation after commit. Notifications are invalidations only. A missed notification cannot undo a committed write.
func (g Gateway) Changed(ctx context.Context, id string) {
	ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if err := g.Cache.Publish(ctx, channel(id), "changed").Err(); err != nil {
		observability.Logger(ctx).Warn("tracking.notification_failed", "order_id", id)
	}
}

var current = redis.NewScript(`
if redis.call('EXISTS',KEYS[1]) == 0 then return {} end
return redis.call('HMGET',KEYS[2],'lat','lng')`)

// Snapshot returns fresh rider coordinates and an ETA when available.
func (g Gateway) Snapshot(ctx context.Context, route Route) (Snapshot, error) {
	if route.Terminal() || route.Rider == "" {
		return route.Snapshot(nil), nil
	}
	key := "rider:" + route.Rider
	v, err := current.Run(ctx, g.Cache, []string{key + ":online", key + ":location"}).StringSlice()
	if err != nil || len(v) != 2 {
		return route.Snapshot(nil), err
	}
	lat, err := strconv.ParseFloat(v[0], 64)
	if err != nil {
		return Snapshot{}, err
	}
	lng, err := strconv.ParseFloat(v[1], 64)
	if err != nil {
		return Snapshot{}, err
	}
	return route.Snapshot(&Point{lat, lng}), nil
}

// Register mounts the authenticated server-sent events endpoint.
func (g Gateway) Register(r chi.Router, tokens *auth.Tokens) {
	r.With(tokens.Require).Get("/api/orders/{id}/track", g.stream)
}
func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": http.StatusText(status), "details": struct{}{}}})
}

func (g Gateway) stream(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.FromContext(ctx)
	if p.Role != auth.Customer {
		fail(w, 403, "FORBIDDEN")
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		fail(w, 400, "INVALID_ORDER")
		return
	}
	route, err := g.Routes.Load(ctx, id.String(), p.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		fail(w, 404, "NOT_FOUND")
		return
	}
	if err != nil {
		fail(w, 503, "UNAVAILABLE")
		return
	}
	sub := g.Cache.Subscribe(ctx, channel(id.String()))
	defer sub.Close()
	if _, err = sub.ReceiveTimeout(ctx, 3*time.Second); err != nil {
		fail(w, 503, "UNAVAILABLE")
		return
	}
	// Refresh after subscribing to cover a change between authorization and subscription.
	events := sub.ChannelWithSubscriptions()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	ctrl := http.NewResponseController(w)
	active.Inc()
	defer active.Dec()
	var last, watching string
	refresh := true
	for {
		if refresh {
			route, err = g.Routes.Load(ctx, id.String(), p.ID)
			if err != nil {
				if last == "" {
					fail(w, 503, "UNAVAILABLE")
				}
				return
			}
		}
		if !route.Terminal() && route.Rider != "" && route.Rider != watching {
			watching = route.Rider
			if err = sub.Subscribe(ctx, "rider:"+watching+":track"); err != nil {
				if last == "" {
					fail(w, 503, "UNAVAILABLE")
				}
				return
			}
		}
		snap, err := g.Snapshot(ctx, route)
		if err != nil {
			if last == "" {
				fail(w, 503, "UNAVAILABLE")
			}
			return
		}
		data, err := json.Marshal(snap)
		if err != nil {
			return
		}
		if last == "" {
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache, no-store, no-transform")
			w.Header().Set("X-Accel-Buffering", "no")
		}
		if string(data) != last || refresh {
			_ = ctrl.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if string(data) != last {
				_, err = fmt.Fprintf(w, "data: %s\n\n", data)
				last = string(data)
			} else {
				_, err = fmt.Fprint(w, ": heartbeat\n\n")
			}
			if err != nil || ctrl.Flush() != nil {
				return
			}
			_ = ctrl.SetWriteDeadline(time.Time{})
		}
		if route.Terminal() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			refresh = true
		case event, ok := <-events:
			if !ok {
				return
			}
			msg, isMessage := event.(*redis.Message)
			refresh = !isMessage || msg.Channel == channel(id.String())
		}
	}
}
