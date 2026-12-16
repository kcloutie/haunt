// Package httpapi owns routing, the middleware chain, and handler wiring.
// Handlers stay thin: all use cases live in internal/service.
package httpapi

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
	"github.com/kcloutier/haunt/internal/web"
)

// shutdownTimeout bounds the final graceful Shutdown so a stuck connection
// cannot block exit past SIGTERM's grace period.
const shutdownTimeout = 10 * time.Second

// Deps are the collaborators the router needs. Cfg is always required;
// Sessions and Flow are optional (absent in tests that only need /healthz).
type Deps struct {
	Cfg      *config.Config
	Sessions *auth.SessionManager
	Flow     *auth.Flow

	// Dev mounts the dev-mode login form at /login/dev. Nil outside dev mode.
	Dev *auth.DevLogin

	// Reservations and Store together enable the JSON API under /api/v1 and
	// the HTML pages (calendar, request form, login). Nil leaves both sets of
	// routes unregistered.
	Reservations *service.ReservationService
	Store        *store.Store
}

// securityHeaders sets baseline response headers on every route. Styles
// allow inline only in dev mode because the dev login page uses inline
// styles; production keeps style-src 'self' and ships no inline styles.
// Production also sends HSTS: TLS terminates at the hosting proxy, so the
// header is what keeps browsers on HTTPS.
func securityHeaders(dev bool) func(http.Handler) http.Handler {
	csp := "default-src 'self'; script-src 'self'; style-src 'self'; frame-ancestors 'none'"
	if dev {
		csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'"
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h := w.Header()
			h.Set("Content-Security-Policy", csp)
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY") // pre-CSP fallback for old browsers
			h.Set("Referrer-Policy", "same-origin")
			if !dev {
				h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
			}
			next.ServeHTTP(w, r)
		})
	}
}

// Serve runs the HTTP server on ln until ctx is cancelled, then drains.
func Serve(ctx context.Context, deps Deps, ln net.Listener) error {
	srv := &http.Server{
		Handler:           NewRouter(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
	}

	slog.Info("http: draining in-flight requests", "timeout", shutdownTimeout)
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		slog.Error("graceful drain timed out, closing connections", "err", err)
		_ = srv.Close()
	}
	return <-errCh
}

// NewRouter builds the route table. The chain is optional-auth first (attach
// the signed-in user when present), then CSRF on unsafe methods; per-route
// RequireAuth/RequireAdmin gates wrap individual handlers as they land.
func NewRouter(deps Deps) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})

	var handler http.Handler = mux
	if deps.Flow != nil && deps.Sessions != nil {
		// Login endpoints are the brute-force surface; everything else is
		// already session-gated. 20 requests/minute per client IP passes a
		// family behind one cottage NAT with room to spare.
		authLimit := auth.RateLimit(20, time.Minute)
		mountAuth(mux, deps, authLimit)
		if deps.Dev != nil {
			mux.Handle("GET /login/dev", authLimit(deps.Dev))
			mux.Handle("POST /login/dev", authLimit(deps.Dev))
		}
		if deps.Reservations != nil && deps.Store != nil {
			mountAPI(mux, deps)
			web.New(web.Deps{
				Cfg:          deps.Cfg,
				Sessions:     deps.Sessions,
				Flow:         deps.Flow,
				Reservations: deps.Reservations,
				Store:        deps.Store,
			}).Register(mux)
		}

		handler = auth.CSRF(!deps.Cfg.Dev)(handler)
		handler = auth.OptionalAuth(deps.Sessions)(handler)
	}
	return securityHeaders(deps.Cfg.Dev)(handler)
}

// mountAuth registers login begin/callback and logout routes. Flow handlers
// resolve the provider from the {provider} path segment themselves. authLimit
// throttles the two OAuth-facing routes; logout is session-gated already.
func mountAuth(mux *http.ServeMux, deps Deps, authLimit func(http.Handler) http.Handler) {
	mux.Handle("GET /auth/{provider}/begin", authLimit(http.HandlerFunc(deps.Flow.Begin)))
	mux.Handle("GET /auth/{provider}/callback", authLimit(http.HandlerFunc(deps.Flow.Callback)))

	logout := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Sessions.Revoke(r.Context(), r); err != nil {
			slog.Warn("auth: logout revoke", "err", err)
		}
		http.SetCookie(w, deps.Sessions.ClearCookie())
		w.Header().Set("HX-Redirect", "/")
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
	mux.Handle("POST /logout", auth.RequireAuth(deps.Sessions)(logout))
}
