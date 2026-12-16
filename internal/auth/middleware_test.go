package auth_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
)

func TestRequireAuthRedirectsAnonymous(t *testing.T) {
	s := newStore(t)
	sm := auth.NewSessionManager(s, time.Hour, false)

	mux := http.NewServeMux()
	mux.Handle("GET /secret", auth.RequireAuth(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth.UserFrom(r.Context()) == nil {
			t.Error("handler ran without a user in context")
		}
		w.WriteHeader(http.StatusOK)
	})))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/secret?x=1", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("anonymous status = %d, want 303", rec.Code)
	}
	want := "/login?next=%2Fsecret%3Fx%3D1"
	if loc := rec.Header().Get("Location"); loc != want {
		t.Errorf("redirect = %q, want %s", loc, want)
	}

	u := mustUser(t, s, "mw@example.com")
	cookie, err := sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/secret", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("authenticated status = %d, want 200", rec.Code)
	}
}

func TestRequireAuthAPIReturns401(t *testing.T) {
	s := newStore(t)
	sm := auth.NewSessionManager(s, time.Hour, false)

	mux := http.NewServeMux()
	mux.Handle("GET /api/reservations", auth.RequireAuth(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/reservations", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous API status = %d, want 401", rec.Code)
	}
}

func TestRequireAdmin(t *testing.T) {
	s := newStore(t)
	sm := auth.NewSessionManager(s, time.Hour, false)

	mux := http.NewServeMux()
	mux.Handle("GET /admin", auth.RequireAdmin(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	// Anonymous: redirect.
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/admin", nil))
	if rec.Code != http.StatusSeeOther {
		t.Errorf("anonymous status = %d, want 303", rec.Code)
	}

	// Signed-in non-admin: 403.
	plain := mustUser(t, s, "pleb@example.com")
	cookie, _ := sm.Issue(t.Context(), plain.ID)
	req := httptest.NewRequest("GET", "/admin", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("non-admin status = %d, want 403", rec.Code)
	}

	// Admin: allowed.
	boss, err := s.CreateUser(t.Context(), "boss@example.com", "Boss", "", "admin")
	if err != nil {
		t.Fatal(err)
	}
	cookie, _ = sm.Issue(t.Context(), boss.ID)
	req = httptest.NewRequest("GET", "/admin", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("admin status = %d, want 200", rec.Code)
	}
}

func TestOptionalAuthAttachesUser(t *testing.T) {
	s := newStore(t)
	sm := auth.NewSessionManager(s, time.Hour, false)
	u := mustUser(t, s, "opt@example.com")

	var seen *string
	handler := auth.OptionalAuth(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := auth.UserFrom(r.Context()); got != nil {
			name := got.Email
			seen = &name
		}
		w.WriteHeader(http.StatusOK)
	}))

	// Anonymous passes through with no user.
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Code != http.StatusOK || seen != nil {
		t.Errorf("anonymous pass-through: status %d, user attached = %v", rec.Code, seen != nil)
	}

	cookie, _ := sm.Issue(t.Context(), u.ID)
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(cookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if seen == nil || *seen != "opt@example.com" {
		t.Errorf("authenticated pass-through attached %v", seen)
	}
}
