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
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// stubProvider stands in for a real OAuth backend.
type stubProvider struct {
	name   string
	claims *auth.Claims
	err    error
}

func (p stubProvider) Name() string { return p.name }

func (p stubProvider) AuthURL(state string) (string, error) {
	return "https://idp.example/authorize?state=" + state, nil
}

func (p stubProvider) Exchange(ctx context.Context, code string) (*auth.Claims, error) {
	if p.err != nil {
		return nil, p.err
	}
	c := *p.claims // copy so tests can assert on the stored value
	return &c, nil
}

func newFlow(t *testing.T, admins []string, providers ...auth.Provider) (*auth.Flow, *store.Store, *auth.SessionManager) {
	t.Helper()
	s := newStore(t)
	sm := auth.NewSessionManager(s, 24*time.Hour, false)
	f := auth.NewFlow(s, sm, []byte("test-secret"), admins)
	for _, p := range providers {
		f.Register(p)
	}
	return f, s, sm
}

func flowMux(f *auth.Flow) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /auth/{provider}/begin", f.Begin)
	mux.HandleFunc("GET /auth/{provider}/callback", f.Callback)
	return mux
}

// noRedirect keeps the test client from following OAuth redirects to hosts
// that do not exist.
var noRedirect = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}}

// runLogin drives begin then callback and returns the callback recorder.
func runLogin(t *testing.T, f *auth.Flow, provider string) *httptest.ResponseRecorder {
	t.Helper()
	srv := httptest.NewServer(flowMux(f))
	t.Cleanup(srv.Close)

	beginResp, err := noRedirect.Get(srv.URL + "/auth/" + provider + "/begin")
	if err != nil {
		t.Fatal(err)
	}
	defer beginResp.Body.Close()
	if beginResp.StatusCode != http.StatusFound {
		t.Fatalf("begin status = %d, want 302", beginResp.StatusCode)
	}
	loc, err := url.Parse(beginResp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := loc.Query().Get("state")
	if state == "" {
		t.Fatal("begin redirect missing state parameter")
	}

	var stateCookie *http.Cookie
	for _, c := range beginResp.Cookies() {
		if c.Name == "haunt_oauth_state" {
			stateCookie = c
		}
	}
	if stateCookie == nil {
		t.Fatal("begin did not set the state cookie")
	}

	req, _ := http.NewRequest("GET", srv.URL+"/auth/"+provider+"/callback?code=the-code&state="+state, nil)
	req.AddCookie(stateCookie)
	// Follow no redirects; we inspect the callback response itself.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	cbResp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return toRecorder(cbResp)
}

func toRecorder(resp *http.Response) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	for k, vs := range resp.Header {
		for _, v := range vs {
			rec.Header().Add(k, v)
		}
	}
	rec.WriteHeader(resp.StatusCode)
	return rec
}

