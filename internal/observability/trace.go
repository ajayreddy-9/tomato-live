// Package observability provides HTTP probes, bounded metrics and distributed tracing.
package observability

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdk "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type requestKey struct{}

var requests = promauto.NewCounterVec(prometheus.CounterOpts{Name: "tomato_http_requests_total", Help: "Completed HTTP requests."}, []string{"method", "route", "status"})
var duration = promauto.NewHistogramVec(prometheus.HistogramOpts{Name: "tomato_http_request_duration_seconds", Help: "HTTP lifetime including streaming."}, []string{"method", "route"})

// Configure installs a local tracer and enables OTLP HTTP export only when configured.
func Configure() func() {
	options := []sdk.TracerProviderOption{sdk.WithResource(resource.NewSchemaless(attribute.String("service.name", "tomato-live")))}
	if os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") != "" || os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") != "" {
		exporter, err := otlptracehttp.New(context.Background())
		if err == nil {
			options = append(options, sdk.WithBatcher(exporter))
		} else {
			slog.Warn("tracing.exporter_unavailable")
		}
	}
	provider := sdk.NewTracerProvider(options...)
	otel.SetTracerProvider(provider)
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if provider.Shutdown(ctx) != nil {
			slog.Warn("tracing.shutdown_failed")
		}
	}
}

// Logger attaches correlation fields without capturing headers, payloads or query strings.
func Logger(ctx context.Context) *slog.Logger {
	sc := trace.SpanContextFromContext(ctx)
	log := slog.Default()
	if sc.IsValid() {
		log = log.With("trace_id", sc.TraceID().String(), "span_id", sc.SpanID().String())
	}
	if id, ok := ctx.Value(requestKey{}).(string); ok {
		log = log.With("request_id", id)
	}
	return log
}

// Carrier stores only traceparent and a server-generated request ID across queue hops.
type Carrier struct {
	Parent  string `json:"traceparent,omitempty"`
	Request string `json:"request_id,omitempty"`
}

// Capture serializes the active span for the transactional outbox.
func Capture(ctx context.Context) Carrier {
	h := propagation.MapCarrier{}
	propagation.TraceContext{}.Inject(ctx, h)
	id, _ := ctx.Value(requestKey{}).(string)
	return Carrier{h["traceparent"], id}
}

// Consume starts a child span or a fresh trace for legacy and recovery jobs.
func (c Carrier) Consume(ctx context.Context, name string) (context.Context, trace.Span) {
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier{"traceparent": c.Parent})
	if id, err := uuid.Parse(c.Request); err == nil {
		ctx = context.WithValue(ctx, requestKey{}, id.String())
	}
	return otel.Tracer("tomato-live").Start(ctx, name, trace.WithSpanKind(trace.SpanKindConsumer))
}

func instrument(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		method := r.Method
		switch method {
		case "GET", "POST", "HEAD", "OPTIONS", "PUT", "PATCH", "DELETE":
		default:
			method = "OTHER"
		}
		// Honor W3C traceparent but never propagate arbitrary baggage.
		ctx := propagation.TraceContext{}.Extract(r.Context(), propagation.MapCarrier{"traceparent": r.Header.Get("traceparent")})
		requestID := uuid.NewString()
		ctx = context.WithValue(ctx, requestKey{}, requestID)
		ctx, span := otel.Tracer("tomato-live").Start(ctx, "HTTP "+method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()
		w.Header().Set("X-Request-ID", requestID)
		if sc := span.SpanContext(); sc.IsValid() {
			w.Header().Set("X-Trace-ID", sc.TraceID().String())
		}
		// Chi preserves flushing and Unwrap for SSE write deadlines.
		writer := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		defer func() {
			route := "unmatched"
			if rc := chi.RouteContext(ctx); rc != nil && rc.RoutePattern() != "" {
				route = rc.RoutePattern()
			}
			status := writer.Status()
			panicValue := recover()
			if panicValue != nil {
				status = 500
			} else if status == 0 {
				status = 200
			}
			elapsed := time.Since(start)
			requests.WithLabelValues(method, route, strconv.Itoa(status)).Inc()
			duration.WithLabelValues(method, route).Observe(elapsed.Seconds())
			span.SetName(method + " " + route)
			span.SetAttributes(attribute.String("http.route", route), attribute.String("http.request.method", method), attribute.Int("http.response.status_code", status))
			log := Logger(ctx).With("method", method, "route", route, "status", status, "duration_ms", elapsed.Milliseconds())
			if status >= 500 {
				span.SetStatus(codes.Error, "server error")
				log.Error("http.completed")
			} else {
				log.Info("http.completed")
			}
			if panicValue != nil {
				panic(panicValue)
			}
		}()
		next.ServeHTTP(writer, r.WithContext(ctx))
	})
}
