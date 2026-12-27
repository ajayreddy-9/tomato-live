package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel/codes"
	"log/slog"
	"time"
	"tomato-live/internal/observability"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

const queue = "tomato-dispatch"

// Start launches queue consumers, the outbox relay and recovery sweep and returns a shutdown function.
func (s *Store) Start(ctx context.Context, cache redis.UniversalClient) (func(), error) {
	server := asynq.NewServerFromRedisClient(cache, asynq.Config{
		Concurrency: 12, Queues: map[string]int{queue: 1},
		TaskCheckInterval: 150 * time.Millisecond, DelayedTaskCheckInterval: 500 * time.Millisecond,
		ShutdownTimeout: 10 * time.Second,
	})
	handler := asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
		var payload struct {
			observability.Carrier
			OrderID  string    `json:"order_id"`
			QueuedAt time.Time `json:"queued_at"`
		}
		if json.Unmarshal(t.Payload(), &payload) != nil || payload.OrderID == "" {
			return asynq.SkipRetry
		}
		ctx, span := payload.Consume(ctx, t.Type())
		defer span.End()
		start := time.Now()
		if t.Type() == "dispatch:attempt" && !payload.QueuedAt.IsZero() {
			if wait := start.Sub(payload.QueuedAt); wait >= 0 {
				queueWait.Observe(wait.Seconds())
			}
		}
		err := s.reconcile(ctx, payload.OrderID)
		taskDuration.Observe(time.Since(start).Seconds())
		log := observability.Logger(ctx).With("task", t.Type(), "order_id", payload.OrderID, "duration_ms", time.Since(start).Milliseconds())
		if err != nil {
			span.SetStatus(codes.Error, "dispatch failed")
			log.Error("dispatch.task_failed")
		} else {
			log.Debug("dispatch.task_completed")
		}
		return err
	})
	if err := server.Start(handler); err != nil {
		return nil, err
	}
	client := asynq.NewClientFromRedisClient(cache)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		publish := time.NewTicker(150 * time.Millisecond)
		defer publish.Stop()
		sweep := time.NewTicker(2 * time.Second)
		defer sweep.Stop()
		for {
			var err error
			select {
			case <-ctx.Done():
				return
			case <-publish.C:
				err = s.publish(ctx, client)
			case <-sweep.C:
				err = s.recoverOrders(ctx)
			}
			if err != nil && ctx.Err() == nil {
				slog.Error("dispatch.relay_failed", "error_type", fmt.Sprintf("%T", err))
			}
		}
	}()
	return func() { cancel(); <-done; server.Shutdown() }, nil
}

type event struct {
	ID, Topic string
	Payload   []byte
	At        time.Time
}

// A crash between enqueue and commit may redeliver the batch. Each task
// rechecks the locked order, so repeated delivery is safe.
func (s *Store) publish(ctx context.Context, client *asynq.Client) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id,topic,payload,available_at FROM outbox
 WHERE published_at IS NULL AND topic IN ('dispatch:attempt','offer:expire')
 ORDER BY available_at,id LIMIT 64 FOR UPDATE SKIP LOCKED`)
		if err != nil {
			return err
		}
		events, err := pgx.CollectRows(rows, pgx.RowToStructByPos[event])
		if err != nil {
			return err
		}
		for _, e := range events {
			if e.Topic == "offer:expire" {
				e.At = e.At.Add(time.Second - time.Nanosecond).Truncate(time.Second)
			}
			if e.Topic == "dispatch:attempt" {
				// Queue timing is transport metadata. Preserve the trace carrier.
				var payload map[string]any
				if err = json.Unmarshal(e.Payload, &payload); err != nil {
					return err
				}
				now := time.Now().UTC()
				payload["queued_at"] = now
				e.Payload, err = json.Marshal(payload)
				if err != nil {
					return err
				}
				if !now.Before(e.At) {
					outboxWait.Observe(now.Sub(e.At).Seconds())
				}
			}
			_, err = client.EnqueueContext(ctx, asynq.NewTask(e.Topic, e.Payload), asynq.Queue(queue), asynq.ProcessAt(e.At), asynq.Timeout(10*time.Second))
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE outbox SET published_at=clock_timestamp() WHERE id=$1", e.ID); err != nil {
				return err
			}
		}
		return nil
	})
}

// Restore lost queue work and retry when no rider was available.
// An offline queue leaves one unpublished attempt instead of unbounded retries.
func (s *Store) recoverOrders(ctx context.Context) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO outbox(topic,payload)
 SELECT 'dispatch:attempt',jsonb_build_object('order_id',o.id)
 FROM orders o WHERE status='READY' AND assigned_rider_id IS NULL
 AND NOT EXISTS (SELECT FROM dispatch_offers f WHERE f.order_id=o.id
 AND f.status='PENDING' AND f.expires_at>clock_timestamp())
 AND NOT EXISTS (SELECT FROM outbox b WHERE b.topic='dispatch:attempt'
 AND b.payload->>'order_id'=o.id::text AND (b.published_at IS NULL OR b.published_at>clock_timestamp()-interval '1 second'))
 FOR UPDATE OF o SKIP LOCKED`)
	return err
}

var taskDuration = promauto.NewHistogram(prometheus.HistogramOpts{Name: "tomato_dispatch_task_duration_seconds", Help: "Worker processing time excluding queue delay."})

var selectionDuration = promauto.NewHistogram(prometheus.HistogramOpts{Name: "tomato_dispatch_selection_seconds", Help: "Rider selection time.", Buckets: append(append([]float64{}, prometheus.DefBuckets...), 20, 30, 60)})
var outboxWait = promauto.NewHistogram(prometheus.HistogramOpts{Name: "tomato_dispatch_outbox_wait_seconds", Help: "Time from outbox availability to enqueue attempt.", Buckets: append(append([]float64{}, prometheus.DefBuckets...), 20, 30, 60)})
var queueWait = promauto.NewHistogram(prometheus.HistogramOpts{Name: "tomato_dispatch_queue_wait_seconds", Help: "Time from enqueue attempt to worker start.", Buckets: append(append([]float64{}, prometheus.DefBuckets...), 20, 30, 60)})
var readyToFirstOffer = promauto.NewHistogram(prometheus.HistogramOpts{Name: "tomato_dispatch_ready_to_first_offer_seconds", Help: "Time from READY to first committed offer.", Buckets: append(append([]float64{}, prometheus.DefBuckets...), 20, 30, 60)})
