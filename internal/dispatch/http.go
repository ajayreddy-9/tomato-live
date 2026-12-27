// Package dispatch assigns ready orders through expiring rider reservations.
package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"net/http"
	"tomato-live/internal/auth"
	"tomato-live/internal/orders"
)

// Offers lists and accepts offers scoped to one authenticated rider.
type Offers interface {
	Offers(context.Context, string) ([]Offer, error)
	Accept(context.Context, string, string) (orders.Order, error)
}

// Register mounts the rider-only list and acceptance routes.
func Register(r chi.Router, s Offers, tokens *auth.Tokens, listeners ...orders.Listener) {
	handler := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		fail := func(status int, code string) {
			w.WriteHeader(status)
			_ = enc.Encode(map[string]any{"error": map[string]any{"code": code, "message": http.StatusText(status), "details": struct{}{}}})
		}
		p, _ := auth.FromContext(r.Context())
		if p.Role != auth.Rider || p.ID != chi.URLParam(r, "id") {
			fail(403, "FORBIDDEN")
			return
		}
		var result any
		var err error
		if r.Method == http.MethodGet {
			var list []Offer
			list, err = s.Offers(r.Context(), p.ID)
			if list == nil {
				list = []Offer{}
			}
			result = map[string]any{"offers": list}
		} else {
			id := chi.URLParam(r, "offerId")
			if len(id) != 36 || uuid.Validate(id) != nil {
				fail(400, "INVALID_OFFER")
				return
			}
			var o orders.Order
			o, err = s.Accept(r.Context(), p.ID, id)
			result = o
			if err == nil {
				for _, l := range listeners {
					l.Changed(r.Context(), o.ID)
				}
			}
		}
		switch {
		case errors.Is(err, conflict):
			fail(409, "OFFER_UNAVAILABLE")
		case err != nil:
			fail(503, "UNAVAILABLE")
		default:
			_ = enc.Encode(result)
		}
	}
	secured := r.With(tokens.Require)
	secured.Get("/api/riders/{id}/offers", handler)
	secured.Post("/api/riders/{id}/offers/{offerId}/accept", handler)
}
