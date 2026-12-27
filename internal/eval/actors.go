// Package eval provisions test identities only when explicitly enabled.
package eval

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"tomato-live/internal/auth"
)

// Locations seeds the presence and position of a new evaluation rider.
type Locations interface {
	Update(context.Context, string, float64, float64) error
}
type seed struct {
	Riders      int                         `json:"riders"`
	Restaurants int                         `json:"restaurants"`
	Customers   int                         `json:"customers"`
	Capacity    int                         `json:"rider_capacity"`
	Near        struct{ Lat, Lng *float64 } `json:"near"`
}

func (s seed) valid() bool {
	return s.Near.Lat != nil && s.Near.Lng != nil && math.Abs(*s.Near.Lat) <= 85.05112878 && math.Abs(*s.Near.Lng) <= 180 &&
		s.Riders >= 0 && s.Riders <= 1000 && s.Restaurants >= 0 && s.Restaurants <= 1000 && s.Customers >= 0 && s.Customers <= 1000 && s.Capacity > 0 && s.Capacity <= 2147483647
}

type actor struct {
	ID       string `json:"id"`
	Token    string `json:"token"`
	Capacity int    `json:"capacity,omitempty"`
}

// Register mounts synthetic actor provisioning and must only be called when evaluation is enabled.
func Register(r chi.Router, pool *pgxpool.Pool, tokens *auth.Tokens, locations Locations) {
	r.Post("/api/eval/actors", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		var s seed
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		dec.DisallowUnknownFields()
		if dec.Decode(&s) != nil || dec.Decode(new(any)) != io.EOF || !s.valid() {
			w.WriteHeader(400)
			_, _ = w.Write([]byte(`{"error":{"code":"INVALID_INPUT","message":"Check counts, capacity and near coordinates","details":{}}}`))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		result := map[string][]actor{"riders": {}, "restaurants": {}, "customers": {}}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `INSERT INTO actors(role)
 SELECT role FROM (VALUES ('customer',$1::int),('restaurant',$2::int),('rider',$3::int)) AS groups(role,n)
 CROSS JOIN LATERAL generate_series(1,n) RETURNING id,role`, s.Customers, s.Restaurants, s.Riders)
			if err != nil {
				return err
			}
			people, err := pgx.CollectRows(rows, pgx.RowToStructByPos[auth.Principal])
			if err != nil {
				return err
			}
			var riders, restaurants [][]any
			for _, p := range people {
				token, err := tokens.Issue(p, 24*time.Hour)
				if err != nil {
					return err
				}
				a := actor{ID: p.ID, Token: token}
				switch p.Role {
				case auth.Rider:
					a.Capacity = s.Capacity
					riders = append(riders, []any{p.ID, s.Capacity})
				case auth.Restaurant:
					restaurants = append(restaurants, []any{p.ID, *s.Near.Lat, *s.Near.Lng})
				}
				key := string(p.Role) + "s"
				result[key] = append(result[key], a)
			}
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"restaurants"}, []string{"id", "lat", "lng"}, pgx.CopyFromRows(restaurants)); err != nil {
				return err
			}
			if _, err = tx.CopyFrom(ctx, pgx.Identifier{"riders"}, []string{"id", "capacity"}, pgx.CopyFromRows(riders)); err != nil {
				return err
			}
			return nil
		})
		if err != nil {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"code":"UNAVAILABLE","message":"Actor provisioning failed","details":{}}}`))
			return
		}
		for _, a := range result["riders"] {
			if err := locations.Update(ctx, a.ID, *s.Near.Lat, *s.Near.Lng); err != nil {
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"error":{"code":"UNAVAILABLE","message":"Rider location seeding failed","details":{}}}`))
				return
			}
		}
		_ = json.NewEncoder(w).Encode(result)
	})
}
