package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"
)

// CSRFCookieName carries the double-submit CSRF token. It is HttpOnly: pages
// render the value into a <meta> tag and htmx echoes it in X-CSRF-Token, so
// no script needs to read the cookie itself.
const CSRFCookieName = "haunt_csrf"

// CSRFHeader is the request header unsafe methods must carry. Plain HTML
// forms may instead post a csrf_token field; the middleware accepts either.
const CSRFHeader = "X-CSRF-Token"

// CSRFFormField is the body field plain (non-htmx) forms use to echo the
// double-submit token.
const CSRFFormField = "csrf_token"

// CSRF issues a double-submit token on safe requests and requires the header
// (or form field) to match the cookie on unsafe ones.
func CSRF(secure bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := CSRFToken(r)

			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodOptions:
				if token == "" {
					token = newCSRFToken()
					http.SetCookie(w, csrfCookie(token, secure))
				}
			default:
				sent := r.Header.Get(CSRFHeader)
				if sent == "" && strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
					// Plain browser forms echo the token in a hidden field.
					_ = r.ParseForm()
					sent = r.Form.Get(CSRFFormField)
				}
				if token == "" || sent == "" ||
					subtle.ConstantTimeCompare([]byte(token), []byte(sent)) != 1 {
					http.Error(w, `{"error":"csrf token missing or mismatched"}`, http.StatusForbidden)
					return
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

// CSRFToken returns the request's current CSRF token, or "" when absent.
// Templates render this value into a <meta name="csrf-token"> tag.
func CSRFToken(r *http.Request) string {
	c, err := r.Cookie(CSRFCookieName)
	if err != nil {
		return ""
	}
	return c.Value
}

func newCSRFToken() string {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(buf)
}

func csrfCookie(value string, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     CSRFCookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
	}
}
