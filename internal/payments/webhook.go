// Package payments authenticates provider callbacks and applies each successful payment once.
package payments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"tomato-live/internal/observability"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type event struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	Data struct {
		OrderID string `json:"order_id"`
		Amount  int64  `json:"amount"`
	} `json:"data"`
}

var uuid = regexp.MustCompile("^[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$")

func verifyWebhookSignature(secret, body []byte, header string, now int64) bool {
	prefix, digest, ok := strings.Cut(header, ",v1=")
	stamp, found := strings.CutPrefix(prefix, "t=")
	ts, err := strconv.ParseInt(stamp, 10, 64)
	if len(secret) == 0 || !ok || !found || err != nil || ts < now-300 || ts > now+300 || len(digest) != 64 {
		return false
	}
	sig, err := hex.DecodeString(digest)
	if err != nil {
		return false
	}
	// Sign the original bytes. Re-encoding JSON would invalidate the provider signature.
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	return hmac.Equal(sig, mac.Sum(nil))
}

// Register mounts the signed webhook independently of bearer authentication.
func Register(r chi.Router, pool *pgxpool.Pool, secret []byte) {
	r.Post("/api/payments/webhook", func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || len(r.Header.Values("X-Signature")) != 1 || !verifyWebhookSignature(secret, body, r.Header.Get("X-Signature"), time.Now().Unix()) {
			signatureFailures.Inc()
			fail(w, 401, "UNAUTHORIZED")
			return
		}
		var e event
		if json.Unmarshal(body, &e) != nil || strings.TrimSpace(e.ID) == "" || len(e.ID) > 2048 || e.Type != "payment.succeeded" || !uuid.MatchString(e.Data.OrderID) || e.Data.Amount <= 0 {
			fail(w, 400, "INVALID_REQUEST")
			return
		}
		e.Data.OrderID = strings.ToLower(e.Data.OrderID)
		switch recordSuccessfulPayment(r.Context(), pool, e) {
		case nil:
			observability.Logger(r.Context()).Info("payment.succeeded", "order_id", e.Data.OrderID)
			w.WriteHeader(200)
		case missing:
			fail(w, 404, "NOT_FOUND")
		case conflict:
			paymentConflicts.Inc()
			observability.Logger(r.Context()).Warn("payment.conflict", "order_id", e.Data.OrderID)
			fail(w, 409, "CONFLICT")
		case mismatch:
			fail(w, 400, "INVALID_AMOUNT")
		default:
			fail(w, 503, "UNAVAILABLE")
		}
	})
}

func fail(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": http.StatusText(status), "details": struct{}{}}})
}

var signatureFailures = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_payment_signature_failures_total", Help: "Invalid or stale webhook signatures."})

var paymentConflicts = promauto.NewCounter(prometheus.CounterOpts{Name: "tomato_payment_conflicts_total", Help: "Duplicate or conflicting payments."})
