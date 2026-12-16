package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/httpapi"
	"github.com/kcloutier/haunt/internal/store"
)

func authDeps(t *testing.T) (httpapi.Deps, *store.Store) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	sm := auth.NewSessionManager(st, time.Hour, false)
	flow := auth.NewFlow(st, sm, []byte("integration-test-secret"), nil)
	flow.Register(auth.NewGitHub("cid", "csecret", "http://localhost:9/auth/github/callback"))
	return httpapi.Deps{Cfg: testConfig(t), Sessions: sm, Flow: flow}, st
}

func TestAuthBeginRedirectsAndSetsStateCookie(t *testing.T) {
	deps, _ := authDeps(t)
	srv := httptest.NewServer(httpapi.NewRouter(deps))
	defer srv.Close()

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Get(srv.URL + "/auth/github/begin?next=/reservations")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	loc := resp.Header.Get("Location")
	if !strings.HasPrefix(loc, "https://github.com/login/oauth/authorize?") {
		t.Errorf("Location = %q", loc)
	}
	var state, next bool
	for _, c := range resp.Cookies() {
		switch c.Name {
		case "haunt_oauth_state":
			state = true
		case "haunt_next":
			next = c.Value == "%2Freservations"
		}
	}
	if !state {
		t.Error("state cookie not set")
	}
	if !next {
		t.Error("next cookie not set to /reservations")
	}
}

func TestAuthUnknownProvider404(t *testing.T) {
	deps, _ := authDeps(t)
	srv := httptest.NewServer(httpapi.NewRouter(deps))
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL + "/auth/gitlab/begin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("status = %d, want 404", resp.StatusCode)
	}
}

func TestLogoutRevokesSession(t *testing.T) {
	deps, st := authDeps(t)
	ctx := context.Background()

	u, err := st.CreateUser(ctx, "who@example.com", "Who", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	cookie, err := deps.Sessions.Issue(ctx, u.ID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}

	srv := httptest.NewServer(httpapi.NewRouter(deps))
	defer srv.Close()

	// Unsafe methods require the CSRF pair; obtain it from a safe request.
	getResp, err := srv.Client().Get(srv.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var csrf string
	for _, c := range getResp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			csrf = c.Value
		}
	}
	if csrf == "" {
		t.Fatal("no csrf cookie issued")
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/logout", nil)
	req.AddCookie(cookie)
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: csrf})
	req.Header.Set(auth.CSRFHeader, csrf)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}

	// The revoked cookie must no longer resolve.
	req2, _ := http.NewRequest(http.MethodGet, srv.URL+"/healthz", nil)
	req2.AddCookie(cookie)
	if _, err := deps.Sessions.Resolve(ctx, req2); err == nil {
		t.Error("session still resolves after logout")
	}
}
