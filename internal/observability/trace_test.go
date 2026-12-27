package observability

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
)

func TestTraceContinuity(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")
	defer otel.SetTracerProvider(otel.GetTracerProvider())
	defer Configure()()
	var logs bytes.Buffer
	defer slog.SetDefault(slog.Default())
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	router := Router()
	router.Post("/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		parent := trace.SpanContextFromContext(r.Context())
		payload, err := json.Marshal(Capture(r.Context()))
		if err != nil {
			t.Fatal(err)
		}
		var carrier Carrier
		if err = json.Unmarshal(payload, &carrier); err != nil {
			t.Fatal(err)
		}
		ctx, child := carrier.Consume(context.Background(), "dispatch:attempt")
		defer child.End()
		if child.SpanContext().TraceID() != parent.TraceID() || child.SpanContext().SpanID() == parent.SpanID() {
			t.Fatal("invalid child span")
		}
		Logger(ctx).Info("worker.received")
		w.WriteHeader(201)
	})
	const id = "4bf92f3577b34da6a3ce929d0e0e4736"
	for _, header := range []string{"00-" + id + "-00f067aa0ba902b7-01", "invalid"} {
		logs.Reset()
		req := httptest.NewRequest("POST", "/orders/secret-path?token=secret-query", strings.NewReader("secret-body"))
		req.Header.Set("traceparent", header)
		req.Header.Set("Authorization", "Bearer secret-token")
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		traceID, requestID := w.Header().Get("X-Trace-ID"), w.Header().Get("X-Request-ID")
		if w.Code != 201 || len(traceID) != 32 || requestID == "" || (traceID == id) != (header != "invalid") {
			t.Fatal("invalid correlation headers")
		}
		for _, v := range []string{traceID, requestID} {
			if strings.Count(logs.String(), v) != 2 {
				t.Fatal("missing correlation")
			}
		}
		if strings.Contains(logs.String(), "secret-") || !strings.Contains(logs.String(), "/orders/{id}") {
			t.Fatal("unsafe request logging")
		}
	}
}
