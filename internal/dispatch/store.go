package dispatch

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/internal/orders"
	"tomato-live/internal/riders"
)

// MatchingStrategy returns eligible candidates in preference order.
type MatchingStrategy interface {
	Nearby(context.Context, float64, float64, float64) ([]riders.Candidate, error)
	Online(context.Context, string) (bool, error)
}
type Store struct {
	pool   *pgxpool.Pool
	match  MatchingStrategy
	radius float64
}

func New(pool *pgxpool.Pool, m MatchingStrategy, radius float64) *Store {
	return &Store{pool, m, radius}
}

// Both attempt and expiry jobs reconcile current state. Replayed jobs never
// expire a newer offer before its own database deadline.
func (s *Store) reconcile(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var lat, lng float64
		err := tx.QueryRow(ctx, `SELECT r.lat,r.lng FROM orders o JOIN restaurants r ON r.id=o.restaurant_id
 WHERE o.id=$1 AND o.status='READY' AND o.assigned_rider_id IS NULL FOR UPDATE OF o`, id).Scan(&lat, &lng)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var previous string
		var due bool
		err = tx.QueryRow(ctx, `SELECT rider_id,expires_at<=clock_timestamp() FROM dispatch_offers
 WHERE order_id=$1 AND status='PENDING' FOR UPDATE`, id).Scan(&previous, &due)
		if err == nil {
			if !due {
				return nil
			}
			if _, err = tx.Exec(ctx, "UPDATE dispatch_offers SET status='EXPIRED' WHERE order_id=$1 AND status='PENDING'", id); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count-1 WHERE id=$1", previous); err != nil {
				return err
			}
			// Release the old rider before taking another rider lock.
			_, err = tx.Exec(ctx, `INSERT INTO outbox(topic,payload) VALUES('dispatch:attempt',jsonb_build_object('order_id',$1::text))`, id)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		candidates, err := s.match.Nearby(ctx, lat, lng, s.radius)
		if err != nil {
			return err
		}
		ids := make([]string, len(candidates))
		for i, c := range candidates {
			ids[i] = c.RiderID
		}
		var rider string
		// Prefer untried riders. Once exhausted, cycle least recently offered first.
		err = tx.QueryRow(ctx, `SELECT r.id FROM unnest($1::text[]) WITH ORDINALITY AS c(id,rank)
 JOIN riders r ON r.id=c.id::uuid
 LEFT JOIN LATERAL (SELECT max(created_at) AS last_offer FROM dispatch_offers
 WHERE order_id=$2 AND rider_id=r.id) history ON true
 WHERE r.active_order_count+r.reserved_count<r.capacity
 ORDER BY history.last_offer ASC NULLS FIRST,c.rank LIMIT 1 FOR UPDATE OF r SKIP LOCKED`, ids, id).Scan(&rider)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		} // recovery sweep retries unassigned orders
		if err != nil {
			return err
		}
		if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count+1 WHERE id=$1", rider); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `WITH offer AS (
 INSERT INTO dispatch_offers(order_id,rider_id) VALUES($1,$2) RETURNING order_id,expires_at)
 INSERT INTO outbox(topic,payload,available_at)
 SELECT 'offer:expire',jsonb_build_object('order_id',order_id),expires_at FROM offer`, id, rider)
		return err
	})
}

var conflict = errors.New("offer unavailable")

type Offer struct {
	ID      string `json:"offer_id"`
	OrderID string `json:"order_id"`
}

func (s *Store) Offers(ctx context.Context, rider string) ([]Offer, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,order_id FROM dispatch_offers WHERE rider_id=$1
 AND status='PENDING' AND expires_at>clock_timestamp() ORDER BY expires_at`, rider)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Offer])
}

func (s *Store) Accept(ctx context.Context, rider, offer string) (orders.Order, error) {
	var o orders.Order
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Acquire locks in the same order as cancellation: order, offer, rider.
		err := tx.QueryRow(ctx, `SELECT id,total,status,customer_id,restaurant_id,payment_status FROM orders
 WHERE id=(SELECT order_id FROM dispatch_offers WHERE id=$1 AND rider_id=$2)
 AND status='READY' AND assigned_rider_id IS NULL FOR UPDATE`, offer, rider).Scan(&o.ID, &o.Total, &o.Status, &o.CustomerID, &o.RestaurantID, &o.PaymentStatus)
		if err != nil {
			return err
		}
		var locked string
		if err = tx.QueryRow(ctx, "SELECT id FROM dispatch_offers WHERE id=$1 AND status='PENDING' FOR UPDATE", offer).Scan(&locked); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "SELECT id FROM riders WHERE id=$1 AND reserved_count>0 AND active_order_count<capacity FOR UPDATE", rider).Scan(&locked); err != nil {
			return err
		}
		online, err := s.match.Online(ctx, rider)
		if err != nil {
			return err
		}
		if !online {
			return conflict
		}
		tag, err := tx.Exec(ctx, "UPDATE dispatch_offers SET status='ACCEPTED' WHERE id=$1 AND expires_at>clock_timestamp()", offer)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return conflict
		}
		if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count-1,active_order_count=active_order_count+1 WHERE id=$1", rider); err != nil {
			return err
		}
		o.RiderID = rider
		_, err = tx.Exec(ctx, "UPDATE orders SET assigned_rider_id=$2,assigned_at=clock_timestamp() WHERE id=$1", o.ID, rider)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = conflict
	}
	return o, err
}
