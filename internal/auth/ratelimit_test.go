package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
)

func TestRateLimitPerClient(t *testing.T) {
	limiter := auth.RateLimit(3, time.Minute)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	do := func(ip string) *http.Response {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/auth/github/begin", nil)
		req.RemoteAddr = ip + ":1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Result()
	}

	for i := 0; i < 3; i++ {
		if resp := do("10.0.0.1"); resp.StatusCode != http.StatusOK {
			t.Fatalf("request %d = %d, want 200", i+1, resp.StatusCode)
		}
	}
	resp := do("10.0.0.1")
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("4th request = %d, want 429", resp.StatusCode)
	}
	if resp.Header.Get("Retry-After") == "" {
		t.Error("429 missing Retry-After header")
	}

	// A different client is unaffected.
	if resp := do("10.0.0.2"); resp.StatusCode != http.StatusOK {
		t.Fatalf("second client = %d, want 200", resp.StatusCode)
	}
}

func TestRateLimitUsesForwardedFor(t *testing.T) {
	limiter := auth.RateLimit(1, time.Minute)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	send := func(xff string) int {
		req := httptest.NewRequest(http.MethodGet, "/auth/github/begin", nil)
		req.RemoteAddr = "198.41.0.4:53" // proxy address, constant
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Code
	}

	if code := send("203.0.113.7, 198.41.0.4"); code != http.StatusOK {
		t.Fatalf("first hop = %d, want 200", code)
	}
	// Same real client behind a different proxy chain is still limited.
	if code := send("203.0.113.7, 198.41.0.5"); code != http.StatusTooManyRequests {
		t.Fatalf("same client via other proxy = %d, want 429", code)
	}
	// A different real client passes.
	if code := send("203.0.113.8"); code != http.StatusOK {
		t.Fatalf("other client = %d, want 200", code)
	}
	// No header at all falls back to RemoteAddr, which is its own bucket.
	if code := send(""); code != http.StatusOK {
		t.Fatalf("no XFF = %d, want 200", code)
	}
}

func TestRateLimitWindowResets(t *testing.T) {
	limiter := auth.RateLimit(1, 50*time.Millisecond)
	handler := limiter(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/auth/github/begin", nil)
	req.RemoteAddr = "10.1.2.3:9"
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	deadline := time.Now().Add(2 * time.Second)
	for {
		rec = httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code == http.StatusOK {
			return // window rolled over
		}
		if time.Now().After(deadline) {
			t.Fatalf("window never reset, last status %d body %q", rec.Code, strings.TrimSpace(rec.Body.String()))
		}
		time.Sleep(10 * time.Millisecond)
	}
}
