package httpapi_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/httpapi"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

const apiCSRF = "test-csrf-token"

type apiEnv struct {
	srv *httptest.Server
	st  *store.Store
	sm  *auth.SessionManager
}

func newAPIEnv(t *testing.T) *apiEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := st.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	t.Cleanup(func() { st.Close() })

	cfg := &config.Config{TZName: "UTC", SessionTTL: time.Hour}
	sm := auth.NewSessionManager(st, cfg.SessionTTL, false)
	flow := auth.NewFlow(st, sm, []byte("api-test-secret"), nil)
	svc := service.NewReservations(st, cfg.Location(), nil, cfg.PublicURL)

	deps := httpapi.Deps{Cfg: cfg, Sessions: sm, Flow: flow, Reservations: svc, Store: st}
	srv := httptest.NewServer(httpapi.NewRouter(deps))
	t.Cleanup(srv.Close)
	return &apiEnv{srv: srv, st: st, sm: sm}
}

// loginAs issues a real session and returns a client carrying the session
// cookie plus the CSRF double-submit cookie.
func (e *apiEnv) loginAs(t *testing.T, email, role string) *http.Client {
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
	jar.SetCookies(uu, []*http.Cookie{cookie, {Name: auth.CSRFCookieName, Value: apiCSRF, Path: "/"}})
	return &http.Client{Jar: jar}
}

// call sends a JSON request; unsafe methods echo the CSRF header. A nil body
// sends no payload. Returns status and the decoded JSON value.
func (e *apiEnv) call(t *testing.T, c *http.Client, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(t.Context(), method, e.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if method != http.MethodGet {
		req.Header.Set(auth.CSRFHeader, apiCSRF)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s %s body %q: %v", method, path, raw, err)
		}
	}
	return resp.StatusCode, out
}

// callList is call for endpoints whose JSON value is an array.
func (e *apiEnv) callList(t *testing.T, c *http.Client, path string) (int, []map[string]any) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	var out []map[string]any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode %s body %q: %v", path, raw, err)
		}
	}
	return resp.StatusCode, out
}

func TestAPIGates(t *testing.T) {
	env := newAPIEnv(t)
	anon := &http.Client{}
	user := env.loginAs(t, "pleb@example.com", "user")

	if status, _ := env.call(t, anon, http.MethodGet, "/api/v1/reservations", nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous GET reservations = %d, want 401", status)
	}
	if status, _ := env.call(t, user, http.MethodGet, "/api/v1/admin/queue", nil); status != http.StatusForbidden {
		t.Fatalf("user GET admin queue = %d, want 403", status)
	}

	// Unsafe method without the CSRF header is rejected by the middleware.
	req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, env.srv.URL+"/api/v1/reservations", nil)
	req.Header.Set("Content-Type", "application/json")
	resp, err := user.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("POST without CSRF header = %d, want 403", resp.StatusCode)
	}

	if status, _ := env.call(t, anon, http.MethodGet, "/api/v1/audit", nil); status != http.StatusUnauthorized {
		t.Fatalf("anonymous GET audit = %d, want 401", status)
	}
}

func TestAPIReservationLifecycle(t *testing.T) {
	env := newAPIEnv(t)
	owner := env.loginAs(t, "owner@example.com", "user")
	other := env.loginAs(t, "other@example.com", "user")

	status, res := env.call(t, owner, http.MethodPost, "/api/v1/reservations", map[string]any{
		"start_date": "2030-07-01", "end_date": "2030-07-03", "note": "quiet week",
		"rules_version": 1,
	})
	if status != http.StatusCreated {
		t.Fatalf("create = %d, want 201", status)
	}
	if res["status"] != "pending" || res["start_date"] != "2030-07-01" {
		t.Fatalf("created row = %v", res)
	}
	id := int64(res["id"].(float64))

	if status, _ := env.call(t, owner, http.MethodGet, "/api/v1/reservations/"+itoa(id), nil); status != http.StatusOK {
		t.Fatalf("owner GET by id = %d, want 200", status)
	}

	status, _ = env.call(t, owner, http.MethodPost, "/api/v1/reservations/"+itoa(id)+"/cancel", nil)
	if status != http.StatusOK {
		t.Fatalf("cancel = %d, want 200", status)
	}

	// Terminal rows are private: another signed-in user gets 404, not 403.
	if status, _ := env.call(t, other, http.MethodGet, "/api/v1/reservations/"+itoa(id), nil); status != http.StatusNotFound {
		t.Fatalf("other GET cancelled row = %d, want 404", status)
	}

	if status, _ := env.call(t, owner, http.MethodDelete, "/api/v1/reservations/"+itoa(id), nil); status != http.StatusNoContent {
		t.Fatalf("delete = %d, want 204", status)
	}
	if status, _ := env.call(t, owner, http.MethodGet, "/api/v1/reservations/"+itoa(id), nil); status != http.StatusNotFound {
		t.Fatalf("GET deleted row = %d, want 404", status)
	}
}

