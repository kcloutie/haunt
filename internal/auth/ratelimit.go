package auth

import (
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// RateLimit returns a fixed-window per-client limiter for auth endpoints.
// Each client IP gets limit requests per window; over the limit the response
// is 429 with Retry-After. Windows are counted in memory, so a restart
// resets them: that is fine for slowing down credential stuffing and OAuth
// probing, which is the goal on a single-VM cottage deployment.
//
// Client identity prefers the first X-Forwarded-For entry because production
// runs behind Fly.io/Cloudflare, which append the real client there. A
// directly exposed listener would let clients spoof that header; dev mode is
// loopback-only and production must sit behind the proxy.
func RateLimit(limit int, window time.Duration) func(http.Handler) http.Handler {
	type bucket struct {
		count   int
		expires time.Time
	}
	var (
		mu      sync.Mutex
		buckets = map[string]*bucket{}
	)
	// prune removes expired buckets; called when the map grows large so one
	// request burst cannot leak memory for IPs that never return.
	prune := func(now time.Time) {
		for k, b := range buckets {
			if now.After(b.expires) {
				delete(buckets, k)
			}
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			now := time.Now()
			key := clientIP(r)

			mu.Lock()
			if len(buckets) > 4096 {
				prune(now)
			}
			b, ok := buckets[key]
			if !ok || now.After(b.expires) {
				b = &bucket{expires: now.Add(window)}
				buckets[key] = b
			}
			b.count++
			over := b.count > limit
			retry := time.Until(b.expires)
			mu.Unlock()

			if over {
				secs := int(retry.Seconds()) + 1
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				http.Error(w, "too many requests; slow down", http.StatusTooManyRequests)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// clientIP extracts the caller address: first X-Forwarded-For hop when a
// proxy set one, else the TCP remote address without its port.
func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		if first, _, _ := strings.Cut(xff, ","); strings.TrimSpace(first) != "" {
			return strings.TrimSpace(first)
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
