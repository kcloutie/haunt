package web_test

import (
	"net/http"
	"strings"
	"testing"
)

// The legal pages must render for anonymous visitors: login providers review
// the privacy policy, terms, and deletion instructions without a session.
func TestLegalPagesArePublic(t *testing.T) {
	e := newEnv(t)
	for _, tc := range []struct{ path, want string }{
		{"/privacy", "Deleting your data"},
		{"/terms", "Terms of service"},
	} {
		resp, body := e.get(t, http.DefaultClient, tc.path, false)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", tc.path, resp.StatusCode)
		}
		if !strings.Contains(body, tc.want) {
			t.Errorf("GET %s missing %q:\n%s", tc.path, tc.want, body)
		}
	}
}

// The privacy page carries the deletion anchor providers link to, and both
// pages name a contact address reviewers can reach.
func TestPrivacyPageCarriesDeletionInstructions(t *testing.T) {
	e := newEnv(t)
	_, body := e.get(t, http.DefaultClient, "/privacy", false)
	if !strings.Contains(body, `id="deletion"`) {
		t.Errorf("privacy page missing #deletion anchor:\n%s", body)
	}
	if !strings.Contains(body, "mailto:stays@hammerlehaunt.com") {
		t.Errorf("privacy page missing contact address:\n%s", body)
	}
}

// Footer links make the pages discoverable from anywhere on the site, which
// is what provider business-integrity checks look for.
func TestFooterLinksToLegalPages(t *testing.T) {
	e := newEnv(t)
	_, body := e.get(t, http.DefaultClient, "/login", false)
	for _, want := range []string{`href="/privacy"`, `href="/terms"`} {
		if !strings.Contains(body, want) {
			t.Errorf("login page footer missing %s:\n%s", want, body)
		}
	}
}
