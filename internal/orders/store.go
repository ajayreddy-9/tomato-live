package orders

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/internal/auth"
)

type store struct {
	pool      *pgxpool.Pool
	listeners []Listener
}

func (s store) insert(ctx context.Context, customer, key string, c checkout, hash []byte) (json.RawMessage, error) {
	var body json.RawMessage
	err := s.pool.QueryRow(ctx, `WITH candidate AS (SELECT gen_random_uuid() AS id)
 INSERT INTO orders(id,customer_id,restaurant_id,total,delivery_lat,delivery_lng,idempotency_key,request_hash,creation_response)
 SELECT id,$1,$2,$3,$4,$5,$6,$7,jsonb_build_object('id',id,'status','PLACED','total',$3::bigint) FROM candidate
 ON CONFLICT(customer_id,idempotency_key) DO NOTHING RETURNING creation_response`,
		customer, c.Restaurant, c.Total, *c.Address.Lat, *c.Address.Lng, key, hash).Scan(&body)
	if errors.Is(err, pgx.ErrNoRows) {
		// A separate statement sees the winning insert even if it committed while we waited.
		var saved []byte
		err = s.pool.QueryRow(ctx, `SELECT request_hash,creation_response FROM orders WHERE customer_id=$1 AND idempotency_key=$2`, customer, key).Scan(&saved, &body)
		if err == nil && !bytes.Equal(saved, hash) {
			err = ErrConflict
		}
	}
	return body, err
}

const lookup = `SELECT id,status,total,customer_id,restaurant_id,coalesce(assigned_rider_id::text,''),payment_status FROM orders WHERE id=$1`

func scan(row pgx.Row) (Order, error) {
	var o Order
	err := row.Scan(&o.ID, &o.Status, &o.Total, &o.CustomerID, &o.RestaurantID, &o.RiderID, &o.PaymentStatus)
	return o, err
}

func (s store) Apply(ctx context.Context, id string, p auth.Principal, to Status) (Order, error) {
	var o Order
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		o, err = scan(tx.QueryRow(ctx, lookup+" FOR UPDATE", id))
		if err != nil {
			return err
		}
		if !o.CanRead(p) {
			return pgx.ErrNoRows
		}
		if err = o.CheckTransition(p, to); err != nil {
			return err
		}
		if to == Cancelled || to == Delivered {
			if err = release(ctx, tx, o, to); err != nil {
				return err
			}
		}
		if _, err = tx.Exec(ctx, `UPDATE orders SET status=$2,status_changed_at=clock_timestamp() WHERE id=$1`, id, to); err != nil {
			return err
		}
		o.Status = to
		if to == Ready {
			_, err = tx.Exec(ctx, `INSERT INTO outbox(topic,payload) VALUES ('dispatch:attempt',jsonb_build_object('order_id',$1::text))`, o.ID)
		}
		return err
	})
	return o, err
}

// The order lock serializes terminal transitions. Lock the live offer before touching its rider.
func release(ctx context.Context, tx pgx.Tx, o Order, to Status) error {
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
