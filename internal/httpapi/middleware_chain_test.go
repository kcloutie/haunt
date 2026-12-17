package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/store"
)

// chainDeps builds a Deps with store, sessions, and flow so NewRouter mounts
// the full optional-auth + CSRF chain.
func chainDeps(t *testing.T, ttl time.Duration) (Deps, *store.Store, *auth.SessionManager) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Migrate(); err != nil {
		t.Fatal(err)
	}
	sm := auth.NewSessionManager(st, ttl, false)
	deps := Deps{
		Cfg:      &config.Config{Dev: true},
		Sessions: sm,
		Flow:     auth.NewFlow(st, sm, []byte("test-secret"), nil),
	}
	return deps, st, sm
}

// issueSession signs user in and returns the raw session cookie value.
func issueSession(t *testing.T, sm *auth.SessionManager, userID int64) string {
	t.Helper()
	cookie, err := sm.Issue(context.Background(), userID)
	if err != nil {
		t.Fatal(err)
	}
	return cookie.Value
}

// postLogout sends POST /logout carrying both the session and CSRF tokens.
func postLogout(t *testing.T, srv *httptest.Server, session, csrf string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/logout", nil)
	if session != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	}
	if csrf != "" {
		req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: csrf})
		req.Header.Set(auth.CSRFHeader, csrf)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// getCSRF performs a safe request and returns the issued CSRF token.
func getCSRF(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for _, c := range resp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			return c.Value
		}
	}
	t.Fatal("no csrf cookie issued")
	return ""
}

func TestChainIssuesCSRFCookieOnSafeRequest(t *testing.T) {
	deps, _, _ := chainDeps(t, time.Hour)
	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	if getCSRF(t, srv) == "" {
		t.Fatal("expected csrf token")
	}
}

func TestChainLogoutWithValidSession(t *testing.T) {
	deps, st, sm := chainDeps(t, time.Hour)
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "u@example.com", "U", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	session := issueSession(t, sm, u.ID)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	resp := postLogout(t, srv, session, getCSRF(t, srv))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/" {
		t.Errorf("location = %q, want /", got)
	}

	// The session must be revoked server-side.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	if _, err := sm.Resolve(ctx, req); err == nil {
		t.Error("session still resolves after logout")
	}
}

func TestChainUnsafeWithoutCSRFTokenRejected(t *testing.T) {
	deps, st, sm := chainDeps(t, time.Hour)
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "u2@example.com", "U", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	session := issueSession(t, sm, u.ID)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	// Valid session but no CSRF pair: the middleware chain must reject it.
	resp := postLogout(t, srv, session, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
	if _, err := sm.Resolve(ctx, sessionRequest(session)); err != nil {
		t.Error("session should survive a CSRF rejection (no logout happened)")
	}
}

func TestChainExpiredSessionRedirectsToLogin(t *testing.T) {
	// A nanosecond TTL means the session is expired by the time it is used.
	deps, st, sm := chainDeps(t, time.Nanosecond)
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "u3@example.com", "U", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	session := issueSession(t, sm, u.ID)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	resp := postLogout(t, srv, session, getCSRF(t, srv))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/login?next=%2Flogout" {
		t.Errorf("location = %q, want login redirect", got)
	}
}

func TestChainRevokedSessionRedirectsToLogin(t *testing.T) {
	deps, st, sm := chainDeps(t, time.Hour)
	ctx := context.Background()
	u, err := st.CreateUser(ctx, "u4@example.com", "U", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	session := issueSession(t, sm, u.ID)

	// Revoke out-of-band (simulates logout elsewhere or admin action).
	if err := sm.Revoke(ctx, sessionRequest(session)); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	resp := postLogout(t, srv, session, getCSRF(t, srv))
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); got != "/login?next=%2Flogout" {
		t.Errorf("location = %q, want login redirect", got)
	}
}

func sessionRequest(raw string) *http.Request {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: raw})
	return req
}

func TestRouterDevLoginMounted(t *testing.T) {
	deps, st, _ := chainDeps(t, time.Hour)
	deps.Dev = auth.NewDevLogin(st, deps.Sessions, nil)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/login/dev")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /login/dev status = %d, want 200", resp.StatusCode)
	}

	csrf := getCSRF(t, srv)

	// Unsafe method without the CSRF pair must be rejected by the chain.
	form := strings.NewReader("email=dev@example.com")
	resp, err = srv.Client().Post(srv.URL+"/login/dev", "application/x-www-form-urlencoded", form)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without csrf status = %d, want 403", resp.StatusCode)
	}

	// With the cookie + hidden form field pair, login succeeds (303 to /).
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/login/dev",
		strings.NewReader("email=dev@example.com&csrf_token="+csrf))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: csrf})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST with csrf status = %d, want 303", resp.StatusCode)
	}
	if _, err := st.GetUserByEmail(context.Background(), "dev@example.com"); err != nil {
		t.Errorf("dev login did not create user: %v", err)
	}
}

func TestRouterDevLoginAbsentWithoutDeps(t *testing.T) {
	deps, _, _ := chainDeps(t, time.Hour)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/login/dev")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404 when Dev deps absent", resp.StatusCode)
	}
}

func TestSecurityHeaders(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dev      bool
		wantHSTS bool
	}{
		{name: "dev", dev: true},
		{name: "prod", dev: false, wantHSTS: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, _, _ := chainDeps(t, time.Hour)
			deps.Cfg.Dev = tc.dev

			srv := httptest.NewServer(NewRouter(deps))
			defer srv.Close()

			resp, err := srv.Client().Get(srv.URL + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()

			csp := resp.Header.Get("Content-Security-Policy")
			if !strings.Contains(csp, "frame-ancestors 'none'") {
				t.Errorf("CSP missing frame-ancestors: %q", csp)
			}
			if !strings.Contains(csp, "style-src 'self'") || strings.Contains(csp, "unsafe-inline") {
				t.Errorf("CSP must keep style-src 'self' with no inline styles, dev or prod: %q", csp)
			}
			if got := resp.Header.Get("X-Frame-Options"); got != "DENY" {
				t.Errorf("X-Frame-Options = %q, want DENY", got)
			}
			if got := resp.Header.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q, want nosniff", got)
			}
			hsts := resp.Header.Get("Strict-Transport-Security")
			if tc.wantHSTS && hsts == "" {
				t.Error("production response missing HSTS header")
			}
			if !tc.wantHSTS && hsts != "" {
				t.Errorf("dev response should not send HSTS: %q", hsts)
			}
		})
	}
}

func TestRouterAuthRoutesRateLimited(t *testing.T) {
	deps, _, _ := chainDeps(t, time.Hour)

	srv := httptest.NewServer(NewRouter(deps))
	defer srv.Close()

	// The limiter allows 20/minute; the 21st hit to a login endpoint must
	// be throttled. All test traffic shares the loopback connection, so it
	// lands in one bucket. The begin handler itself redirects (302/400), so
	// only the 429 matters here.
	var status int
	for i := 0; i < 25; i++ {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/auth/github/begin", nil)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		status = resp.StatusCode
		if status == http.StatusTooManyRequests {
			break
		}
	}
	if status != http.StatusTooManyRequests {
		t.Fatalf("status after 25 begin hits = %d, want 429", status)
	}

	// Non-auth routes are unaffected.
	resp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("/healthz = %d while auth is throttled, want 200", resp.StatusCode)
	}
}
