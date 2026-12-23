package web_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
)

func TestProfileShowsCurrentName(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")

	resp, body := e.get(t, c, "/profile", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `value="Test guest@example.com"`) {
		t.Errorf("profile form does not prefill the current name:\n%s", body)
	}
}

func TestProfileUpdatesName(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")

	resp, _ := e.postForm(t, c, "/profile", false, map[string]string{"name": "  Sam  "})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST status = %d, want 303", resp.StatusCode)
	}
	if got := storedName(t, e, e.userID(t, "guest@example.com")); got != "Sam" {
		t.Errorf("stored name = %q, want trimmed %q", got, "Sam")
	}

	_, body := e.get(t, c, "/profile?msg=renamed", false)
	if !strings.Contains(body, `value="Sam"`) {
		t.Errorf("profile does not show updated name:\n%s", body)
	}
	if !strings.Contains(body, "Display name updated") {
		t.Errorf("profile missing success flash:\n%s", body)
	}
}

func TestProfileRejectsEmptyKeepsName(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")
	if _, err := e.svc.SetName(t.Context(), e.userID(t, "guest@example.com"),
		e.userID(t, "guest@example.com"), "Sam"); err != nil {
		t.Fatalf("SetName: %v", err)
	}

	resp, body := e.postForm(t, c, "/profile", false, map[string]string{"name": "   "})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST status = %d, want 422 re-render", resp.StatusCode)
	}
	if !strings.Contains(body, "display name") || !strings.Contains(strings.ToLower(body), "cannot be empty") {
		t.Errorf("no validation error shown:\n%s", body)
	}
	if got := storedName(t, e, e.userID(t, "guest@example.com")); got != "Sam" {
		t.Errorf("stored name = %q, want unchanged Sam", got)
	}
}

func TestProfileRejectsTooLongKeepsTypedText(t *testing.T) {
	e := newEnv(t)
	c := e.loginAs(t, "guest@example.com", "user")

	typed := strings.Repeat("é", domain.MaxNameLen+1)
	resp, body := e.postForm(t, c, "/profile", false, map[string]string{"name": typed})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("POST status = %d, want 422 re-render", resp.StatusCode)
	}
	if !strings.Contains(body, `value="`+typed+`"`) {
		t.Errorf("re-render lost the typed text")
	}
	if !strings.Contains(body, "80 characters") {
		t.Errorf("no length error shown:\n%s", body)
	}
	if got := storedName(t, e, e.userID(t, "guest@example.com")); got != "Test guest@example.com" {
		t.Errorf("stored name = %q, want unchanged", got)
	}
}

func TestAdminSetsNameFromUsersPage(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "root@example.com", "admin")
	guestID := e.userIDOrMake(t, "guest@example.com")

	resp, _ := e.postForm(t, admin, "/admin/users/"+itoa(guestID), false,
		map[string]string{"action": "set-name", "name": "Renamed"})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("POST status = %d, want 303", resp.StatusCode)
	}
	if got := storedName(t, e, guestID); got != "Renamed" {
		t.Errorf("stored name = %q, want Renamed", got)
	}

	// The users page form prefills the stored name.
	_, body := e.get(t, admin, "/admin/users", false)
	if !strings.Contains(body, `value="Renamed"`) {
		t.Errorf("admin users page missing name editor with current value:\n%s", body)
	}

	// A guest cannot rename someone else.
	guest := e.loginAs(t, "guest@example.com", "user")
	resp, _ = e.postForm(t, guest, "/admin/users/"+itoa(guestID), false,
		map[string]string{"action": "set-name", "name": "SelfPromote"})
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("guest set-name status = %d, want 403", resp.StatusCode)
	}
	if got := storedName(t, e, guestID); got != "Renamed" {
		t.Errorf("stored name after rejected guest POST = %q, want Renamed", got)
	}

	// An admin override that fails validation surfaces as an error flash.
	resp, _ = e.postForm(t, admin, "/admin/users/"+itoa(guestID), false,
		map[string]string{"action": "set-name", "name": "   "})
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("invalid set-name status = %d, want 303 flash redirect", resp.StatusCode)
	}
	if got := resp.Header.Get("Location"); !strings.Contains(got, "msg=error") {
		t.Errorf("invalid set-name redirect = %q, want an error flash", got)
	}
	if got := storedName(t, e, guestID); got != "Renamed" {
		t.Errorf("stored name after invalid set-name = %q, want Renamed", got)
	}

	// The error flash renders on the users page. Re-encode the query: the
	// flash text is quoted into it and browsers encode spaces on follow.
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse Location: %v", err)
	}
	loc.RawQuery = loc.Query().Encode()
	_, body = e.get(t, admin, loc.RequestURI(), false)
	if !strings.Contains(strings.ToLower(body), "cannot be empty") {
		t.Errorf("users page did not surface the validation error:\n%s", body)
	}
}

