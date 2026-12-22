package dispatch

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/hibiken/asynq"
	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"
)

const queue = "tomato-dispatch"

func (s *Store) Start(ctx context.Context, cache redis.UniversalClient) (func(), error) {
	server := asynq.NewServerFromRedisClient(cache, asynq.Config{
		Concurrency: 12, Queues: map[string]int{queue: 1},
		TaskCheckInterval: 150 * time.Millisecond, DelayedTaskCheckInterval: 500 * time.Millisecond,
		ShutdownTimeout: 10 * time.Second,
	})
	handler := asynq.HandlerFunc(func(ctx context.Context, t *asynq.Task) error {
		var payload struct {
			OrderID string `json:"order_id"`
		}
		if json.Unmarshal(t.Payload(), &payload) != nil || payload.OrderID == "" {
			return asynq.SkipRetry
		}
		return s.reconcile(ctx, payload.OrderID)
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
				slog.Error("dispatch relay", "error", err)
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
 AND f.status='PENDING' AND f.expires_at>now())
 AND NOT EXISTS (SELECT FROM outbox b WHERE b.topic='dispatch:attempt'
 AND b.payload->>'order_id'=o.id::text AND (b.published_at IS NULL OR b.published_at>now()-interval '1 second'))
 FOR UPDATE OF o SKIP LOCKED`)
	return err
}
