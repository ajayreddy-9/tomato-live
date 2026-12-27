package observability

import (
	"context"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"net/http"
	"time"
)

// Check reports whether a dependency is usable within the supplied deadline.
type Check func(context.Context) error

// Router installs tracing, health probes, metrics and API documentation.
func Router(checks ...Check) *chi.Mux {
	r := chi.NewRouter()
	r.Use(instrument)
	r.Get("/docs", docs)
	r.Get("/openapi.json", schema)
	r.NotFound(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 404, `{"error":{"code":"NOT_FOUND","message":"Route not found","details":{}}}`)
	})
	r.MethodNotAllowed(func(w http.ResponseWriter, _ *http.Request) {
		reply(w, 405, `{"error":{"code":"METHOD_NOT_ALLOWED","message":"Method not allowed","details":{}}}`)
	})
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, `{"status":"ok"}`) })
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		for _, check := range checks {
			if check(ctx) != nil {
				reply(w, 503, `{"error":{"code":"UNAVAILABLE","message":"Dependency unavailable","details":{}}}`)
				return
			}
		}
		reply(w, 200, `{"status":"ready"}`)
	})
	r.Handle("/metrics", promhttp.Handler())
	return r
}
func reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}
