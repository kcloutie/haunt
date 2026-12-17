package web_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/httpapi"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

const csrfValue = "test-csrf-token"

type testEnv struct {
	srv *httptest.Server
	st  *store.Store
	svc *service.ReservationService
	sm  *auth.SessionManager
}

func newEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	cfg := &config.Config{TZName: "UTC", SessionTTL: time.Hour}
	sm := auth.NewSessionManager(st, cfg.SessionTTL, false)
	flow := auth.NewFlow(st, sm, []byte("web-test-secret"), nil)
	flow.Register(auth.NewGitHub("cid", "csecret", "http://localhost/auth/github/callback"))
	svc := service.NewReservations(st, cfg.Location(), nil)

	deps := httpapi.Deps{Cfg: cfg, Sessions: sm, Flow: flow, Reservations: svc, Store: st}
	srv := httptest.NewServer(httpapi.NewRouter(deps))
	t.Cleanup(srv.Close)
	return &testEnv{srv: srv, st: st, svc: svc, sm: sm}
}

// noRedirect never follows redirects so tests can assert on Location headers.
var noRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

// loginAs reuses (or creates) a user and returns a client carrying both the
// session cookie and a fixed CSRF double-submit cookie.
func (e *testEnv) loginAs(t *testing.T, email, role string) *http.Client {
	t.Helper()
	u, err := e.st.GetUserByEmail(t.Context(), email)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetUserByEmail(%s): %v", email, err)
	}
	if u == nil {
		u, err = e.st.CreateUser(t.Context(), email, "Test "+email, "", role)
		if err != nil {
			t.Fatalf("CreateUser(%s): %v", email, err)
		}
	}
	cookie, err := e.sm.Issue(t.Context(), u.ID)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	uu, err := url.Parse(e.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	jar.SetCookies(uu, []*http.Cookie{cookie, {Name: auth.CSRFCookieName, Value: csrfValue, Path: "/"}})
	return &http.Client{Jar: jar, CheckRedirect: noRedirect}
}

