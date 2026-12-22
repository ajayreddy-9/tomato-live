package tracking

import (
	"math"
	"testing"
	"tomato-live/internal/orders"
)

func TestDistanceAndETA(t *testing.T) {
	a, b := Point{0, 179.99}, Point{0, -179.99}
	if math.Abs(distance(a, b)-2223.9) > 1 {
		t.Fatal("incorrect date-line distance")
	}
	r := Route{Status: orders.Ready, Pickup: a, Drop: b}
	if s := r.Snapshot(&a); s.ETA != nil || s.Lat != nil {
		t.Fatal("unassigned location exposed")
	}
	r.Rider = "r"
	if s := r.Snapshot(nil); s.ETA != nil || s.Lat != nil {
		t.Fatal("offline location exposed")
	}
	ready := r.Snapshot(&a)
	r.Status = orders.PickedUp
	picked := r.Snapshot(&a)
	if *picked.ETA != 501 || *ready.ETA != 591 {
		t.Fatalf("ETA got %d and %d", *picked.ETA, *ready.ETA)
	}
	if *r.Snapshot(&b).ETA >= *picked.ETA {
		t.Fatal("arrival did not reduce ETA")
	}
	r.Status = orders.Delivered
	if s := r.Snapshot(&b); *s.ETA != 0 || s.Lat != nil || s.Lng != nil {
		t.Fatal("delivery snapshot")
	}
	r.Status = orders.Cancelled
	if s := r.Snapshot(&b); s.ETA != nil || s.Lat != nil {
		t.Fatal("cancelled snapshot")
	}
}