// TestAdminProfilePageRenders: the layout renders the admin sub-nav from the
// view's Section field, so an admin viewing their own profile must get a
// complete page (a missing field once truncated the render mid-body).
func TestAdminProfilePageRenders(t *testing.T) {
	e := newEnv(t)
	admin := e.loginAs(t, "root@example.com", "admin")

	resp, body := e.get(t, admin, "/profile", false)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin GET /profile status = %d, want 200", resp.StatusCode)
	}
	if !strings.Contains(body, `name="name"`) {
		t.Errorf("admin profile missing the name form:\n%s", body)
	}

	// A rejected POST re-renders the whole form for admins too.
	resp, body = e.postForm(t, admin, "/profile", false, map[string]string{"name": "  "})
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("admin POST status = %d, want 422", resp.StatusCode)
	}
	if !strings.Contains(body, `name="name"`) {
		t.Errorf("admin 422 re-render missing the name form:\n%s", body)
	}
}

func TestDuplicateNamesShowEmailInPillsAndTables(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")
	aliceID := e.userID(t, "alice@example.com")
	e.userIDOrMake(t, "bob@example.com")
	bobID := e.userID(t, "bob@example.com")
	e.userIDOrMake(t, "carol@example.com")
	carolID := e.userID(t, "carol@example.com")

	if _, err := e.svc.SetName(t.Context(), aliceID, aliceID, "Sam"); err != nil {
		t.Fatalf("SetName(alice): %v", err)
	}
	if _, err := e.svc.SetName(t.Context(), bobID, bobID, "sam"); err != nil {
		t.Fatalf("SetName(bob): %v", err)
	}
	if _, err := e.svc.SetName(t.Context(), carolID, carolID, "Carol"); err != nil {
		t.Fatalf("SetName(carol): %v", err)
	}

	e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")
	e.createReservation(t, bobID, "2027-06-14", "2027-06-15")
	e.createReservation(t, carolID, "2027-06-18", "2027-06-19")

	_, body := e.get(t, alice, "/?month=2027-06", false)
	// Case-insensitive duplicates render name plus email (html/template
	// escapes the angle brackets).
	if !strings.Contains(body, "Sam &lt;alice@example.com&gt;") {
		t.Errorf("calendar does not disambiguate Alice:\n%s", body)
	}
	if !strings.Contains(body, "sam &lt;bob@example.com&gt;") {
		t.Errorf("calendar does not disambiguate Bob (own casing must survive):\n%s", body)
	}
	// Unique names render bare.
	if !strings.Contains(body, ">Carol<") {
		t.Errorf("unique name should render without email:\n%s", body)
	}
	// The viewer's own pill still says "You".
	if !strings.Contains(body, ">You<") {
		t.Errorf("own reservation pill lost its You label:\n%s", body)
	}

	// The month list table disambiguates too; the viewer's own row keeps its
	// "(you)" marker after the label.
	if !strings.Contains(body, "Sam &lt;alice@example.com&gt; (you)") {
		t.Errorf("month list does not disambiguate owner:\n%s", body)
	}
}

func TestUniqueNameRendersBareEverywhere(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")
	aliceID := e.userID(t, "alice@example.com")
	if _, err := e.svc.SetName(t.Context(), aliceID, aliceID, "Alice A."); err != nil {
		t.Fatalf("SetName: %v", err)
	}

	_, body := e.get(t, alice, "/profile", false)
	if !strings.Contains(body, `value="Alice A."`) {
		t.Errorf("profile missing set name:\n%s", body)
	}
	_, body = e.get(t, alice, "/", false)
	if strings.Contains(body, "Alice A. &lt;alice@example.com&gt;") {
		t.Errorf("unique name should not carry an email suffix:\n%s", body)
	}
}

func TestUnnamedUserFallsBackToEmail(t *testing.T) {
	e := newEnv(t)
	alice := e.loginAs(t, "alice@example.com", "user")
	aliceID := e.userID(t, "alice@example.com")
	if err := e.st.SetUserName(t.Context(), aliceID, ""); err != nil {
		t.Fatalf("SetUserName: %v", err)
	}
	e.createReservation(t, aliceID, "2027-06-10", "2027-06-12")

	_, body := e.get(t, alice, "/?month=2027-06", false)
	if strings.Contains(body, " &lt;alice@example.com&gt;") {
		t.Errorf("unnamed viewer's own pill should not gain an email suffix:\n%s", body)
	}

	// Another viewer sees the email fallback.
	bob := e.loginAs(t, "bob@example.com", "user")
	_, body = e.get(t, bob, "/?month=2027-06", false)
	if !strings.Contains(body, ">alice@example.com<") {
		t.Errorf("unnamed owner should render as email:\n%s", body)
	}
}

// storedName reads a user's display name straight from the store.
func storedName(t *testing.T, e *testEnv, id int64) string {
	t.Helper()
	u, err := e.st.GetUser(t.Context(), id)
	if err != nil {
		t.Fatalf("GetUser(%d): %v", id, err)
	}
	return u.Name
}