func sessionCookie(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == auth.SessionCookieName && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestFlowLoginCreatesUserAndSession(t *testing.T) {
	claims := &auth.Claims{Provider: "google", Subject: "g-1", Email: "Boss@Example.com", Name: "Boss"}
	f, s, sm := newFlow(t, []string{"boss@example.com"}, stubProvider{"google", claims, nil})

	rec := runLogin(t, f, "google")
	if rec.Code != http.StatusFound {
		t.Fatalf("callback status = %d, want 302 (body: %s)", rec.Code, rec.Body.String())
	}
	if loc := rec.Header().Get("Location"); loc != "/" {
		t.Errorf("redirect = %q, want /", loc)
	}
	sc := sessionCookie(rec)
	if sc == nil {
		t.Fatal("no session cookie issued")
	}

	u, err := s.GetUserByEmail(t.Context(), "boss@example.com")
	if err != nil {
		t.Fatalf("user not created: %v", err)
	}
	if u.Name != "Boss" {
		t.Errorf("Name = %q, want Boss", u.Name)
	}
	if u.Role != "admin" {
		t.Errorf("Role = %q, want admin (config bootstrap)", u.Role)
	}

	// Identity is linked: resolving the subject finds the same user.
	v, err := s.GetUserByProviderSubject(t.Context(), "google", "g-1")
	if err != nil || v.ID != u.ID {
		t.Errorf("identity link = %v, %v; want user %d", v, err, u.ID)
	}

	// The issued cookie resolves to that user.
	req := httptest.NewRequest("GET", "/", nil)
	req.AddCookie(sc)
	got, err := sm.Resolve(t.Context(), req)
	if err != nil || got.ID != u.ID {
		t.Errorf("session resolve = %v, %v; want user %d", got, err, u.ID)
	}
}

func TestFlowSecondLoginReusesUser(t *testing.T) {
	claims := &auth.Claims{Provider: "google", Subject: "g-2", Email: "two@example.com"}
	f, s, _ := newFlow(t, nil, stubProvider{"google", claims, nil})

	runLogin(t, f, "google")
	rec := runLogin(t, f, "google")
	if sessionCookie(rec) == nil {
		t.Fatal("second login issued no session")
	}
	users, err := s.ListUsers(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 {
		t.Errorf("users after two logins = %d, want 1", len(users))
	}
}

// TestFlowLoginPreservesEditedName: a re-login must not overwrite a display
// name edited on the profile page or by an admin. The provider name is used
// only when the account is first created.
func TestFlowLoginPreservesEditedName(t *testing.T) {
	claims := &auth.Claims{Provider: "google", Subject: "g-9", Email: "edit@example.com", Name: "Initial Provider Name"}
	f, s, _ := newFlow(t, nil, stubProvider{"google", claims, nil})

	runLogin(t, f, "google")
	u, err := s.GetUserByEmail(t.Context(), "edit@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "Initial Provider Name" {
		t.Fatalf("Name = %q, want the provider name at signup", u.Name)
	}

	if err := s.SetUserName(t.Context(), u.ID, "Chosen Name"); err != nil {
		t.Fatal(err)
	}

	claims.Name = "Provider Renamed"
	if rec := runLogin(t, f, "google"); sessionCookie(rec) == nil {
		t.Fatal("second login issued no session")
	}
	u, err = s.GetUser(t.Context(), u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "Chosen Name" {
		t.Errorf("Name after re-login = %q, want Chosen Name", u.Name)
	}
}

// TestFlowSignupNormalizesProviderName: a provider name is normalized at
// first signup (trimmed; over-cap dropped so the email fallback renders),
// matching the rules the profile edit enforces.
func TestFlowSignupNormalizesProviderName(t *testing.T) {
	long := strings.Repeat("é", domain.MaxNameLen+1)
	f, s, _ := newFlow(t, nil,
		stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-10", Email: "pad@example.com", Name: "  Padded  "}, nil},
		stubProvider{"github", &auth.Claims{Provider: "github", Subject: "gh-10", Email: "long@example.com", Name: long}, nil},
	)

	runLogin(t, f, "google")
	u, err := s.GetUserByEmail(t.Context(), "pad@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "Padded" {
		t.Errorf("signup name = %q, want trimmed Padded", u.Name)
	}

	runLogin(t, f, "github")
	u, err = s.GetUserByEmail(t.Context(), "long@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Name != "" {
		t.Errorf("over-cap signup name = %q, want dropped to empty", u.Name)
	}
}

func TestFlowLinksIdentityToExistingEmail(t *testing.T) {
	f, s, _ := newFlow(t, nil)
	// Pre-existing local user (e.g. created by an earlier github login).
	existing, err := s.CreateUser(t.Context(), "link@example.com", "Link", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	f.Register(stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-3", Email: "link@example.com"}, nil})

	rec := runLogin(t, f, "google")
	if sessionCookie(rec) == nil {
		t.Fatal("no session issued for linked login")
	}
	v, err := s.GetUserByProviderSubject(t.Context(), "google", "g-3")
	if err != nil || v.ID != existing.ID {
		t.Errorf("linked user = %v, %v; want existing id %d", v, err, existing.ID)
	}
	users, _ := s.ListUsers(t.Context())
	if len(users) != 1 {
		t.Errorf("users = %d, want 1 (email match must not create a duplicate)", len(users))
	}
}

func TestFlowStateMismatchRejected(t *testing.T) {
	f, _, _ := newFlow(t, nil, stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-4", Email: "x@example.com"}, nil})
	srv := httptest.NewServer(flowMux(f))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/auth/google/callback?code=c&state=forged")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Errorf("forged state status = %d, want 400", resp.StatusCode)
	}
}

func TestFlowDisabledAccountRejected(t *testing.T) {
	f, s, _ := newFlow(t, nil)
	u, err := s.CreateUser(t.Context(), "gone@example.com", "Gone", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LinkIdentity(t.Context(), "google", "g-5", u.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetUserDisabled(t.Context(), u.ID, true); err != nil {
		t.Fatal(err)
	}
	f.Register(stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-5", Email: "gone@example.com"}, nil})

	rec := runLogin(t, f, "google")
	if rec.Code != http.StatusForbidden {
		t.Errorf("disabled login status = %d, want 403", rec.Code)
	}
	if sessionCookie(rec) != nil {
		t.Error("disabled account must not receive a session")
	}
}

func TestFlowUnknownProvider(t *testing.T) {
	f, _, _ := newFlow(t, nil)
	srv := httptest.NewServer(flowMux(f))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/auth/nope/begin")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown provider status = %d, want 404", resp.StatusCode)
	}
}

func TestFlowOpenRedirectGuard(t *testing.T) {
	f, _, _ := newFlow(t, nil, stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-6", Email: "r@example.com"}, nil})
	srv := httptest.NewServer(flowMux(f))
	defer srv.Close()

	// Drive begin to obtain a valid state + cookie, then callback with an
	// absolute next URL; the redirect must stay site-relative.
	beginResp, err := noRedirect.Get(srv.URL + "/auth/google/begin")
	if err != nil {
		t.Fatal(err)
	}
	defer beginResp.Body.Close()
	loc, _ := url.Parse(beginResp.Header.Get("Location"))
	state := loc.Query().Get("state")

	var stateCookie *http.Cookie
	for _, c := range beginResp.Cookies() {
		if strings.HasPrefix(c.Name, "haunt_oauth") {
			stateCookie = c
		}
	}
	req, _ := http.NewRequest("GET", srv.URL+"/auth/google/callback?code=c&state="+state+"&next=https://evil.example", nil)
	req.AddCookie(stateCookie)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/" {
		t.Errorf("next=https://evil.example redirected to %q, want /", got)
	}
}

func TestFlowNextCookieSurvivesRoundTrip(t *testing.T) {
	f, _, _ := newFlow(t, nil, stubProvider{"google", &auth.Claims{Provider: "google", Subject: "g-7", Email: "n@example.com"}, nil})
	srv := httptest.NewServer(flowMux(f))
	defer srv.Close()

	beginResp, err := noRedirect.Get(srv.URL + "/auth/google/begin?next=/reservations")
	if err != nil {
		t.Fatal(err)
	}
	defer beginResp.Body.Close()
	loc, _ := url.Parse(beginResp.Header.Get("Location"))
	state := loc.Query().Get("state")

	req, _ := http.NewRequest("GET", srv.URL+"/auth/google/callback?code=c&state="+state, nil)
	for _, c := range beginResp.Cookies() {
		req.AddCookie(c)
	}
	resp, err := noRedirect.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if got := resp.Header.Get("Location"); got != "/reservations" {
		t.Errorf("redirect = %q, want /reservations", got)
	}
}
