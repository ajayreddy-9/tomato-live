package observability

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
)

// A single script makes counter creation and expiry atomic across API replicas.
var countRequests = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return {n, redis.call('PTTL', KEYS[1])}
`)

// RateLimit bounds API traffic by peer address (and optionally trusted proxy
// header when TRUST_PROXY=true). Unverified bearer tokens are intentionally not
// used as Redis keys to prevent key-space exhaustion; webhooks are exempt.
func RateLimit(client *redis.Client, next http.Handler) http.Handler {
	trustProxy := os.Getenv("TRUST_PROXY") == "true"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") || r.URL.Path == "/api/payments/webhook" {
			next.ServeHTTP(w, r)
			return
		}
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		if trustProxy {
			if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(realIP) != nil {
				host = realIP
			}
		}
		key := "limit:peer:" + digest(host)
		result, err := countRequests.Run(r.Context(), client, []string{key}, (time.Minute).Milliseconds()).Int64Slice()
		if err != nil || len(result) != 2 {
			// Fail open on Redis errors so Postgres-only routes remain available.
			Logger(r.Context()).Warn("ratelimit.unavailable")
			next.ServeHTTP(w, r)
			return
		}
		if result[0] > 20000 {
			seconds := (result[1] + 999) / 1000
			if seconds < 1 {
				seconds = 1
			}
			w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
			reply(w, http.StatusTooManyRequests, `{"error":{"code":"RATE_LIMITED","message":"Too many requests","details":{}}}`)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func digest(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}
