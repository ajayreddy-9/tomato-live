package support

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Postgres loads support evidence from the order and its offer history.
type Postgres struct{ Pool *pgxpool.Pool }

// Load restricts the query to the customer and computes elapsed times using the database clock.
func (p Postgres) Load(ctx context.Context, id, customer string) (Evidence, error) {
	var e Evidence
	r := &e.Route
	err := p.Pool.QueryRow(ctx, `SELECT o.status,coalesce(o.assigned_rider_id::text,''),s.lat,s.lng,o.delivery_lat,o.delivery_lng,
 o.payment_status='SUCCEEDED',greatest(0,floor(extract(epoch FROM now()-o.status_changed_at)))::int,
 CASE WHEN o.assigned_at IS NOT NULL THEN greatest(0,floor(extract(epoch FROM now()-o.assigned_at)))::int END,
 (SELECT count(*) FROM dispatch_offers f WHERE f.order_id=o.id AND f.status='EXPIRED')
 FROM orders o JOIN restaurants s ON s.id=o.restaurant_id WHERE o.id=$1 AND o.customer_id=$2`, id, customer).Scan(
		&r.Status, &r.Rider, &r.Pickup.Lat, &r.Pickup.Lng, &r.Drop.Lat, &r.Drop.Lng, &e.Paid, &e.Age, &e.AssignedAge, &e.Expired)
	return e, err
}
