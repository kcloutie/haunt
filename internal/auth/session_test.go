package auth_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/store"
)

func newStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "auth.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func mustUser(t *testing.T, s *store.Store, email string) *store.User {
	t.Helper()
	u, err := s.CreateUser(t.Context(), email, "Test", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	return u
}

func TestSessionIssueResolveRevoke(t *testing.T) {
	s := newStore(t)
	u := mustUser(t, s, "sam@example.com")
	sm := auth.NewSessionManager(s, 24*time.Hour, false)

	cookie, err := sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if cookie.Value == "" {
		t.Fatal("cookie value empty")
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode {
		t.Error("session cookie must be HttpOnly + Lax")
	}
	if cookie.Secure {
		t.Error("Secure must be off when manager is insecure (dev)")
	}

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	got, err := sm.Resolve(t.Context(), req)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("resolved user = %d, want %d", got.ID, u.ID)
	}

	// Garbage cookie resolves to ErrNoSession.
	req = httptest.NewRequest("GET", "/", nil)
	req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: "forged"})
	if _, err := sm.Resolve(t.Context(), req); err != auth.ErrNoSession {
		t.Errorf("forged cookie err = %v, want ErrNoSession", err)
	}

	// No cookie at all.
	if _, err := sm.Resolve(t.Context(), httptest.NewRequest("GET", "/", nil)); err != auth.ErrNoSession {
		t.Errorf("missing cookie err = %v, want ErrNoSession", err)
	}

	// Revoke logs out.
	req = httptest.NewRequest("GET", "/logout", nil)
	req.AddCookie(cookie)
	if err := sm.Revoke(t.Context(), req); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := sm.Resolve(t.Context(), req); err != auth.ErrNoSession {
		t.Errorf("after revoke err = %v, want ErrNoSession", err)
	}
}

func TestSessionSlidingWindow(t *testing.T) {
	s := newStore(t)
	u := mustUser(t, s, "slide@example.com")
	// 60ms window: access at ~30ms must refresh it so the session survives
	// another 30ms of idle time.
	sm := auth.NewSessionManager(s, 60*time.Millisecond, false)

	cookie, err := sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(30 * time.Millisecond)
	if _, err := sm.Resolve(t.Context(), cookieReq(cookie)); err != nil {
		t.Fatalf("mid-window resolve: %v", err)
	}
	time.Sleep(40 * time.Millisecond) // 70ms since issue, 40ms since last access
	if _, err := sm.Resolve(t.Context(), cookieReq(cookie)); err != nil {
		t.Errorf("session should have been refreshed on access: %v", err)
	}
}

func TestSessionExpiry(t *testing.T) {
	s := newStore(t)
	u := mustUser(t, s, "exp@example.com")
	sm := auth.NewSessionManager(s, time.Millisecond, false)

	cookie, err := sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	if _, err := sm.Resolve(t.Context(), req); err != auth.ErrNoSession {
		t.Errorf("expired session err = %v, want ErrNoSession", err)
	}

	// Expired row must be deleted (revocation on expiry).
	var count int
	if err := s.DB().QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("expired sessions left = %d, want 0", count)
	}
}

func TestRevokeAllForUser(t *testing.T) {
	s := newStore(t)
	u := mustUser(t, s, "multi@example.com")
	sm := auth.NewSessionManager(s, 24*time.Hour, false)

	c1, _ := sm.Issue(t.Context(), u.ID)
	c2, _ := sm.Issue(t.Context(), u.ID)

	if _, err := sm.Resolve(t.Context(), cookieReq(c1)); err != nil {
		t.Fatal("c1 should resolve")
	}
	if _, err := sm.RevokeAllForUser(t.Context(), u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := sm.Resolve(t.Context(), cookieReq(c1)); err != auth.ErrNoSession {
		t.Error("c1 must be revoked")
	}
	if _, err := sm.Resolve(t.Context(), cookieReq(c2)); err != auth.ErrNoSession {
		t.Error("c2 must be revoked")
	}
}

func cookieReq(c *http.Cookie) *http.Request {
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(c)
	return r
}

func TestSecureFlagOnProductionManager(t *testing.T) {
	s := newStore(t)
	u := mustUser(t, s, "prod@example.com")
	sm := auth.NewSessionManager(s, 24*time.Hour, true)
	cookie, err := sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !cookie.Secure {
		t.Error("production manager must set Secure")
	}
}
