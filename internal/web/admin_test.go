package web_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
)

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// mustUserID resolves a user id by email, failing the test when absent.
func mustUserID(t *testing.T, env *testEnv, email string) int64 {
	t.Helper()
	u, err := env.st.GetUserByEmail(t.Context(), email)
	if err != nil || u == nil {
		t.Fatalf("GetUserByEmail(%s): %v", email, err)
	}
	return u.ID
}

// createRequest seeds a pending request owned by email via the service layer.
func (e *testEnv) createRequest(t *testing.T, email, role, start, end string) int64 {
	t.Helper()
	e.loginAs(t, email, role) // ensures the user row exists
	u, err := e.st.GetUserByEmail(t.Context(), email)
	if err != nil || u == nil {
		t.Fatalf("GetUserByEmail(%s): %v", email, err)
	}
	res, err := e.svc.CreateRequest(t.Context(), u.ID, domain.DateRange{Start: start, End: end},
		"please", e.curRulesAck(t))
	if err != nil {
		t.Fatalf("CreateRequest(%s %s..%s): %v", email, start, end, err)
	}
	return res.ID
}

func TestAdminGate(t *testing.T) {
	env := newEnv(t)

	// Anonymous users are bounced to the login page.
	c := env.loginAs(t, "gate-user@example.com", "user")
	resp, _ := env.get(t, c, "/admin/queue", false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin/queue: got %d, want 403", resp.StatusCode)
	}
	resp, _ = env.get(t, c, "/admin/users", false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin/users: got %d, want 403", resp.StatusCode)
	}
	resp, _ = env.get(t, c, "/admin/reservations/new", false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin/reservations/new: got %d, want 403", resp.StatusCode)
	}

	bare := &http.Client{CheckRedirect: noRedirect}
	resp, _ = env.get(t, bare, "/admin/queue", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("anonymous /admin/queue: got %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Fatalf("anonymous /admin/queue Location = %q, want /login?next=...", loc)
	}
}

// TestAdminSubnav covers the admin sub-navigation: every /admin/* page renders
// the shared section bar with exactly one active link and a Queue badge whose
// count agrees across sections (hidden at zero), and non-admin pages never
// render it.
func TestAdminSubnav(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "subnav-admin@example.com", "admin")

	// A pending request gives the Queue badge something to count.
	env.createRequest(t, "subnav-guest@example.com", "user", "2031-09-10", "2031-09-12")

	pages := []struct{ path, activeHref string }{
		{"/admin/queue", "/admin/queue"},
		{"/admin/reservations/new", "/admin/queue"}, // direct create belongs to Queue
		{"/admin/users", "/admin/users"},
		{"/admin/rules", "/admin/rules"},
		{"/admin/audit", "/admin/audit"},
		{"/admin/email", "/admin/email"},
	}
	for _, p := range pages {
		resp, body := env.get(t, admin, p.path, false)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200", p.path, resp.StatusCode)
		}
		block := subnavBlock(t, body)
		if !strings.Contains(block, `href="`+p.activeHref+`" class="on"`) {
			t.Fatalf("GET %s: active sub-nav section should be %s, block: %s", p.path, p.activeHref, block)
		}
		if n := strings.Count(block, `class="on"`); n != 1 {
			t.Fatalf("GET %s: active sub-nav links = %d, want exactly 1", p.path, n)
		}
		if !strings.Contains(block, `class="subnav-badge">1<`) {
			t.Fatalf("GET %s: Queue pending badge should show 1, block: %s", p.path, block)
		}
	}

	// With nothing pending the badge is hidden on every section.
	bare := newEnv(t)
	bareAdmin := bare.loginAs(t, "subnav-bare@example.com", "admin")
	for _, path := range []string{"/admin/queue", "/admin/users"} {
		resp, body := bare.get(t, bareAdmin, path, false)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: got %d, want 200", path, resp.StatusCode)
		}
		if strings.Contains(body, `class="subnav-badge"`) {
			t.Fatalf("GET %s: badge should be hidden with zero pending", path)
		}
	}

	// Guest-facing pages never render the admin sub-nav, even for admins.
	resp, body := env.get(t, admin, "/", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /: got %d, want 200", resp.StatusCode)
	}
	if strings.Contains(body, `<nav class="subnav"`) {
		t.Fatal("home page renders the admin sub-nav")
	}

	// Blocked non-admins never see it either.
	c := env.loginAs(t, "subnav-user@example.com", "user")
	resp, body = env.get(t, c, "/admin/queue", false)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("non-admin /admin/queue: got %d, want 403", resp.StatusCode)
	}
	if strings.Contains(body, `<nav class="subnav"`) {
		t.Fatal("403 page renders the admin sub-nav")
	}
}