func TestAPIValidationErrors(t *testing.T) {
	env := newAPIEnv(t)
	user := env.loginAs(t, "pleb@example.com", "user")

	// Reversed range -> 400 via ErrEmptyRange mapping.
	if status, body := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-10", "end_date": "2030-07-01"}); status != http.StatusBadRequest || body["error"] == nil {
		t.Fatalf("reversed range = %d %v, want 400 with error", status, body)
	}
	// Past date -> 400 (requests only; direct create skips it).
	if status, _ := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2019-05-01", "end_date": "2019-05-02"}); status != http.StatusBadRequest {
		t.Fatalf("past date = %d, want 400", status)
	}
	// Non-admin may not direct-create approved rows.
	if status, _ := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-01", "end_date": "2030-07-02", "status": "approved"}); status != http.StatusForbidden {
		t.Fatalf("non-admin approved create = %d, want 403", status)
	}
	if status, _ := env.call(t, user, http.MethodGet, "/api/v1/reservations/notanumber", nil); status != http.StatusBadRequest {
		t.Fatalf("bad id = %d, want 400", status)
	}
}

func TestAPIQueueConflictForceAndReject(t *testing.T) {
	env := newAPIEnv(t)
	admin := env.loginAs(t, "root@example.com", "admin")
	user := env.loginAs(t, "pleb@example.com", "user")

	// Admin direct create lands approved immediately.
	status, seed := env.call(t, admin, http.MethodPost, "/api/v1/reservations", map[string]any{
		"start_date": "2030-09-10", "end_date": "2030-09-15", "status": "approved",
	})
	if status != http.StatusCreated || seed["status"] != "approved" {
		t.Fatalf("direct create = %d %v, want 201 approved", status, seed)
	}

	status, pending := env.call(t, user, http.MethodPost, "/api/v1/reservations", map[string]any{
		"start_date": "2030-09-14", "end_date": "2030-09-20", "rules_version": 1,
	})
	if status != http.StatusCreated {
		t.Fatalf("user request = %d, want 201", status)
	}
	pid := int64(pending["id"].(float64))

	status, queue := env.callList(t, admin, "/api/v1/admin/queue")
	if status != http.StatusOK || len(queue) != 1 {
		t.Fatalf("queue = %d %v, want 200 with one entry", status, queue)
	}

	// Unforced approve over an approved overlap -> 409 carrying overlaps.
	status, body := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(pid)+"/approve", map[string]any{})
	if status != http.StatusConflict {
		t.Fatalf("unforced approve = %d, want 409", status)
	}
	if overlaps, ok := body["overlaps"].([]any); !ok || len(overlaps) != 1 {
		t.Fatalf("409 body overlaps = %v, want one overlap", body["overlaps"])
	}

	status, approved := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(pid)+"/approve", map[string]any{"force": true})
	if status != http.StatusOK || approved["status"] != "approved" || approved["force_approved"] != true {
		t.Fatalf("forced approve = %d %v, want 200 approved forced", status, approved)
	}

	// Reject a second request with a reason; owner sees the rejected row.
	status, second := env.call(t, user, http.MethodPost, "/api/v1/reservations", map[string]any{
		"start_date": "2030-11-01", "end_date": "2030-11-02", "rules_version": 1,
	})
	if status != http.StatusCreated {
		t.Fatalf("second request = %d, want 201", status)
	}
	sid := int64(second["id"].(float64))
	if status, _ := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(sid)+"/reject",
		map[string]any{"reason": "already booked"}); status != http.StatusOK {
		t.Fatalf("reject = %d, want 200", status)
	}
	status, list := env.callList(t, user, "/api/v1/reservations?status=rejected")
	if status != http.StatusOK || len(list) != 1 {
		t.Fatalf("owner rejected list = %d %v, want one row", status, list)
	}

	// Cancelling an approved stay after it starts is a 409 bad transition;
	// here the future start still allows admin cancel.
	if status, _ := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(pid)+"/cancel", nil); status != http.StatusOK {
		t.Fatalf("admin cancel = %d, want 200", status)
	}
}

func TestAPIUsersPatchAndAudit(t *testing.T) {
	env := newAPIEnv(t)
	admin := env.loginAs(t, "root@example.com", "admin")

	if _, err := env.st.CreateUser(t.Context(), "peer@example.com", "Peer", "", "user"); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	status, users := env.callList(t, admin, "/api/v1/users")
	if status != http.StatusOK || len(users) != 2 {
		t.Fatalf("users = %d %v, want two rows", status, users)
	}
	var peerID int64
	for _, u := range users {
		if u["email"] == "peer@example.com" {
			peerID = int64(u["id"].(float64))
		}
	}

	status, patched := env.call(t, admin, http.MethodPatch, "/api/v1/users/"+itoa(peerID), map[string]any{"role": "admin"})
	if status != http.StatusOK || patched["role"] != "admin" {
		t.Fatalf("promote = %d %v, want 200 admin", status, patched)
	}

	status, patched = env.call(t, admin, http.MethodPatch, "/api/v1/users/"+itoa(peerID), map[string]any{"disabled": true})
	if status != http.StatusOK || patched["disabled"] != true {
		t.Fatalf("disable = %d %v, want 200 disabled", status, patched)
	}

	if status, body := env.call(t, admin, http.MethodPatch, "/api/v1/users/"+itoa(peerID), map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("empty patch = %d %v, want 400", status, body)
	}

	status, audit := env.call(t, admin, http.MethodGet, "/api/v1/audit?limit=10", nil)
	if status != http.StatusOK {
		t.Fatalf("audit = %d, want 200", status)
	}
	if audit["total"].(float64) < 2 {
		t.Fatalf("audit total = %v, want at least role+disable rows", audit["total"])
	}
	first := audit["entries"].([]any)[0].(map[string]any)
	if first["action"] != "user.disabled" {
		t.Fatalf("newest audit action = %v, want user.disabled", first["action"])
	}

	if status, _ := env.call(t, admin, http.MethodGet, "/api/v1/audit?limit=0", nil); status != http.StatusBadRequest {
		t.Fatalf("limit=0 = %d, want 400", status)
	}
}

