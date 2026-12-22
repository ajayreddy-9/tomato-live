package orders

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/internal/auth"
)

type checkout struct {
	Restaurant string `json:"restaurant_id"`
	Total      int64  `json:"total"`
	Address    struct {
		Lat *float64 `json:"lat"`
		Lng *float64 `json:"lng"`
	} `json:"delivery_address"`
}

var uuid = regexp.MustCompile("^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$")
var invalid = errors.New("invalid request")

type Listener interface{ Changed(context.Context, string) }

func Register(r chi.Router, pool *pgxpool.Pool, tokens *auth.Tokens, listeners ...Listener) {
	s := store{pool, listeners}
	routes := r.With(tokens.Require)
	routes.Post("/api/orders", s.create)
	routes.Get("/api/orders/{id}", s.get)
	routes.Post("/api/orders/{id}/status", s.change)
}

func respond(w http.ResponseWriter, status int, data any, err error) {
	if err != nil {
		var dbErr *pgconn.PgError
		code := "UNAVAILABLE"
		status = 503
		switch {
		case errors.Is(err, invalid), errors.As(err, &dbErr) && dbErr.Code == "23503":
			status, code = 400, "INVALID_REQUEST"
		case errors.Is(err, ErrForbidden):
			status, code = 403, "FORBIDDEN"
		case errors.Is(err, pgx.ErrNoRows):
			status, code = 404, "NOT_FOUND"
		case errors.Is(err, ErrConflict):
			status, code = 409, "CONFLICT"
		}
		data = map[string]any{"error": map[string]any{"code": code, "message": http.StatusText(status), "details": struct{}{}}}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

func (s store) create(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.FromContext(r.Context())
	if p.Role != auth.Customer {
		respond(w, 0, nil, ErrForbidden)
		return
	}
	key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	var c checkout
	if key == "" || len(key) > 2048 || json.Unmarshal(readBody(w, r), &c) != nil || !uuid.MatchString(c.Restaurant) || c.Total <= 0 || c.Address.Lat == nil || c.Address.Lng == nil || *c.Address.Lat < -85.05112878 || *c.Address.Lat > 85.05112878 || *c.Address.Lng < -180 || *c.Address.Lng > 180 {
		respond(w, 0, nil, invalid)
		return
	}
	c.Restaurant = strings.ToLower(c.Restaurant)
	normalized, _ := json.Marshal(c)
	hash := sha256.Sum256(normalized)
	result, err := s.insert(r.Context(), p.ID, key, c, hash[:])
	respond(w, 201, result, err)
}

func (s store) get(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if !uuid.MatchString(id) {
		respond(w, 0, nil, invalid)
		return
	}
	p, _ := auth.FromContext(r.Context())
	o, err := scan(s.pool.QueryRow(r.Context(), lookup, id))
	if err == nil && !o.CanRead(p) {
		err = pgx.ErrNoRows
	}
	respond(w, 200, o, err)
}

func (s store) change(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var body struct {
		Status Status `json:"status"`
	}
	if !uuid.MatchString(id) || json.Unmarshal(readBody(w, r), &body) != nil {
		respond(w, 0, nil, invalid)
		return
	}
	switch body.Status {
	case Placed, Accepted, Ready, PickedUp, Delivered, Cancelled:
	default:
		respond(w, 0, nil, invalid)
		return
	}
	p, _ := auth.FromContext(r.Context())
	o, err := s.Apply(r.Context(), id, p, body.Status)
	if err == nil {
		for _, l := range s.listeners {
			l.Changed(r.Context(), o.ID)
		}
	}
	respond(w, 200, o, err)
}

func readBody(w http.ResponseWriter, r *http.Request) []byte {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		return nil
	}
	return b
}
