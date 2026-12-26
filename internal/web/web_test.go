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
	return newEnvWith(t, auth.NewGitHub("cid", "csecret", "http://localhost/auth/github/callback"))
}

// newEnvWith builds a router whose login flow registers exactly the given
// providers, so tests can assert which buttons appear.
func newEnvWith(t *testing.T, providers ...auth.Provider) *testEnv {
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
	for _, p := range providers {
		flow.Register(p)
	}
	svc := service.NewReservations(st, cfg.Location(), nil, cfg.PublicURL)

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

// curRulesAck returns the current house-rules version so tests can acknowledge it.
func (e *testEnv) curRulesAck(t *testing.T) int64 {
	t.Helper()
	r, err := e.svc.Rules(t.Context())
	if err != nil {
		t.Fatalf("Rules: %v", err)
	}
	return r.Version
}

// createReservation books a range through the service and returns its id.
func (e *testEnv) createReservation(t *testing.T, userID int64, start, end string) int64 {
	t.Helper()
	res, err := e.svc.CreateRequest(t.Context(), userID, domain.DateRange{Start: start, End: end},
		"note "+start, e.curRulesAck(t))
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
	if strings.Contains(body, "Sign in with Facebook") {
		t.Errorf("login page shows an unconfigured provider button:\n%s", body)
	}
	if csp := resp.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "script-src 'self'") {
		t.Errorf("CSP = %q", csp)
	}
}

