package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// stateCookieName holds the HMAC of the OAuth state nonce for CSRF checks.
const stateCookieName = "haunt_oauth_state"

// nextCookieName carries the post-login destination across the provider
// round-trip. The redirect_uri must match the registered value exactly, so
// next cannot ride in the callback URL's query string.
const nextCookieName = "haunt_next"

// SafeRedirect reports whether a post-login target is site-relative.
func SafeRedirect(next string) bool {
	return strings.HasPrefix(next, "/") && !strings.HasPrefix(next, "//")
}

// nextCookie remembers where to send the user after login. The value is not
// trusted on read; SafeRedirect re-validates it at consumption.
func nextCookie(value string, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     nextCookieName,
		Value:    value,
		Path:     "/auth",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	}
}

// Flow runs the OAuth login dance: begin redirects to the provider with a
// signed state nonce, callback verifies it, resolves or creates the user,
// and issues a session cookie.
type Flow struct {
	store     *store.Store
	sm        *SessionManager
	providers map[string]Provider
	stateKey  []byte
	admins    map[string]bool // lowercased bootstrap admin emails
}

// NewFlow builds a login flow. secret seeds the state HMAC; admins is the
// bootstrap admin email list (grant-only promotion on login).
func NewFlow(s *store.Store, sm *SessionManager, secret []byte, admins []string) *Flow {
	set := make(map[string]bool, len(admins))
	for _, a := range admins {
		set[strings.ToLower(strings.TrimSpace(a))] = true
	}
	return &Flow{
		store:     s,
		sm:        sm,
		providers: map[string]Provider{},
		stateKey:  secret,
		admins:    set,
	}
}

// Register adds a login provider (google, entra, github, facebook, dev).
func (f *Flow) Register(p Provider) { f.providers[p.Name()] = p }

// Providers lists registered provider names for the login page.
func (f *Flow) Providers() []string {
	names := make([]string, 0, len(f.providers))
	for n := range f.providers {
		names = append(names, n)
	}
	return names
}

func (f *Flow) signState(state string) string {
	mac := hmac.New(sha256.New, f.stateKey)
	mac.Write([]byte(state))
	return hex.EncodeToString(mac.Sum(nil))
}

// Begin handles GET /auth/{provider}/begin: mint a state nonce, remember its
// HMAC in a short-lived cookie, and redirect to the provider.
func (f *Flow) Begin(w http.ResponseWriter, r *http.Request) {
	provider := f.provider(r.PathValue("provider"))
	if provider == nil {
		http.Error(w, "unknown provider", http.StatusNotFound)
		return
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		http.Error(w, "state generation failed", http.StatusInternalServerError)
		return
	}
	state := hex.EncodeToString(buf)

	authURL, err := provider.AuthURL(state)
	if err != nil {
		http.Error(w, "provider unavailable: "+err.Error(), http.StatusBadGateway)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     stateCookieName,
		Value:    f.signState(state),
		Path:     "/auth",
		HttpOnly: true,
		Secure:   f.sm.Secure(),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	if next := r.URL.Query().Get("next"); SafeRedirect(next) {
		http.SetCookie(w, nextCookie(url.QueryEscape(next), f.sm.Secure()))
	}
	http.Redirect(w, r, authURL, http.StatusFound)
}

// Callback handles GET /auth/{provider}/callback.
func (f *Flow) Callback(w http.ResponseWriter, r *http.Request) {
	provider := f.provider(r.PathValue("provider"))
	if provider == nil {
		http.Error(w, "unknown provider", http.StatusNotFound)
		return
	}
	// The state and next cookies are single-use; always clear them.
	defer func() {
		http.SetCookie(w, &http.Cookie{Name: stateCookieName, Value: "", Path: "/auth", MaxAge: -1})
		http.SetCookie(w, &http.Cookie{Name: nextCookieName, Value: "", Path: "/auth", MaxAge: -1})
	}()

	if e := r.URL.Query().Get("error"); e != "" {
		http.Error(w, "provider returned error: "+e, http.StatusUnauthorized)
		return
	}
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		http.Error(w, "missing state or code", http.StatusBadRequest)
		return
	}
	want, err := r.Cookie(stateCookieName)
	if err != nil || subtle.ConstantTimeCompare([]byte(want.Value), []byte(f.signState(state))) != 1 {
		http.Error(w, "state mismatch", http.StatusBadRequest)
		return
	}

	claims, err := provider.Exchange(r.Context(), code)
	if err != nil {
		http.Error(w, "login failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	user, err := f.resolveUser(r.Context(), claims)
	if errors.Is(err, errAccountDisabled) {
		http.Error(w, "account disabled", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}

	cookie, err := f.sm.Issue(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "session issue failed", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, cookie)

	target := "/"
	if c, err := r.Cookie(nextCookieName); err == nil {
		if next, derr := url.QueryUnescape(c.Value); derr == nil && SafeRedirect(next) {
			target = next // open redirect guard: site-relative paths only
		}
	} else if next := r.URL.Query().Get("next"); SafeRedirect(next) {
		target = next
	}
	http.Redirect(w, r, target, http.StatusFound)
}

var errAccountDisabled = errors.New("account disabled")

// resolveUser maps verified claims to a user: identity match, then email
// match (links the new identity), then fresh signup. Config admins are
// promoted on sight; roles are never revoked here. A provider name is used
// only at signup and normalized to the display-name rules (trimmed, over-cap
// dropped in favor of the email fallback); a later login never overwrites an
// edited name.
func (f *Flow) resolveUser(ctx context.Context, c *Claims) (*store.User, error) {
	user, err := f.store.GetUserByProviderSubject(ctx, c.Provider, c.Subject)
	if errors.Is(err, store.ErrNotFound) {
		user, err = f.store.GetUserByEmail(ctx, c.Email)
		if errors.Is(err, store.ErrNotFound) {
			user, err = f.store.CreateUser(ctx, c.Email, signupName(c.Name), c.Picture, "user")
		}
		if err != nil {
			return nil, fmt.Errorf("resolve user: %w", err)
		}
		if err := f.store.LinkIdentity(ctx, c.Provider, c.Subject, user.ID); err != nil {
			return nil, fmt.Errorf("link identity: %w", err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("lookup identity: %w", err)
	}

	if user.Disabled {
		return nil, errAccountDisabled
	}
	if f.admins[user.Email] && user.Role != "admin" {
		if err := f.store.SetUserRole(ctx, user.ID, "admin"); err != nil {
			return nil, fmt.Errorf("bootstrap admin: %w", err)
		}
		user.Role = "admin"
	}
	return user, nil
}

// signupName normalizes a provider-supplied display name for first signup:
// trimmed, and dropped when over domain.MaxNameLen so an oversized provider
// name renders as the email fallback instead of breaking shared views.
func signupName(name string) string {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > domain.MaxNameLen {
		return ""
	}
	return name
}

func (f *Flow) provider(name string) Provider { return f.providers[name] }