// subnavBlock returns the <nav class="subnav"> element from a rendered page,
// failing the test when absent.
func subnavBlock(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `<nav class="subnav"`)
	if start < 0 {
		t.Fatalf("admin sub-nav missing from page")
	}
	end := strings.Index(body[start:], "</nav>")
	if end < 0 {
		t.Fatalf("admin sub-nav is not closed")
	}
	return body[start : start+end]
}

func TestAdminQueueApproveReject(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "qadmin@example.com", "admin")
	id := env.createRequest(t, "requester@example.com", "user", "2031-07-10", "2031-07-12")

	resp, body := env.get(t, admin, "/admin/queue", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/queue: got %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "2031-07-10") || !strings.Contains(body, "requester@example.com") {
		t.Fatalf("queue page missing pending request: %s", body)
	}

	resp, _ = env.postForm(t, admin, "/admin/queue/"+itoa(id), false, map[string]string{"action": "approve"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("approve: got %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/admin/queue?msg=success") {
		t.Fatalf("approve Location = %q, want success flash", loc)
	}
	res, err := env.st.GetReservation(t.Context(), id)
	if err != nil {
		t.Fatalf("GetReservation: %v", err)
	}
	if string(res.Status) != "approved" {
		t.Fatalf("status after approve = %q, want approved", res.Status)
	}

	rejID := env.createRequest(t, "rejectee@example.com", "user", "2031-08-01", "2031-08-01")
	resp, _ = env.postForm(t, admin, "/admin/queue/"+itoa(rejID), false,
		map[string]string{"action": "reject", "reason": "double booked"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("reject: got %d, want 303", resp.StatusCode)
	}
	res, err = env.st.GetReservation(t.Context(), rejID)
	if err != nil {
		t.Fatalf("GetReservation: %v", err)
	}
	if string(res.Status) != "rejected" {
		t.Fatalf("status after reject = %q, want rejected", res.Status)
	}
}

func TestAdminQueueForceApprove(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "fadmin@example.com", "admin")

	first := env.createRequest(t, "first@example.com", "user", "2031-09-01", "2031-09-05")
	if _, err := env.svc.Approve(t.Context(), mustUserID(t, env, "fadmin@example.com"), first, false); err != nil {
		t.Fatalf("seed approve: %v", err)
	}
	clash := env.createRequest(t, "clash@example.com", "user", "2031-09-04", "2031-09-06")

	// Unforced approve over approved dates must stop at the confirm dialog.
	resp, body := env.postForm(t, admin, "/admin/queue/"+itoa(clash), false,
		map[string]string{"action": "approve"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("unforced overlapping approve: got %d, want 409", resp.StatusCode)
	}
	if !strings.Contains(body, "Approve anyway") {
		t.Fatalf("conflict dialog missing force button: %s", body)
	}

	resp, _ = env.postForm(t, admin, "/admin/queue/"+itoa(clash), false,
		map[string]string{"action": "approve", "force": "1"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("forced approve: got %d, want 303", resp.StatusCode)
	}
	res, err := env.st.GetReservation(t.Context(), clash)
	if err != nil {
		t.Fatalf("GetReservation: %v", err)
	}
	if string(res.Status) != "approved" || !res.ForceApproved {
		t.Fatalf("after force: status=%q forced=%v, want approved/true", res.Status, res.ForceApproved)
	}
}

func TestAdminDirectCreate(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "dadmin@example.com", "admin")

	// Past dates are allowed for backfill and the row lands approved.
	resp, _ := env.postForm(t, admin, "/admin/reservations/new", false, map[string]string{
		"start": "2020-06-01", "end": "2020-06-03", "note": "backfill",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("direct create past dates: got %d, want 303", resp.StatusCode)
	}

	// Overlapping an approved row stops at the confirm notice; force=1 lands it.
	resp, body := env.postForm(t, admin, "/admin/reservations/new", false, map[string]string{
		"start": "2020-06-02", "end": "2020-06-04",
	})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("overlapping direct create: got %d, want 409", resp.StatusCode)
	}
	if !strings.Contains(body, `<nav class="subnav"`) {
		t.Fatal("409 confirm re-render drops the admin sub-nav")
	}
	resp, _ = env.postForm(t, admin, "/admin/reservations/new", false, map[string]string{
		"start": "2020-06-02", "end": "2020-06-04", "force": "1",
	})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("forced direct create: got %d, want 303", resp.StatusCode)
	}

	// Invalid dates are rejected without creating anything.
	resp, body = env.postForm(t, admin, "/admin/reservations/new", false, map[string]string{
		"start": "not-a-date", "end": "2031-01-01",
	})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("bad dates: got %d, want 422 (body %s)", resp.StatusCode, body)
	}
	if !strings.Contains(body, `<nav class="subnav"`) {
		t.Fatal("422 error re-render drops the admin sub-nav")
	}
}