func TestLoginPageShowsConfiguredFacebookButton(t *testing.T) {
	e := newEnvWith(t, auth.NewFacebook("cid", "csecret", "http://localhost/auth/facebook/callback"))
	resp, body := e.get(t, http.DefaultClient, "/login", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Sign in with Facebook") {
		t.Errorf("login page missing facebook button:\n%s", body)
	}
	if !strings.Contains(body, `/auth/facebook/begin`) {
		t.Errorf("login page facebook button does not link to the begin route:\n%s", body)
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
	for _, want := range []string{"<!doctype html>", "June 2027", "cal-grid", "badge pending", "2027-06-10",
		`id="start_date"`, `id="end_date"`, "date-row", "conflict-warning"} {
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

// conflictAttr extracts the data-conflicts attribute (the advisory overlap
// JSON embedded on #request-form) from a rendered page or fragment.
func conflictAttr(t *testing.T, body string) string {
	t.Helper()
	const key = `data-conflicts="`
	i := strings.Index(body, key)
	if i < 0 {
		t.Fatal("body lacks data-conflicts attribute")
	}
	rest := body[i+len(key):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		t.Fatal("data-conflicts attribute unterminated")
	}
	return rest[:j]
}

// TestHomeEmbedsConflictData checks the advisory overlap list: every visible
// non-terminal reservation is embedded as JSON on the form (a submittable
// range may start on any future day, so there is no bounded window), and an
// empty booking list embeds "[]". Notes and cancelled rows stay out.
func TestHomeEmbedsConflictData(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.get(t, alice, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if got := conflictAttr(t, body); got != "[]" {
		t.Errorf("empty booking list: data-conflicts = %q, want []", got)
	}

	graceID := e.userIDOrMake(t, "grace@example.com")

	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	near := day(3)
	e.createReservation(t, graceID, near, day(5))
	far := day(200)
	e.createReservation(t, graceID, far, day(201))
	gone := e.createReservation(t, graceID, day(10), day(11))
	if _, err := e.svc.Cancel(t.Context(), graceID, gone); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	resp, body = e.get(t, alice, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	attr := conflictAttr(t, body)
	for _, want := range []string{"Test grace@example.com", near, far, "pending"} {
		if !strings.Contains(attr, want) {
			t.Errorf("conflict JSON missing %q:\n%s", want, attr)
		}
	}
	for _, notWant := range []string{"note ", day(10)} {
		if strings.Contains(attr, notWant) {
			t.Errorf("conflict JSON leaks %q:\n%s", notWant, attr)
		}
	}
}

// TestAdminConflictDataExcludesTerminal checks admins, whose visible list
// includes every terminal row, still get only pending/approved rows in the
// advisory clash list: a cancelled or rejected stay can never clash.
func TestAdminConflictDataExcludesTerminal(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "fadmin@example.com", "admin")
	adminID := e.userIDOrMake(t, "fadmin@example.com")
	graceID := e.userIDOrMake(t, "grace@example.com")

	day := func(n int) string { return time.Now().UTC().AddDate(0, 0, n).Format("2006-01-02") }
	kept := e.createReservation(t, graceID, day(3), day(5))
	if _, err := e.svc.Approve(t.Context(), adminID, kept, false); err != nil {
		t.Fatalf("Approve: %v", err)
	}
	gone := e.createReservation(t, graceID, day(10), day(11))
	if _, err := e.svc.Cancel(t.Context(), graceID, gone); err != nil {
		t.Fatalf("Cancel: %v", err)
	}

	resp, body := e.get(t, admin, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	attr := conflictAttr(t, body)
	if !strings.Contains(attr, day(3)) || !strings.Contains(attr, "approved") {
		t.Errorf("conflict JSON missing the approved row:\n%s", attr)
	}
	if strings.Contains(attr, day(10)) || strings.Contains(attr, "cancelled") {
		t.Errorf("conflict JSON leaks the cancelled row:\n%s", attr)
	}
}

// TestRequestFailureFragmentCarriesConflictData checks the htmx 422 fragment
// keeps the conflict JSON so the warning survives an in-place form swap.
func TestRequestFailureFragmentCarriesConflictData(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")
	graceID := e.userIDOrMake(t, "grace@example.com")

	near := time.Now().UTC().AddDate(0, 0, 3).Format("2006-01-02")
	e.createReservation(t, graceID, near, time.Now().UTC().AddDate(0, 0, 5).Format("2006-01-02"))

	resp, body := e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-06-12", "end": "2027-06-10",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	attr := conflictAttr(t, body)
	if !strings.Contains(attr, "Test grace@example.com") || !strings.Contains(attr, near) {
		t.Errorf("422 fragment conflict JSON missing the visible reservation:\n%s", attr)
	}
}

func TestRequestCreateSuccess(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, _ := e.postForm(t, alice, "/request", false, map[string]string{
		"start": "2027-06-10", "end": "2027-06-12", "note": "summer trip",
		"rules_version": itoa(e.curRulesAck(t)), "accept": "on",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/?msg=requested" {
		t.Errorf("Location = %q, want /?msg=requested", loc)
	}

	resp, body := e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-07-01", "end": "2027-07-03",
		"rules_version": itoa(e.curRulesAck(t)), "accept": "on",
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

// TestAdminDeleteOthersTerminalRow checks the admin delete flow on /: terminal
// foreign rows carry a delete button, the first POST renders a server-side
// confirmation dialog (409), and only the confirm=1 resubmit erases the row.
func TestAdminDeleteOthersTerminalRow(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "gadmin@example.com", "admin")
	adminID := e.userIDOrMake(t, "gadmin@example.com")
	aliceID := e.userIDOrMake(t, "alice@example.com")

	id := e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")
	if _, err := e.svc.Reject(t.Context(), adminID, id, "double booked"); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	idStr := strconv.FormatInt(id, 10)

	resp, body := e.get(t, admin, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("home status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `action="/reservations/`+idStr+`/delete"`) || !strings.Contains(body, "Delete</button>") {
		t.Errorf("admin home missing the delete button:\n%s", body)
	}

	resp, body = e.postForm(t, admin, "/reservations/"+idStr+"/delete", false, nil)
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("first delete status = %d, want 409", resp.StatusCode)
	}
	if !strings.Contains(body, "Delete this reservation?") || !strings.Contains(body, "Test alice@example.com") {
		t.Errorf("missing confirmation dialog or owner name:\n%s", body)
	}

	resp, _ = e.postForm(t, admin, "/reservations/"+idStr+"/delete", false, map[string]string{"confirm": "1"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("confirmed delete status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/?msg=deleted" {
		t.Errorf("Location = %q, want /?msg=deleted", loc)
	}

	_, body = e.get(t, admin, "/", false)
	if strings.Contains(body, "2027-06-10") {
		t.Errorf("deleted reservation still listed:\n%s", body)
	}
}

// TestAdminDeleteGuards checks who may not delete: non-admins cannot reach the
// dialog or erase a foreign row (invisible rows report "no longer exists"),
// and admins cannot delete live (pending/approved) rows.
func TestAdminDeleteGuards(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "gadmin@example.com", "admin")
	adminID := e.userIDOrMake(t, "gadmin@example.com")
	aliceID := e.userIDOrMake(t, "alice@example.com")
	bob := e.loginAs(t, "bob@example.com", "user")

	terminal := e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")
	if _, err := e.svc.Reject(t.Context(), adminID, terminal, "double booked"); err != nil {
		t.Fatalf("Reject: %v", err)
	}
	live := e.createReservation(t, aliceID, "2027-07-10", "2027-07-12")

	resp, body := e.postForm(t, bob, "/reservations/"+itoa(terminal)+"/delete", false, map[string]string{"confirm": "1"})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "no longer exists") {
		t.Fatalf("non-admin delete = %d:\n%s", resp.StatusCode, body)
	}

	resp, body = e.postForm(t, admin, "/reservations/"+itoa(live)+"/delete", false, map[string]string{"confirm": "1"})
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, "can no longer be deleted") {
		t.Fatalf("admin live-row delete = %d:\n%s", resp.StatusCode, body)
	}

	if _, err := e.svc.Get(t.Context(), adminID, terminal); err != nil {
		t.Errorf("terminal row deleted by non-admin: %v", err)
	}
	if _, err := e.svc.Get(t.Context(), adminID, live); err != nil {
		t.Errorf("live row deleted by admin: %v", err)
	}

	if _, body := e.get(t, bob, "/", false); strings.Contains(body, "Delete</button>") {
		t.Errorf("non-admin home must not offer delete buttons:\n%s", body)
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

	resp, _ = e.get(t, http.DefaultClient, "/static/favicon.png", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("favicon status = %d, want 200", resp.StatusCode)
	}
	if ct := resp.Header.Get("Content-Type"); !strings.HasPrefix(ct, "image/png") {
		t.Errorf("favicon Content-Type = %q", ct)
	}

	resp, _ = e.get(t, &http.Client{CheckRedirect: noRedirect}, "/favicon.ico", false)
	if resp.StatusCode != http.StatusMovedPermanently {
		t.Fatalf("favicon.ico status = %d, want 301", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/static/favicon.png" {
		t.Errorf("favicon.ico Location = %q", loc)
	}
}

func TestHomeShowsHouseRulesAndAck(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.get(t, alice, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	for _, want := range []string{"House rules", "Check-in is 3pm", `name="rules_version"`, `type="checkbox"`} {
		if !strings.Contains(body, want) {
			t.Errorf("home page missing %q", want)
		}
	}
	if !strings.Contains(body, `name="rules_version" value="`+itoa(e.curRulesAck(t))+`"`) {
		t.Errorf("hidden rules_version should carry the current version:\n%s", body)
	}
}

func TestRequestRejectsMissingAck(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-06-10", "end": "2027-06-12",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(body, "house rules must be accepted") {
		t.Errorf("missing ack error banner:\n%s", body)
	}

	// Checked box but a stale version must fail too, with the stale message.
	resp, body = e.postForm(t, alice, "/request", true, map[string]string{
		"start": "2027-06-10", "end": "2027-06-12",
		"rules_version": "99", "accept": "on",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("stale ack status = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(body, "house rules changed") {
		t.Errorf("missing stale error banner:\n%s", body)
	}
}

func TestRulesPage(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, body := e.get(t, alice, "/rules", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "House rules") || !strings.Contains(body, "Check-in is 3pm") {
		t.Errorf("rules page missing heading or body:\n%s", body)
	}
	if strings.Contains(body, "/admin/rules") {
		t.Errorf("non-admin should not see the edit link:\n%s", body)
	}

	admin := e.loginAs(t, "admin@example.com", "admin")
	_, body = e.get(t, admin, "/rules", false)
	if !strings.Contains(body, "/admin/rules") {
		t.Errorf("admin should see the edit link:\n%s", body)
	}
}

// Rules are admin-authored but guest-visible, so the page must render the
// supported Markdown subset and neutralize anything else.
func TestRulesPageRendersMarkdown(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "admin@example.com", "admin")

	resp, _ := e.postForm(t, admin, "/admin/rules", false, map[string]string{
		"body": "## Check-in\n\n**Quiet** after 10pm.\n\n- Bring kindling\n- Park in the driveway\n\n<script>alert(1)</script>",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update status = %d, want 303", resp.StatusCode)
	}

	alice := e.loginAs(t, "alice@example.com", "user")
	_, body := e.get(t, alice, "/rules", false)
	for _, want := range []string{"<h2>Check-in</h2>", "<strong>Quiet</strong>", "<ul>", "<li>Bring kindling</li>", "&lt;script&gt;alert(1)&lt;/script&gt;"} {
		if !strings.Contains(body, want) {
			t.Errorf("rules page missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<script>alert(1)</script>") {
		t.Errorf("rules page rendered live script markup:\n%s", body)
	}

	// The request-form preview card renders the same safe HTML.
	_, body = e.get(t, alice, "/", false)
	if !strings.Contains(body, "<h2>Check-in</h2>") || strings.Contains(body, "<script>alert(1)</script>") {
		t.Errorf("preview card should render markdown without live script markup:\n%s", body)
	}

	// The edit form keeps the raw source so admins can revise it.
	_, body = e.get(t, admin, "/admin/rules", false)
	if !strings.Contains(body, "## Check-in") {
		t.Errorf("edit form should show raw source:\n%s", body)
	}
}

func TestAdminRulesEdit(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "admin@example.com", "admin")

	resp, body := e.get(t, admin, "/admin/rules", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Check-in is 3pm") || !strings.Contains(body, `name="body"`) {
		t.Errorf("edit page missing current body or textarea:\n%s", body)
	}

	resp, _ = e.postForm(t, admin, "/admin/rules", false, map[string]string{
		"body": "No smoking anywhere. Quiet hours after 10pm.",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("update status = %d, want 303", resp.StatusCode)
	}
	r, err := e.svc.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != 2 || !strings.Contains(r.Body, "Quiet hours after 10pm") {
		t.Errorf("rules after update = %+v, want version 2 with new body", r)
	}

	// Empty body is rejected and keeps the old text.
	resp, body = e.postForm(t, admin, "/admin/rules", false, map[string]string{"body": "   "})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("empty update status = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(body, "cannot be empty") {
		t.Errorf("missing empty-body error:\n%s", body)
	}
	r, err = e.svc.Rules(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if r.Version != 2 || !strings.Contains(r.Body, "Quiet hours") {
		t.Errorf("rejected update must not change rules: %+v", r)
	}
}

func TestAdminRulesRejectsNonAdmin(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")

	resp, _ := e.get(t, alice, "/admin/rules", false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("GET status = %d, want 403", resp.StatusCode)
	}
	resp, _ = e.postForm(t, alice, "/admin/rules", false, map[string]string{"body": "x"})
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST status = %d, want 403", resp.StatusCode)
	}
}

func TestAdminQueueFlagsStaleAgreement(t *testing.T) {
	e := newEnv(t)
	aliceID := e.userIDOrMake(t, "alice@example.com")
	admin := e.loginAs(t, "admin@example.com", "admin")

	e.createReservation(t, aliceID, "2027-06-10", "2027-06-12") // acked the current version

	if _, err := e.st.UpdateRules(t.Context(), "Quiet hours moved to 9pm."); err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}

	resp, body := e.get(t, admin, "/admin/queue", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "stale") {
		t.Errorf("queue should flag the stale agreement:\n%s", body)
	}

	// A fresh request under the new version is not flagged.
	e.createReservation(t, aliceID, "2027-08-01", "2027-08-03")
	_, body = e.get(t, admin, "/admin/queue", false)
	if strings.Contains(body, "2027-08-01") && strings.Count(body, "stale agreement") != 1 {
		t.Errorf("only the stale row should be flagged:\n%s", body)
	}
}
