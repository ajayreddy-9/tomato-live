package orders

import (
	"context"
	"errors"
	"tomato-live/internal/auth"
)

type Status string

const (
	Placed    Status = "PLACED"
	Accepted  Status = "ACCEPTED"
	Ready     Status = "READY"
	PickedUp  Status = "PICKED_UP"
	Delivered Status = "DELIVERED"
	Cancelled Status = "CANCELLED"
)

type Order struct {
	ID            string `json:"id"`
	Status        Status `json:"status"`
	Total         int64  `json:"total"`
	CustomerID    string `json:"customer_id"`
	RestaurantID  string `json:"restaurant_id"`
	RiderID       string `json:"assigned_rider_id,omitempty"`
	PaymentStatus string `json:"payment_status"`
}

var (
	ErrForbidden = errors.New("not authorized for this order")
	ErrConflict  = errors.New("invalid transition")
)

func (o Order) CanRead(p auth.Principal) bool {
	return p.ID != "" && (p.Role == auth.Admin || p.Role == auth.Customer && p.ID == o.CustomerID || p.Role == auth.Restaurant && p.ID == o.RestaurantID || p.Role == auth.Rider && p.ID == o.RiderID)
}

var next = map[Status]Status{Placed: Accepted, Accepted: Ready, Ready: PickedUp, PickedUp: Delivered}

// CheckTransition must run against the locked order inside the write transaction.
func (o Order) CheckTransition(p auth.Principal, to Status) error {
	if !o.CanRead(p) {
		return ErrForbidden
	}
	if to == Cancelled {
		if o.Status != Placed && o.Status != Accepted && o.Status != Ready {
			return ErrConflict
		}
		if p.Role == auth.Restaurant || p.Role == auth.Admin || p.Role == auth.Customer && o.Status == Placed {
			return nil
		}
		return ErrForbidden
	}
	if want, ok := next[o.Status]; !ok || want != to {
		return ErrConflict
	}
	if o.PaymentStatus != "SUCCEEDED" {
		return ErrConflict
	}
	if (to == Accepted || to == Ready) && p.Role == auth.Restaurant {
		return nil
	}
	if (to == PickedUp || to == Delivered) && p.Role == auth.Rider {
		return nil
	}
	return ErrForbidden
}

// TransitionStore owns locking, persistence, outbox writes and capacity release.
type TransitionStore interface {
	Apply(context.Context, string, auth.Principal, Status) (Order, error)
}