func (e *testEnv) get(t *testing.T, c *http.Client, path string, hx bool) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// postForm submits urlencoded form values (plus the CSRF field when absent)
// and returns the response and body.
func (e *testEnv) postForm(t *testing.T, c *http.Client, path string, hx bool, values map[string]string) (*http.Response, string) {
	t.Helper()
	form := make(url.Values, len(values)+1)
	for k, v := range values {
		form.Set(k, v)
	}
	if form.Get(auth.CSRFFormField) == "" {
		form.Set(auth.CSRFFormField, csrfValue)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+path,
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if hx {
		req.Header.Set("HX-Request", "true")
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, string(body)
}

// createReservation books a range through the service and returns its id.
func (e *testEnv) createReservation(t *testing.T, userID int64, start, end string) int64 {
	t.Helper()
	res, err := e.svc.CreateRequest(t.Context(), userID, domain.DateRange{Start: start, End: end}, "note "+start)
	if err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	return res.ID
}

func (e *testEnv) userID(t *testing.T, email string) int64 {
	t.Helper()
	u, err := e.st.GetUserByEmail(t.Context(), email)
	if err != nil {
		t.Fatalf("GetUserByEmail(%s): %v", email, err)
	}
	return u.ID
}

// userIDOrMake logs in (creating the user as a side effect) and returns its id.
func (e *testEnv) userIDOrMake(t *testing.T, email string) int64 {
	t.Helper()
	e.loginAs(t, email, "user")
	return e.userID(t, email)
}

func TestAnonymousHomeRedirectsToLogin(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.get(t, &http.Client{CheckRedirect: noRedirect}, "/", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Errorf("Location = %q, want /login?next=...", loc)
	}
}

func TestLoginPageIsPublic(t *testing.T) {
	e := newEnv(t)
	resp, body := e.get(t, http.DefaultClient, "/login", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Sign in with GitHub") {
		t.Errorf("login page missing provider button:\n%s", body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
}

func TestHomeRendersCalendarAndVisibleList(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")
	e.createReservation(t, e.userIDOrMake(t, "alice@example.com"), "2027-06-10", "2027-06-12")

	resp, body := e.get(t, alice, "/?month=2027-06", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{"<!doctype html>", "June 2027", "cal-grid", "badge pending", "2027-06-10"} {
		if !strings.Contains(body, want) {
			t.Errorf("home page missing %q", want)
		}
	}
	if n := strings.Count(body, `class="cal-month"`); n != 1 {
		t.Errorf("home page renders %d calendar months, want exactly 1", n)
	}
	// The success fragment retargets here (HX-Retarget: #home-content), so the
	// full page must always carry that anchor.
	if !strings.Contains(body, `id="home-content"`) {
		t.Error("home page missing the #home-content htmx retarget anchor")
	}
}

func TestHomeFlashFromQuery(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.get(t, alice, "/?msg=requested", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Request sent.") || !strings.Contains(body, `class="alert success"`) {
		t.Errorf("known msg should render a success flash:\n%s", body)
	}

	resp, body = e.get(t, alice, "/?msg=not-a-real-msg", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(body, `class="alert`) {
		t.Errorf("unknown msg must not render a flash:\n%s", body)
	}
}

func TestHomeHXRequestReturnsFragment(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.get(t, alice, "/", true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Errorf("HX response should be a fragment, got full page")
	}
	if !strings.Contains(body, "cal-grid") {
		t.Errorf("fragment missing calendar grid:\n%s", body)
	}
}

func TestRequestFormValidationFeedback(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-06-12", "end": "2027-06-10",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Errorf("HX validation response should be a fragment")
	}
	if !strings.Contains(body, "Could not submit your request") {
		t.Errorf("fragment missing error banner:\n%s", body)
	}
	if !strings.Contains(body, `name="start" value="2027-06-12"`) {
		t.Errorf("fragment should keep the submitted start date")
	}
}

func TestRequestCreateSuccess(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, _ := e.postForm(t, alice, "/request", false, map[string]string{
		"start": "2027-06-10", "end": "2027-06-12", "note": "summer trip",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/?msg=requested" {
		t.Errorf("Location = %q, want /?msg=requested", loc)
	}

	resp, body := e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-07-01", "end": "2027-07-03",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("HX-Retarget"); got != "#home-content" {
		t.Errorf("HX-Retarget = %q, want #home-content", got)
	}
	if got := resp.Header.Get("HX-Reswap"); got != "innerHTML" {
		t.Errorf("HX-Reswap = %q, want innerHTML", got)
	}
	if !strings.Contains(body, "Request sent.") || !strings.Contains(body, `class="cal-grid"`) {
		t.Errorf("HX success should re-render the calendar with a flash:\n%s", body)
	}
	if strings.Contains(body, "<!doctype html>") {
		t.Errorf("HX success should render a fragment, not a full page")
	}

	visible, err := e.svc.ListVisible(context.Background(), aliceID)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible) != 2 {
		t.Fatalf("visible reservations = %d, want 2", len(visible))
	}
	for _, rv := range visible {
		if rv.Status != domain.StatusPending {
			t.Errorf("reservation %d status = %s, want pending", rv.ID, rv.Status)
		}
	}
}

func TestRequestRequiresCSRF(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.srv.URL+"/request",
		strings.NewReader("start=2027-06-10&end=2027-06-12"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := alice.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", resp.StatusCode)
	}
}

func TestMineShowsOnlyOwnRows(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	alice := e.loginAs(t, "alice@example.com", "user")
	bob := e.loginAs(t, "bob@example.com", "user")
	e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")

	_, body := e.get(t, bob, "/mine", false)
	if strings.Contains(body, "2027-06-10") {
		t.Errorf("/mine leaked another user's reservation:\n%s", body)
	}
	if !strings.Contains(body, "no reservations yet") {
		t.Errorf("/mine should show the empty state for bob:\n%s", body)
	}

	_, body = e.get(t, alice, "/mine", false)
	if !strings.Contains(body, "2027-06-10") || !strings.Contains(body, "Cancel</button>") {
		t.Errorf("/mine missing alice's row or cancel button:\n%s", body)
	}
}

func TestMineCancelThenDelete(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	alice := e.loginAs(t, "alice@example.com", "user")
	id := e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")
	idStr := strconv.FormatInt(id, 10)

	resp, _ := e.postForm(t, alice, "/reservations/"+idStr+"/cancel", false, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("cancel status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/mine?msg=cancelled" {
		t.Errorf("Location = %q", loc)
	}

	resp, body := e.get(t, alice, "/mine?msg=cancelled", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Reservation cancelled.") || !strings.Contains(body, "badge cancelled") {
		t.Errorf("missing flash or cancelled badge:\n%s", body)
	}

	resp, _ = e.postForm(t, alice, "/reservations/"+idStr+"/delete", false, nil)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("delete status = %d, want 303", resp.StatusCode)
	}
	_, body = e.get(t, alice, "/mine", false)
	if strings.Contains(body, "2027-06-10") {
		t.Errorf("deleted reservation still listed:\n%s", body)
	}
}

func TestCancelForeignReservationRejected(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	bob := e.loginAs(t, "bob@example.com", "user")
	id := e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")

	resp, body := e.postForm(t, bob, "/reservations/"+strconv.FormatInt(id, 10)+"/cancel", false, nil)
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(body, "only change your own") {
		t.Errorf("missing owner error banner:\n%s", body)
	}
}

func TestStaticAssetsServed(t *testing.T) {
	e := newEnv(t)
	resp, body := e.get(t, http.DefaultClient, "/static/app.css", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "text/css") {
		t.Errorf("Content-Type = %q", ct)
	}
	if !strings.Contains(body, ".cal-grid") {
		t.Errorf("stylesheet body missing expected rules")
	}

	resp, _ = e.get(t, http.DefaultClient, "/static/htmx.min.js", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("htmx status = %d, want 200", resp.StatusCode)
	}
}
