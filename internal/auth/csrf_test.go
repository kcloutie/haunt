package auth_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/auth"
)

func csrfMux() http.Handler {
	mw := auth.CSRF(false)
	ok := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	return mw(ok)
}

func TestCSRFIssuesTokenOnSafeRequest(t *testing.T) {
	srv := httptest.NewServer(csrfMux())
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var token string
	for _, c := range resp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			token = c.Value
			if c.HttpOnly != true || c.SameSite != http.SameSiteLaxMode {
				t.Errorf("cookie attrs: HttpOnly=%v SameSite=%v", c.HttpOnly, c.SameSite)
			}
		}
	}
	if token == "" {
		t.Fatal("no csrf cookie issued on GET")
	}

	// A second request with the cookie must not rotate it.
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	resp2, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	for _, c := range resp2.Cookies() {
		if c.Name == auth.CSRFCookieName && c.Value != token {
			t.Error("token rotated on repeat GET")
		}
	}
}

func TestCSRFRejectsUnsafeWithoutToken(t *testing.T) {
	srv := httptest.NewServer(csrfMux())
	defer srv.Close()

	resp, err := srv.Client().Post(srv.URL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

func TestCSRFRejectsMismatch(t *testing.T) {
	srv := httptest.NewServer(csrfMux())
	defer srv.Close()

	req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "aaa"})
	req.Header.Set("X-CSRF-Token", "bbb")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("mismatch status = %d, want 403", resp.StatusCode)
	}
}

func TestCSRFHeaderMatchesCookie(t *testing.T) {
	srv := httptest.NewServer(csrfMux())
	defer srv.Close()

	// Obtain a token via GET, then replay it in the header.
	getResp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer getResp.Body.Close()
	var token string
	for _, c := range getResp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			token = c.Value
		}
	}

	req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: token})
	req.Header.Set("X-CSRF-Token", token)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d, want 200", resp.StatusCode)
	}
}

func TestCSRFTokenFromRequest(t *testing.T) {
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	if got := auth.CSRFToken(req); got != "" {
		t.Errorf("CSRFToken on bare request = %q", got)
	}
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: "tok"})
	if got := auth.CSRFToken(req); got != "tok" {
		t.Errorf("CSRFToken = %q, want tok", got)
	}
}

// A form rendered on the very first page load (no cookie yet) must carry the
// token being set on that same response, or its submit would 403.
func TestCSRFFirstLoadTokenVisibleToHandler(t *testing.T) {
	var seen string
	mw := auth.CSRF(false)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = auth.CSRFToken(r)
		w.WriteHeader(http.StatusOK)
	}))
	srv := httptest.NewServer(mw)
	defer srv.Close()

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	var cookie string
	for _, c := range resp.Cookies() {
		if c.Name == auth.CSRFCookieName {
			cookie = c.Value
		}
	}
	if cookie == "" {
		t.Fatal("no csrf cookie issued on GET")
	}
	if seen != cookie {
		t.Errorf("handler saw token %q, want the minted cookie value %q", seen, cookie)
	}

	// The rendered-form flow: replay that token as a form field with the cookie.
	req, _ := http.NewRequest(http.MethodPost, srv.URL,
		strings.NewReader(auth.CSRFFormField+"="+seen))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: auth.CSRFCookieName, Value: cookie})
	postResp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer postResp.Body.Close()
	if postResp.StatusCode != http.StatusOK {
		t.Errorf("first-load form submit = %d, want 200", postResp.StatusCode)
	}
}
