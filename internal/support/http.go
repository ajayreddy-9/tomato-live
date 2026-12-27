package support

import (
	"encoding/json"
	"errors"
	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"io"
	"net/http"
	"strings"
	"tomato-live/internal/auth"
)

var queries = promauto.NewCounterVec(prometheus.CounterOpts{Name: "tomato_support_answers_total", Help: "Support answers by observed delay signal and tool selector."}, []string{"reason", "source"})

// Register mounts the customer-only support endpoint.
func Register(r chi.Router, tokens *auth.Tokens, s Service) {
	r.With(tokens.Require).Post("/api/support/ask", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		enc := json.NewEncoder(w)
		fail := func(status int, code string) {
			w.WriteHeader(status)
			_ = enc.Encode(map[string]any{"error": map[string]any{"code": code, "message": http.StatusText(status), "details": struct{}{}}})
		}
		p, _ := auth.FromContext(r.Context())
		if p.Role != auth.Customer {
			fail(403, "FORBIDDEN")
			return
		}
		var req struct {
			ID       string `json:"order_id"`
			Question string `json:"question"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		if dec.Decode(&req) != nil || dec.Decode(new(any)) != io.EOF || len(req.ID) != 36 || uuid.Validate(req.ID) != nil || strings.TrimSpace(req.Question) == "" || len(req.Question) > 1000 {
			fail(400, "INVALID_INPUT")
			return
		}
		a, err := s.Ask(r.Context(), p.ID, req.ID, req.Question)
		if errors.Is(err, pgx.ErrNoRows) {
			fail(404, "NOT_FOUND")
			return
		}
		if err != nil {
			fail(503, "UNAVAILABLE")
			return
		}
		queries.WithLabelValues(a.Reason, a.Facts.Source).Inc()
		_ = enc.Encode(a)
	})
}
