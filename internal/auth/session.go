// Package auth implements authentication: server-side sessions stored in
// SQLite, OAuth login for Google/Entra ID/GitHub (plus a dev-only provider),
// and the HTTP middleware that resolves the signed-in user.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

// SessionCookieName is the browser cookie holding the session token.
const SessionCookieName = "haunt_session"

// ErrNoSession means the request carries no valid session: missing, forged,
// expired, revoked cookie, or a disabled account.
var ErrNoSession = errors.New("no valid session")

// SessionManager issues and validates cookie-backed sessions with a sliding
// window refreshed on every successful resolve.
type SessionManager struct {
	store  *store.Store
	ttl    time.Duration
	secure bool // set the Secure cookie flag (off only for dev on loopback)
}

// NewSessionManager builds a manager. ttl is the sliding window length;
// secure should be true unless serving dev mode over plain HTTP on loopback.
func NewSessionManager(s *store.Store, ttl time.Duration, secure bool) *SessionManager {
	return &SessionManager{store: s, ttl: ttl, secure: secure}
}

// Secure reports whether cookies carry the Secure flag.
func (m *SessionManager) Secure() bool { return m.secure }

// hashToken maps a raw cookie value to its storage key.
func hashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// Issue creates a session for userID and returns the cookie to set. The raw
// token exists only in the cookie; the database stores its SHA-256 hash.
func (m *SessionManager) Issue(ctx context.Context, userID int64) (*http.Cookie, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return nil, fmt.Errorf("session token: %w", err)
	}
	raw := hex.EncodeToString(buf)

	if err := m.store.CreateSession(ctx, hashToken(raw), userID, time.Now().Add(m.ttl)); err != nil {
		return nil, err
	}
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    raw,
		Path:     "/",
		HttpOnly: true,
		Secure:   m.secure,
		SameSite: http.SameSiteLaxMode,
	}, nil
}

// Resolve returns the user for the request's session cookie, refreshing the
// sliding window. ErrNoSession covers every invalid state; expired rows are
// deleted on sight.
func (m *SessionManager) Resolve(ctx context.Context, r *http.Request) (*store.User, error) {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil, ErrNoSession
	}
	hash := hashToken(c.Value)

	user, expiresAt, err := m.store.GetSessionUser(ctx, hash)
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNoSession
	}
	if err != nil {
		return nil, err
	}
	if time.Now().After(expiresAt) || user.Disabled {
		// Expired or disabled mid-session: revoke and treat as signed out.
		if delErr := m.store.DeleteSession(ctx, hash); delErr != nil && !errors.Is(delErr, store.ErrNotFound) {
			return nil, delErr
		}
		return nil, ErrNoSession
	}
	if err := m.store.TouchSession(ctx, hash, time.Now().Add(m.ttl)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	return user, nil
}

// Revoke deletes the session carried by the request (logout). A missing or
// invalid cookie is not an error.
func (m *SessionManager) Revoke(ctx context.Context, r *http.Request) error {
	c, err := r.Cookie(SessionCookieName)
	if err != nil || c.Value == "" {
		return nil
	}
	if err := m.store.DeleteSession(ctx, hashToken(c.Value)); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// RevokeAllForUser logs a user out everywhere (disable, role changes).
func (m *SessionManager) RevokeAllForUser(ctx context.Context, userID int64) (int64, error) {
	return m.store.DeleteSessionsByUser(ctx, userID)
}

// PurgeExpired deletes expired sessions; called by the maintenance loop.
func (m *SessionManager) PurgeExpired(ctx context.Context) (int64, error) {
	return m.store.DeleteExpiredSessions(ctx, time.Now())
}

// ClearCookie returns an expired cookie that browsers will drop.
func (m *SessionManager) ClearCookie() *http.Cookie {
	return &http.Cookie{
		Name:     SessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   m.secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
	}
}
