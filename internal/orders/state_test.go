package orders

import (
	"testing"
	"tomato-live/internal/auth"
)

func TestTransitions(t *testing.T) {
	o := Order{CustomerID: "c", RestaurantID: "s", RiderID: "r", PaymentStatus: "SUCCEEDED"}
	c := auth.Principal{ID: "c", Role: auth.Customer}
	s := auth.Principal{ID: "s", Role: auth.Restaurant}
	r := auth.Principal{ID: "r", Role: auth.Rider}
	a := auth.Principal{ID: "a", Role: auth.Admin}
	for _, from := range []Status{Placed, Accepted, Ready, PickedUp, Delivered, Cancelled} {
		o.Status = from
		for _, to := range []Status{Placed, Accepted, Ready, PickedUp, Delivered, Cancelled} {
			for _, p := range []auth.Principal{c, s, r, a, {ID: "other", Role: auth.Rider}} {
				ok := p == s && (from == Placed && to == Accepted || from == Accepted && to == Ready) || p == r && (from == Ready && to == PickedUp || from == PickedUp && to == Delivered) ||
					to == Cancelled && ((p == a || p == s) && (from == Placed || from == Accepted || from == Ready) || p == c && from == Placed)
				if (o.CheckTransition(p, to) == nil) != ok {
					t.Fatalf("%s -> %s by %v", from, to, p)
				}
			}
		}
	}
	o.Status = Placed
	o.PaymentStatus = "PENDING"
	if o.CheckTransition(s, Accepted) != ErrConflict {
		t.Fatal("unpaid acceptance")
	}
}
