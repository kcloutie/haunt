package auth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
)

func TestDevLoginCreatesUserAndSession(t *testing.T) {
	st := newStore(t)
	sm := auth.NewSessionManager(st, time.Hour, false)
	dl := auth.NewDevLogin(st, sm, nil)

	form := url.Values{"email": {"dev@example.com"}, "name": {"Dev User"}}
	req := httptest.NewRequest(http.MethodPost, "/login/dev", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	dl.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != "/" {
		t.Errorf("location = %q, want /", got)
	}

	var session string
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			session = c.Value
		}
	}
	if session == "" {
		t.Fatal("no session cookie issued")
	}

	ctx := context.Background()
	u, err := st.GetUserByEmail(ctx, "dev@example.com")
	if err != nil {
		t.Fatalf("user not created: %v", err)
	}
	if u.Role != "user" {
		t.Errorf("role = %q, want user", u.Role)
	}

	var n int
	if err := st.DB().QueryRow("SELECT COUNT(*) FROM audit_log WHERE action = 'user.dev_login' AND entity_id = ?", u.ID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n == 0 {
		t.Error("dev login was not audited")
	}

	// The issued cookie must resolve to the new user.
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: session})
	got, err := sm.Resolve(ctx, r2)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("resolved user %d, want %d", got.ID, u.ID)
	}
}

func TestDevLoginPromotesConfigAdmin(t *testing.T) {
	st := newStore(t)
	sm := auth.NewSessionManager(st, time.Hour, false)
	dl := auth.NewDevLogin(st, sm, []string{"Admin@Example.com"})

	form := url.Values{"email": {"admin@example.com"}}
	req := httptest.NewRequest(http.MethodPost, "/login/dev", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	dl.ServeHTTP(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", rec.Code)
	}
	u, err := st.GetUserByEmail(context.Background(), "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "admin" {
		t.Errorf("role = %q, want admin (config bootstrap)", u.Role)
	}
}

func TestDevLoginRejectsMissingEmail(t *testing.T) {
	st := newStore(t)
	sm := auth.NewSessionManager(st, time.Hour, false)
	dl := auth.NewDevLogin(st, sm, nil)

	req := httptest.NewRequest(http.MethodPost, "/login/dev", strings.NewReader("name=noemail"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	dl.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
}

func TestDevLoginGETRendersForm(t *testing.T) {
	st := newStore(t)
	sm := auth.NewSessionManager(st, time.Hour, false)
	dl := auth.NewDevLogin(st, sm, nil)

	req := httptest.NewRequest(http.MethodGet, "/login/dev", nil)
	rec := httptest.NewRecorder()
	dl.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, `<form`) || !strings.Contains(body, `name="email"`) {
		t.Error("form not rendered")
	}
}