func TestAPIListFilters(t *testing.T) {
	env := newAPIEnv(t)
	user := env.loginAs(t, "pleb@example.com", "user")

	for _, rng := range [][2]string{{"2030-07-01", "2030-07-05"}, {"2030-08-01", "2030-08-02"}} {
		if status, _ := env.call(t, user, http.MethodPost, "/api/v1/reservations", map[string]any{
			"start_date": rng[0], "end_date": rng[1], "rules_version": 1,
		}); status != http.StatusCreated {
			t.Fatalf("create %v = %d, want 201", rng, status)
		}
	}

	status, all := env.callList(t, user, "/api/v1/reservations")
	if status != http.StatusOK || len(all) != 2 {
		t.Fatalf("unfiltered = %d %v, want two rows", status, all)
	}
	status, july := env.callList(t, user, "/api/v1/reservations?from=2030-07-10&to=2030-09-01")
	if status != http.StatusOK || len(july) != 1 || july[0]["start_date"] != "2030-08-01" {
		t.Fatalf("from/to filter = %d %v, want only the August row", status, july)
	}
	status, cancelled := env.callList(t, user, "/api/v1/reservations?status=cancelled")
	if status != http.StatusOK || len(cancelled) != 0 {
		t.Fatalf("status filter = %d %v, want empty", status, cancelled)
	}
	if status, _ := env.call(t, user, http.MethodGet, "/api/v1/reservations?status=bogus", nil); status != http.StatusBadRequest {
		t.Fatalf("bogus status = %d, want 400", status)
	}
	if status, _ := env.call(t, user, http.MethodGet, "/api/v1/reservations?from=nope", nil); status != http.StatusBadRequest {
		t.Fatalf("bad from = %d, want 400", status)
	}
}

func TestAPIRulesAck(t *testing.T) {
	env := newAPIEnv(t)
	user := env.loginAs(t, "pleb@example.com", "user")

	// Any signed-in user can read the current rules to acknowledge them.
	status, rules := env.call(t, user, http.MethodGet, "/api/v1/rules", nil)
	if status != http.StatusOK || rules["version"] != float64(1) || rules["body"] == "" {
		t.Fatalf("GET /api/v1/rules = %d %v, want 200 version 1 with body", status, rules)
	}

	// A request without an acknowledgment is rejected.
	if status, body := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-01", "end_date": "2030-07-02"}); status != http.StatusBadRequest || body["error"] == nil {
		t.Fatalf("create without ack = %d %v, want 400 with error", status, body)
	}

	// A request acknowledging a stale version is rejected with 409.
	if status, body := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-01", "end_date": "2030-07-02", "rules_version": 99}); status != http.StatusConflict || body["error"] == nil {
		t.Fatalf("create with stale ack = %d %v, want 409 with error", status, body)
	}

	// The current version lands and is echoed on the row.
	status, res := env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-01", "end_date": "2030-07-02", "rules_version": 1})
	if status != http.StatusCreated || res["rules_version"] != float64(1) {
		t.Fatalf("create with ack = %d %v, want 201 rules_version 1", status, res)
	}
	id := int64(res["id"].(float64))

	// Admins edit the rules; the version bumps.
	if _, err := env.st.UpdateRules(t.Context(), "Quiet hours after 10pm."); err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}

	// The pending request now carries a stale agreement; approving it fails.
	admin := env.loginAs(t, "root@example.com", "admin")
	if status, body := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(id)+"/approve",
		map[string]any{}); status != http.StatusConflict || body["error"] == nil {
		t.Fatalf("approve stale ack = %d %v, want 409 with error", status, body)
	}

	// A fresh request under the new version is approvable again.
	status, res = env.call(t, user, http.MethodPost, "/api/v1/reservations",
		map[string]any{"start_date": "2030-07-10", "end_date": "2030-07-11", "rules_version": 2})
	if status != http.StatusCreated || res["rules_version"] != float64(2) {
		t.Fatalf("re-ack create = %d %v, want 201 rules_version 2", status, res)
	}
	if status, _ := env.call(t, admin, http.MethodPost, "/api/v1/reservations/"+itoa(int64(res["id"].(float64)))+"/approve",
		map[string]any{}); status != http.StatusOK {
		t.Fatalf("approve fresh ack = %d, want 200", status)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }
