package dispatch

import (
	"context"
	"errors"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"math"
	"sort"
	"time"
	"tomato-live/internal/observability"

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

// Store serializes offer reservations and assignments in PostgreSQL.
type Store struct {
	pool   *pgxpool.Pool
	match  MatchingStrategy
	radius float64
}

// New combines the database with a proximity strategy and a search radius in kilometres.
func New(pool *pgxpool.Pool, m MatchingStrategy, radius float64) *Store {
	return &Store{pool, m, radius}
}

// Both attempt and expiry jobs reconcile current state. Replayed jobs never
// expire a newer offer before its own database deadline.
func (s *Store) reconcile(ctx context.Context, orderID string) error {
	carrier := observability.Capture(ctx)
	var lat, lng float64
	var hasPending bool
	// Read pickup coordinates without locking the order so Redis geo search runs outside DB row locks.
	err := s.pool.QueryRow(ctx, `SELECT r.lat,r.lng,EXISTS(SELECT 1 FROM dispatch_offers f WHERE f.order_id=o.id AND f.status='PENDING')
 FROM orders o JOIN restaurants r ON r.id=o.restaurant_id
 WHERE o.id=$1 AND o.status='READY' AND o.assigned_rider_id IS NULL`, orderID).Scan(&lat, &lng, &hasPending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var candidates []riders.Candidate
	var candidatesErr error
	var nearbyLoaded bool
	if !hasPending {
		geoCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		candidates, candidatesErr = s.match.Nearby(geoCtx, lat, lng, s.radius)
		cancel()
		if candidatesErr != nil {
			return candidatesErr
		}
		nearbyLoaded = true
	}
	var action, riderID string
	var readyAt time.Time
	var firstOffer bool
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `SELECT r.lat,r.lng,o.status_changed_at FROM orders o JOIN restaurants r ON r.id=o.restaurant_id
 WHERE o.id=$1 AND o.status='READY' AND o.assigned_rider_id IS NULL FOR UPDATE OF o`, orderID).Scan(&lat, &lng, &readyAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var previousRiderID string
		var expired bool
		err = tx.QueryRow(ctx, `SELECT rider_id,expires_at<=clock_timestamp() FROM dispatch_offers
 WHERE order_id=$1 AND status='PENDING' FOR UPDATE`, orderID).Scan(&previousRiderID, &expired)
		if err == nil {
			if !expired {
				return nil
			}
			action, riderID = "dispatch.offer_expired", previousRiderID
			if _, err = tx.Exec(ctx, "UPDATE dispatch_offers SET status='EXPIRED' WHERE order_id=$1 AND status='PENDING'", orderID); err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count-1 WHERE id=$1", previousRiderID); err != nil {
				return err
			}
			// Release the old rider before taking another rider lock.
			_, err = tx.Exec(ctx, `INSERT INTO outbox(topic,payload) VALUES('dispatch:attempt',jsonb_build_object('order_id',$1::text,'traceparent',$2::text,'request_id',$3::text))`, orderID, carrier.Parent, carrier.Request)
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !nearbyLoaded {
			geoCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			candidates, candidatesErr = s.match.Nearby(geoCtx, lat, lng, s.radius)
			cancel()
		}
		if candidatesErr != nil {
			return candidatesErr
		}
		selectionStart := time.Now()
		rider, err := s.selectRider(ctx, tx, orderID, candidates)
		selectionDuration.Observe(time.Since(selectionStart).Seconds())
		if err != nil || rider == "" {
			return err // Recovery retries when no eligible rider is available.
		}
		if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count+1 WHERE id=$1", rider); err != nil {
			return err
		}
		if err = tx.QueryRow(ctx, "SELECT NOT EXISTS(SELECT FROM dispatch_offers WHERE order_id=$1)", orderID).Scan(&firstOffer); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `WITH offer AS (
 INSERT INTO dispatch_offers(order_id,rider_id) VALUES($1,$2) RETURNING order_id,expires_at)
 INSERT INTO outbox(topic,payload,available_at)
 SELECT 'offer:expire',jsonb_build_object('order_id',order_id,'traceparent',$3::text,'request_id',$4::text),expires_at FROM offer`, orderID, rider, carrier.Parent, carrier.Request)
		action, riderID = "dispatch.offer_created", rider
		return err
	})
	// Only report committed outcomes, never a rolled-back reservation.
	if err == nil && action != "" {
		if action == "dispatch.offer_expired" {
			expiredOffers.Inc()
		}
		if action == "dispatch.offer_created" && firstOffer {
			readyToFirstOffer.Observe(max(0, time.Since(readyAt).Seconds()))
		}
		observability.Logger(ctx).Info(action, "order_id", orderID, "rider_id", riderID)
	}
	return err
}

