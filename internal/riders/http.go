// Package riders tracks rider presence and proximity in Redis.
package riders

import (
	"context"
	"encoding/json"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"io"
	"net/http"
	"regexp"

	"github.com/go-chi/chi/v5"
	"tomato-live/internal/auth"
)

type locationWriter interface {
	Update(context.Context, string, float64, float64) error
}

// Register mounts location ingestion restricted to the authenticated rider.
func Register(r chi.Router, store *Store, tokens *auth.Tokens) {
	r.With(tokens.Require).Post("/api/riders/{id}/location", locationHandler(store))
}

var uuid = regexp.MustCompile(`(?i)^[a-f0-9]{8}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{4}-[a-f0-9]{12}$`)

func locationHandler(store locationWriter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := chi.URLParam(r, "id")
		p, ok := auth.FromContext(r.Context())
		if !ok || p.Role != auth.Rider || p.ID != id {
			writeError(w, 403, "FORBIDDEN", "Only the rider can update their location")
			return
		}
		var point struct {
			Lat *float64 `json:"lat"`
			Lng *float64 `json:"lng"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
		if !uuid.MatchString(id) || dec.Decode(&point) != nil || dec.Decode(new(any)) != io.EOF || point.Lat == nil || point.Lng == nil || !validPoint(*point.Lat, *point.Lng) {
			writeError(w, 400, "INVALID_LOCATION", "Valid rider ID, lat and lng required")
			return
		}
		if err := store.Update(r.Context(), id, *point.Lat, *point.Lng); err != nil {
			writeError(w, 503, "UNAVAILABLE", "Location storage unavailable")
			return
		}
		locationUpdates.Inc()
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": message, "details": struct{}{}}})
}

var locationUpdates = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_rider_location_updates_total", Help: "Successful rider pings."})
