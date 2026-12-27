// Package tracking streams customer-owned delivery updates and estimates remaining travel time.
package tracking

import (
	"context"
	"github.com/jackc/pgx/v5/pgxpool"
	"math"
	"tomato-live/internal/orders"
)

// Point holds latitude and longitude in degrees.
type Point struct{ Lat, Lng float64 }

// Route describes the delivery legs and assigned rider for one order.
type Route struct {
	Status       orders.Status
	Rider        string
	Pickup, Drop Point
}

// Snapshot is the complete customer-visible state for one tracking update.
type Snapshot struct {
	Status orders.Status `json:"status"`
	Lat    *float64      `json:"rider_lat"`
	Lng    *float64      `json:"rider_lng"`
	ETA    *int          `json:"eta_seconds"`
}

func distance(a, b Point) float64 {
	const rad = math.Pi / 180
	x, y := math.Sin((b.Lat-a.Lat)*rad/2), math.Sin((b.Lng-a.Lng)*rad/2)
	h := x*x + math.Cos(a.Lat*rad)*math.Cos(b.Lat*rad)*y*y
	return 12742000 * math.Asin(math.Sqrt(min(1, h)))
}

// Terminal reports whether the stream should close after the next snapshot.
func (r Route) Terminal() bool { return r.Status == orders.Delivered || r.Status == orders.Cancelled }

// Snapshot estimates remaining travel and hides stale or terminal coordinates.
func (r Route) Snapshot(location *Point) Snapshot {
	s := Snapshot{Status: r.Status}
	if r.Status == orders.Delivered {
		s.ETA = new(int)
		return s
	}
	if r.Rider == "" || location == nil || (r.Status != orders.Ready && r.Status != orders.PickedUp) {
		return s
	}
	s.Lat = &location.Lat
	s.Lng = &location.Lng
	// Approximate urban travel at 20 km/h, with a road detour factor and pickup handoff.
	metres := distance(*location, r.Drop)
	handoff := 0
	if r.Status == orders.Ready {
		metres = distance(*location, r.Pickup) + distance(r.Pickup, r.Drop)
		handoff = 90
	}
	seconds := max(1, int(math.Ceil(metres*1.25*3.6/20))+handoff)
	s.ETA = &seconds
	return s
}

// RouteReader resolves a route only for its owning customer.
type RouteReader interface {
	Load(context.Context, string, string) (Route, error)
}

// Postgres reads route details from orders and restaurants.
type Postgres struct{ Pool *pgxpool.Pool }

// Load returns the customer-owned route or an error if it is inaccessible.
func (p Postgres) Load(ctx context.Context, id, customer string) (Route, error) {
	var r Route
	err := p.Pool.QueryRow(ctx, `SELECT o.status,coalesce(o.assigned_rider_id::text,''),s.lat,s.lng,o.delivery_lat,o.delivery_lng
 FROM orders o JOIN restaurants s ON s.id=o.restaurant_id WHERE o.id=$1 AND o.customer_id=$2`, id, customer).Scan(&r.Status, &r.Rider, &r.Pickup.Lat, &r.Pickup.Lng, &r.Drop.Lat, &r.Drop.Lng)
	return r, err
}