func TestAdminUsersRoleAndDisable(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "root@example.com", "admin")
	peer := env.loginAs(t, "peer@example.com", "user")

	resp, body := env.get(t, admin, "/admin/users", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/users: got %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "peer@example.com") {
		t.Fatalf("users page missing peer: %s", body)
	}

	peerID := mustUserID(t, env, "peer@example.com")
	resp, _ = env.postForm(t, admin, "/admin/users/"+itoa(peerID), false,
		map[string]string{"action": "set-role", "role": "admin"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("set-role: got %d, want 303", resp.StatusCode)
	}
	u, err := env.st.GetUserByEmail(t.Context(), "peer@example.com")
	if err != nil || u == nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if u.Role != "admin" {
		t.Fatalf("role after set-role = %q, want admin", u.Role)
	}

	// Disabling revokes sessions: the peer's cookie no longer authenticates.
	resp, _ = env.postForm(t, admin, "/admin/users/"+itoa(peerID), false,
		map[string]string{"action": "set-disabled", "disabled": "1"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("disable: got %d, want 303", resp.StatusCode)
	}
	resp, _ = env.get(t, peer, "/mine", false)
	if resp.StatusCode != http.StatusSeeOther || !strings.HasPrefix(resp.Header.Get("Location"), "/login") {
		t.Fatalf("disabled user still authenticated: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Re-enable restores access.
	env.postForm(t, admin, "/admin/users/"+itoa(peerID), false,
		map[string]string{"action": "set-disabled", "disabled": "0"})
	u, _ = env.st.GetUserByEmail(t.Context(), "peer@example.com")
	if u.Disabled {
		t.Fatalf("user still disabled after enable")
	}
}

func TestAdminAuditAndEmail(t *testing.T) {
	env := newEnv(t)
	admin := env.loginAs(t, "auditadmin@example.com", "admin")
	env.createRequest(t, "audited@example.com", "user", "2031-10-01", "2031-10-02")

	resp, body := env.get(t, admin, "/admin/audit", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/audit: got %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "reservation.requested") {
		t.Fatalf("audit page missing request entry: %s", body)
	}

	resp, body = env.get(t, admin, "/admin/email", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /admin/email: got %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Provider") {
		t.Fatalf("email page missing provider line: %s", body)
	}
}
