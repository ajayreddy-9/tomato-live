// Package support answers customer questions using authorized order and tracking evidence.
package support

import (
	"context"
	"fmt"
	"strings"
	"time"
	"tomato-live/internal/orders"
	"tomato-live/internal/tracking"
)

const (
	snapshot    = "get_order_snapshot"
	diagnostics = "get_delay_diagnostics"
)

// Evidence combines an order route with payment and timing signals.
type Evidence struct {
	Route       tracking.Route
	Paid        bool
	Age         int
	AssignedAge *int
	Expired     int
}

// Reader loads evidence for a specific order and customer.
type Reader interface {
	Load(context.Context, string, string) (Evidence, error)
}

// Tracker obtains the same snapshot used by the live stream.
type Tracker interface {
	Snapshot(context.Context, tracking.Route) (tracking.Snapshot, error)
}

// Selector chooses a read-only tool without receiving order credentials.
type Selector interface {
	Choose(context.Context, string) (string, error)
}

// Service binds model-selected tools to the authorized customer and order.
type Service struct {
	Orders   Reader
	Tracking Tracker
	Model    Selector
}

// Facts records the evidence and tool used to construct a support answer.
type Facts struct {
	tracking.Snapshot
	Paid        bool   `json:"paid"`
	Assigned    bool   `json:"assigned"`
	Age         int    `json:"seconds_in_status"`
	AssignedAge *int   `json:"seconds_since_assignment,omitempty"`
	Expired     int    `json:"expired_offers"`
	Tool        string `json:"tool"`
	Source      string `json:"source"`
}

// Answer combines the rendered explanation with the authoritative order status and delay signal.
type Answer struct {
	Text   string        `json:"answer"`
	Status orders.Status `json:"order_status"`
	Reason string        `json:"delay_reason"`
	Facts  Facts         `json:"grounded_facts"`
}

// These are operational signals, not estimates of an unobserved cause.
func classify(f Facts) string {
	switch f.Status {
	case orders.Delivered, orders.Cancelled:
		return "NONE"
	case orders.Placed:
		if !f.Paid {
			return "PAYMENT_PENDING"
		}
	case orders.Accepted:
		if f.Age >= 1200 {
			return "KITCHEN_DELAY"
		}
	case orders.Ready, orders.PickedUp:
		if f.Assigned && f.Lat == nil {
			return "RIDER_OFFLINE"
		}
		if f.Status == orders.Ready {
			if !f.Assigned && (f.Age >= 60 || f.Expired > 0) {
				return "DISPATCH_STALL"
			}
			if f.AssignedAge != nil && *f.AssignedAge >= 600 {
				return "PICKUP_DELAY"
			}
		}
	}
	return "NONE"
}

func statusText(f Facts) string {
	switch f.Status {
	case orders.Placed:
		if !f.Paid {
			return "Your order is placed and payment is pending."
		}
		return "Payment succeeded. Your order is waiting for restaurant acceptance."
	case orders.Accepted:
		return "The restaurant accepted your order and has not marked it ready yet."
	case orders.Ready:
		if !f.Assigned {
			return "Your order is ready and waiting for a rider."
		}
		return "Your order is ready. A rider is assigned and pickup is pending."
	case orders.PickedUp:
		return "Your rider has picked up your order and delivery is in progress."
	case orders.Delivered:
		return "Your order was delivered."
	case orders.Cancelled:
		return "Your order was cancelled."
	}
	return "The order status is unavailable."
}

func describe(f Facts, explain bool) Answer {
	reason := classify(f)
	text := statusText(f)
	if reason == "RIDER_OFFLINE" {
		text += " The rider’s live location is unavailable."
	}
	if explain {
		switch reason {
		case "KITCHEN_DELAY":
			text += " It has been at least 20 minutes since acceptance."
		case "DISPATCH_STALL":
			text += fmt.Sprintf(" It has been ready for %d seconds. Expired offers: %d.", f.Age, f.Expired)
		case "PICKUP_DELAY":
			text += " Pickup has been pending for at least 10 minutes since assignment."
		case "NONE":
			text += " There is no confirmed delay reason in the order data."
		}
	}
	if f.ETA != nil && *f.ETA > 0 {
		text += fmt.Sprintf(" Estimated arrival in about %d min.", (*f.ETA+59)/60)
	}
	return Answer{text, f.Status, reason, f}
}

// Ask checks ownership before inference and reloads evidence before rendering the response.
func (s Service) Ask(ctx context.Context, customer, id, question string) (Answer, error) {
	// Authorize before external calls. The model receives no database identifiers.
	_, err := s.Orders.Load(ctx, id, customer)
	if err != nil {
		return Answer{}, err
	}
	tool, source := snapshot, "fallback"
	q := strings.ToLower(question)
	for _, word := range []string{"why", "late", "delay", "taking", "slow", "stuck", "holding", "wait"} {
		if strings.Contains(q, word) {
			tool = diagnostics
			break
		}
	}
	if s.Model != nil {
		timeout, cancel := context.WithTimeout(ctx, 3*time.Second)
		selected, err := s.Model.Choose(timeout, question)
		cancel()
		if err == nil && (selected == snapshot || selected == diagnostics) {
			tool = selected
			source = "gemini"
		}
	}
	// Tool parameters are bound by the authenticated request, never by model output.
	tools := map[string]func(context.Context, string, string) (Answer, error){
		snapshot: s.getOrderSnapshot, diagnostics: s.getDelayDiagnostics,
	}
	answer, err := tools[tool](ctx, customer, id)
	if err != nil {
		return Answer{}, err
	}
	answer.Facts.Source = source
	return answer, nil
}
func (s Service) getOrderSnapshot(ctx context.Context, customer, id string) (Answer, error) {
	f, err := s.facts(ctx, customer, id)
	if err != nil {
		return Answer{}, err
	}
	f.Tool = snapshot
	return describe(f, false), nil
}
func (s Service) getDelayDiagnostics(ctx context.Context, customer, id string) (Answer, error) {
	f, err := s.facts(ctx, customer, id)
	if err != nil {
		return Answer{}, err
	}
	f.Tool = diagnostics
	return describe(f, true), nil
}
func (s Service) facts(ctx context.Context, customer, id string) (Facts, error) {
	e, err := s.Orders.Load(ctx, id, customer)
	if err != nil {
		return Facts{}, err
	}
	snap, err := s.Tracking.Snapshot(ctx, e.Route)
	if err != nil {
		return Facts{}, err
	}
	snap.Status = e.Route.Status
	return Facts{Snapshot: snap, Paid: e.Paid, Assigned: e.Route.Rider != "", Age: e.Age, AssignedAge: e.AssignedAge, Expired: e.Expired}, nil
}