// selectRider locks each candidate before checking capacity and route compatibility.
// A surge is at least one unassigned ready order per nearby rider.
func (s *Store) selectRider(ctx context.Context, tx pgx.Tx, orderID string, candidates []riders.Candidate) (string, error) {
	if len(candidates) == 0 {
		return "", nil
	}
	var demand int
	var restaurant string
	var lat, lng float64
	if err := tx.QueryRow(ctx, `SELECT restaurant_id::text,delivery_lat,delivery_lng FROM orders WHERE id=$1`, orderID).Scan(&restaurant, &lat, &lng); err != nil {
		return "", err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM orders WHERE restaurant_id=$1 AND status='READY' AND assigned_rider_id IS NULL`, restaurant).Scan(&demand); err != nil {
		return "", err
	}
	surge := demand >= 2 && demand >= len(candidates)
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.RiderID
	}
	// Keep untried riders first. During a surge, prefer batching only at equal distance.
	rows, err := tx.Query(ctx, `SELECT r.id::text, r.active_order_count, r.reserved_count, r.capacity,
        (SELECT max(created_at) FROM dispatch_offers WHERE order_id=$2 AND rider_id=r.id),
        COALESCE(b.restaurant_id::text,''),COALESCE(b.status,''),
        COALESCE(b.delivery_lat,0),COALESCE(b.delivery_lng,0)
        FROM riders r LEFT JOIN LATERAL (
          SELECT restaurant_id,status,delivery_lat,delivery_lng FROM orders
          WHERE assigned_rider_id=r.id AND status IN ('READY','PICKED_UP')
          UNION ALL
          SELECT o.restaurant_id,o.status,o.delivery_lat,o.delivery_lng
          FROM dispatch_offers f JOIN orders o ON o.id=f.order_id
          WHERE f.rider_id=r.id AND f.status='PENDING' AND f.expires_at>clock_timestamp()
          LIMIT 1
        ) b ON r.active_order_count+r.reserved_count=1
        WHERE r.id=ANY($1::uuid[])
          AND r.active_order_count+r.reserved_count<LEAST(r.capacity,2)`, ids, orderID)
	if err != nil {
		return "", err
	}
	type candidate struct {
		id                         string
		active, reserved, capacity int
		last                       *time.Time
		distance                   float64
	}
	distances := make(map[string]float64, len(candidates))
	ranks := make(map[string]int, len(candidates))
	for i, c := range candidates {
		ranks[c.RiderID] = i
		distances[c.RiderID] = c.DistanceKM
	}
	ranked := make([]candidate, 0, len(candidates))
	for rows.Next() {
		var c candidate
		var otherRestaurant, status string
		var otherLat, otherLng float64
		if err := rows.Scan(&c.id, &c.active, &c.reserved, &c.capacity, &c.last, &otherRestaurant, &status, &otherLat, &otherLng); err != nil {
			rows.Close()
			return "", err
		}
		// Reject incompatible candidates before locking any rider rows.
		if c.active+c.reserved == 1 && (status != "READY" || otherRestaurant != restaurant || distanceKM(lat, lng, otherLat, otherLng) > 1) {
			continue
		}
		c.distance = distances[c.id]
		ranked = append(ranked, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", err
	}
	sort.SliceStable(ranked, func(i, j int) bool {
		a, b := ranked[i], ranked[j]
		if (a.last == nil) != (b.last == nil) {
			return a.last == nil
		}
		if a.last != nil && !a.last.Equal(*b.last) {
			return a.last.Before(*b.last)
		}
		if a.distance != b.distance {
			return a.distance < b.distance
		}
		if surge && (a.active+a.reserved == 1) != (b.active+b.reserved == 1) {
			return a.active+a.reserved == 1
		}
		return ranks[a.id] < ranks[b.id]
	})
	for _, c := range ranked {
		// Re-read counters under the rider lock. Other dispatchers may have changed them.
		var active, reserved, capacity int
		err := tx.QueryRow(ctx, `SELECT active_order_count,reserved_count,capacity FROM riders WHERE id=$1 FOR UPDATE SKIP LOCKED`, c.id).Scan(&active, &reserved, &capacity)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		if active+reserved >= min(capacity, 2) {
			continue
		}
		if active+reserved == 1 {
			compatible, err := compatibleBatch(ctx, tx, orderID, c.id, false)
			if err != nil {
				return "", err
			}
			if !compatible {
				continue
			}
		}
		return c.id, nil
	}
	return "", nil
}

// compatibleBatch checks the other assigned or reserved order while the caller holds the rider lock.
func compatibleBatch(ctx context.Context, tx pgx.Tx, orderID, riderID string, allowSolo bool) (bool, error) {
	var sameRestaurant bool
	var status string
	var lat, lng, otherLat, otherLng float64
	err := tx.QueryRow(ctx, `SELECT a.restaurant_id=b.restaurant_id,b.status,
        a.delivery_lat,a.delivery_lng,b.delivery_lat,b.delivery_lng
        FROM orders a CROSS JOIN LATERAL (
          SELECT restaurant_id,status,delivery_lat,delivery_lng FROM orders
          WHERE id<>$1 AND assigned_rider_id=$2 AND status IN ('READY','PICKED_UP')
          UNION ALL
          SELECT o.restaurant_id,o.status,o.delivery_lat,o.delivery_lng
          FROM dispatch_offers f JOIN orders o ON o.id=f.order_id
          WHERE f.order_id<>$1 AND f.rider_id=$2 AND f.status='PENDING' AND f.expires_at>clock_timestamp()
          LIMIT 1
        ) b WHERE a.id=$1`, orderID, riderID).Scan(&sameRestaurant, &status, &lat, &lng, &otherLat, &otherLng)
	if errors.Is(err, pgx.ErrNoRows) {
		// A live offer can be accepted alone while expiry cleanup still owns the other slot.
		return allowSolo, nil
	}
	if err != nil {
		return false, err
	}
	return sameRestaurant && status == "READY" && distanceKM(lat, lng, otherLat, otherLng) <= 1, nil
}

// distanceKM measures great-circle distance for the conservative batch eligibility check.
func distanceKM(lat1, lng1, lat2, lng2 float64) float64 {
	const rad = math.Pi / 180
	a := math.Pow(math.Sin((lat2-lat1)*rad/2), 2) + math.Cos(lat1*rad)*math.Cos(lat2*rad)*math.Pow(math.Sin((lng2-lng1)*rad/2), 2)
	return 12742 * math.Asin(math.Sqrt(math.Min(1, a)))
}

var conflict = errors.New("offer unavailable")

// Offer identifies a pending reservation and the order it covers.
type Offer struct {
	ID      string `json:"offer_id"`
	OrderID string `json:"order_id"`
}

// Offers returns unexpired reservations for a rider in deadline order.
func (s *Store) Offers(ctx context.Context, riderID string) ([]Offer, error) {
	rows, err := s.pool.Query(ctx, `SELECT id,order_id FROM dispatch_offers WHERE rider_id=$1
 AND status='PENDING' AND expires_at>clock_timestamp() ORDER BY expires_at`, riderID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Offer])
}

// Accept converts one live reservation to an assignment after locking the order, offer and rider.
func (s *Store) Accept(ctx context.Context, riderID, offerID string) (orders.Order, error) {
	// Check rider presence outside the DB transaction so Redis latency never stalls row locks.
	onlineCtx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	online, err := s.match.Online(onlineCtx, riderID)
	cancel()
	if err != nil {
		return orders.Order{}, err
	}
	if !online {
		acceptConflicts.Inc()
		return orders.Order{}, conflict
	}
	var o orders.Order
	var invalidated bool
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		// Acquire locks in the same order as cancellation: order, offer, rider.
		err := tx.QueryRow(ctx, `SELECT id,total,status,customer_id,restaurant_id,payment_status,created_at,status_changed_at FROM orders
 WHERE id=(SELECT order_id FROM dispatch_offers WHERE id=$1 AND rider_id=$2)
 AND status='READY' AND assigned_rider_id IS NULL FOR UPDATE`, offerID, riderID).Scan(&o.ID, &o.Total, &o.Status, &o.CustomerID, &o.RestaurantID, &o.PaymentStatus, &o.CreatedAt, &o.StatusChangedAt)
		if err != nil {
			return err
		}
		var lockedID string
		if err = tx.QueryRow(ctx, "SELECT id FROM dispatch_offers WHERE id=$1 AND status='PENDING' FOR UPDATE", offerID).Scan(&lockedID); err != nil {
			return err
		}
		var active, reserved, capacity int
		if err = tx.QueryRow(ctx, "SELECT active_order_count,reserved_count,capacity FROM riders WHERE id=$1 FOR UPDATE", riderID).Scan(&active, &reserved, &capacity); err != nil {
			return err
		}
		if reserved < 1 || active+reserved > min(capacity, 2) {
			return conflict
		}
		if active+reserved == 2 {
			compatible, err := compatibleBatch(ctx, tx, o.ID, riderID, reserved == 2)
			if err != nil {
				return err
			}
			if !compatible {
				// Release an obsolete batch reservation immediately and retry dispatch.
				if _, err = tx.Exec(ctx, "UPDATE dispatch_offers SET status='CANCELLED' WHERE id=$1", offerID); err != nil {
					return err
				}
				if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count-1 WHERE id=$1", riderID); err != nil {
					return err
				}
				carrier := observability.Capture(ctx)
				_, err = tx.Exec(ctx, `INSERT INTO outbox(topic,payload) VALUES('dispatch:attempt',jsonb_build_object('order_id',$1::text,'traceparent',$2::text,'request_id',$3::text))`, o.ID, carrier.Parent, carrier.Request)
				invalidated = err == nil
				return err
			}
		}
		tag, err := tx.Exec(ctx, "UPDATE dispatch_offers SET status='ACCEPTED' WHERE id=$1 AND expires_at>clock_timestamp()", offerID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return conflict
		}
		if _, err = tx.Exec(ctx, "UPDATE riders SET reserved_count=reserved_count-1,active_order_count=active_order_count+1 WHERE id=$1", riderID); err != nil {
			return err
		}
		o.RiderID = riderID
		var assignedAt time.Time
		if err = tx.QueryRow(ctx, "UPDATE orders SET assigned_rider_id=$2,assigned_at=clock_timestamp() WHERE id=$1 RETURNING assigned_at", o.ID, riderID).Scan(&assignedAt); err != nil {
			return err
		}
		o.AssignedAt = &assignedAt
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && invalidated) {
		err = conflict
	}
	if err == nil {
		observability.Logger(ctx).Info("dispatch.accepted", "order_id", o.ID, "rider_id", riderID, "offer_id", offerID)
	}
	if errors.Is(err, conflict) {
		acceptConflicts.Inc()
	}
	return o, err
}

var expiredOffers = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_dispatch_offers_expired_total", Help: "Committed offer expirations."})

var acceptConflicts = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_dispatch_conflicts_total", Help: "Rejected offer acceptance conflicts."})
