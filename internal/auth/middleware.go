package auth

import (
	"context"
	"errors"
	"net/http"
	"net/url"

	"github.com/kcloutier/haunt/internal/store"
)

type contextKey int

const userContextKey contextKey = iota

// UserFrom returns the signed-in user attached by middleware, or nil.
func UserFrom(ctx context.Context) *store.User {
	u, _ := ctx.Value(userContextKey).(*store.User)
	return u
}

// OptionalAuth resolves the session cookie when present and attaches the
// user to the request context. Requests without a valid session continue.
func OptionalAuth(sm *SessionManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if user, err := sm.Resolve(r.Context(), r); err == nil {
				r = r.WithContext(context.WithValue(r.Context(), userContextKey, user))
			} else if err != ErrNoSession {
				http.Error(w, "session lookup failed", http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireAuth gates a handler behind a valid session. HTML requests are
// redirected to /login with the original path preserved; /api/ paths get a
// 401 JSON response instead of a redirect.
func RequireAuth(sm *SessionManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, err := sm.Resolve(r.Context(), r)
			if errors.Is(err, ErrNoSession) {
				if isAPIPath(r.URL.Path) {
					http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
					return
				}
				http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
				return
			}
			if err != nil {
				http.Error(w, "session lookup failed", http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), userContextKey, user)))
		})
	}
}

// RequireAdmin gates a handler behind an admin session. Signed-in non-admins
// get 403; anonymous users follow RequireAuth's redirect/401 behavior.
func RequireAdmin(sm *SessionManager) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		gate := RequireAuth(sm)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user := UserFrom(r.Context())
			if user == nil || user.Role != "admin" {
				if isAPIPath(r.URL.Path) {
					http.Error(w, `{"error":"forbidden"}`, http.StatusForbidden)
				} else {
					http.Error(w, "admin access required", http.StatusForbidden)
				}
				return
			}
			next.ServeHTTP(w, r)
		}))
		return gate
	}
}

func isAPIPath(path string) bool { return len(path) >= 5 && path[:5] == "/api/" }
