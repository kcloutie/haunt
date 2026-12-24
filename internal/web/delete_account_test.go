package web_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/auth"
)

// rawAccount reads the persisted user row so assertions see exactly what the
// deletion wrote.
func rawAccount(t *testing.T, e *testEnv, id int64) (name, email, role string, disabled int) {
	t.Helper()
	err := e.st.DB().QueryRowContext(t.Context(),
		`SELECT name, email, role, disabled FROM users WHERE id = ?`, id).
		Scan(&name, &email, &role, &disabled)
	if err != nil {
		t.Fatalf("raw user %d: %v", id, err)
	}
	return name, email, role, disabled
}

func TestProfileDeleteRequiresLogin(t *testing.T) {
	e := newEnv(t)
	resp, _ := e.get(t, &http.Client{CheckRedirect: noRedirect}, "/profile/delete", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); !strings.HasPrefix(loc, "/login?next=") {
		t.Errorf("Location = %q, want /login?next=...", loc)
	}
}

func TestProfileDeletePageShowsConfirmation(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")

	resp, body := e.get(t, c, "/profile/delete", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, "Type your account email to confirm") ||
		!strings.Contains(body, "<strong>guest@example.com</strong>") {
		t.Errorf("confirm page missing typed-email prompt:\n%s", body)
	}
}

func TestProfileDeleteWrongEmailKeepsAccount(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")

	resp, body := e.postForm(t, c, "/profile/delete", false,
		map[string]string{"confirm_email": "someone-else@example.com"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST status = %d, want 422 re-render", resp.StatusCode)
	}
	if !strings.Contains(body, "does not match your account") {
		t.Errorf("no mismatch error shown:\n%s", body)
	}
	name, email, _, disabled := rawAccount(t, e, e.userID(t, "guest@example.com"))
	if name != "Test guest@example.com" || email != "guest@example.com" || disabled != 0 {
		t.Errorf("account changed despite mismatch: %q/%q/%d", name, email, disabled)
	}
}

func TestProfileDeleteBlockedByUpcomingStay(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")
	userID := e.userID(t, "guest@example.com")
	e.createReservation(t, userID, "2027-06-10", "2027-06-12")

	resp, body := e.postForm(t, c, "/profile/delete", false,
		map[string]string{"confirm_email": "guest@example.com"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST status = %d, want 422 re-render", resp.StatusCode)
	}
	if !strings.Contains(body, "upcoming stays") {
		t.Errorf("no upcoming-stays error shown:\n%s", body)
	}
	if _, email, _, disabled := rawAccount(t, e, userID); email != "guest@example.com" || disabled != 0 {
		t.Errorf("account changed despite block: %q/disabled=%d", email, disabled)
	}

	// The warning page itself points at the upcoming stay.
	_, body = e.get(t, c, "/profile/delete", false)
	if !strings.Contains(body, "upcoming stay") || !strings.Contains(body, `href="/mine"`) {
		t.Errorf("warning page missing upcoming-stay hint:\n%s", body)
	}
}

func TestProfileDeleteSuccessAnonymizes(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")
	userID := e.userID(t, "guest@example.com")

	resp, _ := e.postForm(t, c, "/profile/delete", false,
		map[string]string{"confirm_email": "guest@example.com"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST status = %d, want 303", resp.StatusCode)
	}
	if loc := resp.Header.Get("Location"); loc != "/?msg=account-deleted" {
		t.Errorf("Location = %q, want /?msg=account-deleted", loc)
	}

	// The session cookie is cleared and the DB session row revoked.
	var cleared bool
	for _, ck := range resp.Cookies() {
		if ck.Name == auth.SessionCookieName && ck.MaxAge <= 0 && ck.Value == "" {
			cleared = true
		}
	}
	if !cleared {
		t.Errorf("session cookie not cleared: %v", resp.Cookies())
	}
	var sessions int
	if err := e.st.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, userID).Scan(&sessions); err != nil {
		t.Fatalf("count sessions: %v", err)
	}
	if sessions != 0 {
		t.Errorf("sessions remain after deletion: %d", sessions)
	}

	name, email, role, disabled := rawAccount(t, e, userID)
	if name != "Deleted guest" {
		t.Errorf("name = %q, want Deleted guest", name)
	}
	if want := "deleted-user-" + itoa(userID) + "@invalid.invalid"; email != want {
		t.Errorf("email = %q, want %q", email, want)
	}
	if role != "user" || disabled != 1 {
		t.Errorf("role/disabled = %q/%d, want user/1", role, disabled)
	}

	// The old cookie no longer authenticates.
	resp, _ = e.get(t, c, "/profile", false)
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("GET /profile after deletion = %d, want 303 to login", resp.StatusCode)
	}

	// The landing page explains what happened.
	other := e.loginAs(t, "watcher@example.com", "user")
	_, body := e.get(t, other, "/?msg=account-deleted", false)
	if !strings.Contains(body, "Your account has been deleted") {
		t.Errorf("home missing deletion flash:\n%s", body)
	}
}

func TestProfileDeleteLastAdminBlocked(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "root@example.com", "admin")

	resp, body := e.postForm(t, c, "/profile/delete", false,
		map[string]string{"confirm_email": "root@example.com"})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST status = %d, want 422 re-render", resp.StatusCode)
	}
	if !strings.Contains(body, "last active admin") {
		t.Errorf("no last-admin error shown:\n%s", body)
	}
	if _, email, role, _ := rawAccount(t, e, e.userID(t, "root@example.com")); email != "root@example.com" || role != "admin" {
		t.Errorf("admin account changed despite block: %q/%q", email, role)
	}
}
