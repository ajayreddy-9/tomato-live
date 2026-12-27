package orders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"tomato-live/internal/observability"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/internal/auth"
)

type store struct {
	pool      *pgxpool.Pool
	listeners []Listener
}

func (s store) insert(ctx context.Context, customerID, idempotencyKey string, input checkout, requestHash []byte) (json.RawMessage, error) {
	var body json.RawMessage
	err := s.pool.QueryRow(ctx, `WITH candidate AS (SELECT gen_random_uuid() AS id)
 INSERT INTO orders(id,customer_id,restaurant_id,total,delivery_lat,delivery_lng,idempotency_key,request_hash,creation_response)
 SELECT id,$1,$2,$3,$4,$5,$6,$7,jsonb_build_object('id',id,'status','PLACED','total',$3::bigint) FROM candidate
 ON CONFLICT(customer_id,idempotency_key) DO NOTHING RETURNING creation_response`,
		customerID, input.Restaurant, input.Total, *input.Address.Lat, *input.Address.Lng, idempotencyKey, requestHash).Scan(&body)
	if err == nil {
		createdOrders.Inc()
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// A separate statement sees the winning insert even if it committed while we waited.
		var saved []byte
		err = s.pool.QueryRow(ctx, `SELECT request_hash,creation_response FROM orders WHERE customer_id=$1 AND idempotency_key=$2`, customerID, idempotencyKey).Scan(&saved, &body)
		if err == nil && !bytes.Equal(saved, requestHash) {
			err = ErrConflict
		}
	}
	return body, err
}

const lookup = `SELECT id,status,total,customer_id,restaurant_id,coalesce(assigned_rider_id::text,''),payment_status,created_at,status_changed_at,assigned_at FROM orders WHERE id=$1`

func scan(row pgx.Row) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.Status, &o.Total, &o.CustomerID, &o.RestaurantID, &o.RiderID, &o.PaymentStatus, &o.CreatedAt, &o.StatusChangedAt, &o.AssignedAt)
	return o, err
}

// Apply validates a locked transition and atomically records dispatch or releases capacity.
func (s store) Apply(ctx context.Context, orderID string, principal auth.Principal, to Status) (Order, error) {
	var order Order
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		order, err = scan(tx.QueryRow(ctx, lookup+" FOR UPDATE", orderID))
		if err != nil {
			return err
		}
		if !order.CanRead(principal) {
			return pgx.ErrNoRows
		}
		if err = order.CheckTransition(principal, to); err != nil {
			return err
		}
		if to == PickedUp {
			// Serialize pickup with batch acceptance. Both lock their order before the rider.
			var riderID string
			if err = tx.QueryRow(ctx, "SELECT id FROM riders WHERE id=$1 FOR UPDATE", order.RiderID).Scan(&riderID); err != nil {
				return err
			}
		}
		if to == Cancelled || to == Delivered {
			if err = releaseCapacity(ctx, tx, order, to); err != nil {
				return err
			}
		}
		if err = tx.QueryRow(ctx, `UPDATE orders SET status=$2,status_changed_at=clock_timestamp() WHERE id=$1 RETURNING status_changed_at`, orderID, to).Scan(&order.StatusChangedAt); err != nil {
			return err
		}
		order.Status = to
		if to == Ready {
			// Persist the trace with READY before commit so a relay restart cannot lose correlation.
			carrier := observability.Capture(ctx)
			_, err = tx.Exec(ctx, `INSERT INTO outbox(topic,payload) VALUES ('dispatch:attempt',jsonb_build_object('order_id',$1::text,'traceparent',$2::text,'request_id',$3::text))`, order.ID, carrier.Parent, carrier.Request)
		}
		return err
	})
	return order, err
}

// The order lock serializes terminal transitions. Lock the live offer before touching its rider.
func releaseCapacity(ctx context.Context, tx pgx.Tx, o Order, to Status) error {
	var rider, status string
	err := tx.QueryRow(ctx, `SELECT rider_id,status FROM dispatch_offers WHERE order_id=$1 AND status IN ('PENDING','ACCEPTED') FOR UPDATE`, o.ID).Scan(&rider, &status)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if to == Cancelled && status != "" {
		if _, err = tx.Exec(ctx, `UPDATE dispatch_offers SET status='CANCELLED' WHERE order_id=$1 AND status=$2`, o.ID, status); err != nil {
			return err
		}
	}
	if status == "PENDING" {
		_, err = tx.Exec(ctx, `UPDATE riders SET reserved_count=reserved_count-1 WHERE id=$1`, rider)
		return err
	}
	if o.RiderID != "" {
		_, err = tx.Exec(ctx, `UPDATE riders SET active_order_count=active_order_count-1 WHERE id=$1`, o.RiderID)
		return err
	}
	return nil
}

var createdOrders = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_orders_created_total", Help: "Newly committed checkouts excluding replays."})
