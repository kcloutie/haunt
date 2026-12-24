// Package web renders the HTML pages: calendar, request form, and the
// owner's reservation list. Handlers stay thin; every use case lives in
// internal/service. Templates are embedded and, under --dev, reloaded from
// disk on each request so edits show up without a restart.
package web

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"strings"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/config"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

//go:embed templates/*.html
var templateFS embed.FS

//go:embed static/htmx.min.js static/app.css static/app.js static/favicon.png
var staticFS embed.FS

// pageNames are the full-page templates; each parses together with layout
// and partials into its own template set so "content" definitions never
// collide.
var pageNames = []string{"login", "home", "mine", "rules", "profile", "profile_delete", "privacy", "terms",
	"admin_queue", "admin_direct_new", "admin_users", "admin_audit", "admin_email", "admin_rules"}

// devTemplateDirs are tried in order when --dev disk reload is on: repo
// root first (go run from the checkout), then the package directory.
var devTemplateDirs = []string{"internal/web/templates", "templates"}

// Deps are the collaborators the pages need. All fields are required; the
// router only mounts web when they are present. Store is used for read-only
// display lookups (owner names); writes go through Reservations.
type Deps struct {
	Cfg          *config.Config
	Sessions     *auth.SessionManager
	Flow         *auth.Flow
	Reservations *service.ReservationService
	Store        *store.Store
}

// Handler serves every HTML page.
type Handler struct {
	deps  Deps
	pages map[string]*template.Template
}

// New builds the page handler. Embedded templates are parsed eagerly so a
// broken template fails at startup, not on first paint.
func New(deps Deps) *Handler {
	pages := make(map[string]*template.Template, len(pageNames))
	for _, name := range pageNames {
		set, err := parseSet(name, func(n string) ([]byte, error) {
			return fs.ReadFile(templateFS, "templates/"+n)
		})
		if err != nil {
			panic("web: embedded template " + name + ": " + err.Error())
		}
		pages[name] = set
	}
	return &Handler{deps: deps, pages: pages}
}

// Register mounts the page routes. The caller wraps them in the shared
// CSRF/OptionalAuth chain; each gated route adds RequireAuth itself.
func (h *Handler) Register(mux *http.ServeMux) {
	gate := auth.RequireAuth(h.deps.Sessions)

	mux.Handle("GET /", gate(http.HandlerFunc(h.Home)))
	mux.Handle("POST /request", gate(http.HandlerFunc(h.CreateRequest)))
	mux.Handle("GET /mine", gate(http.HandlerFunc(h.Mine)))
	mux.Handle("GET /profile", gate(http.HandlerFunc(h.Profile)))
	mux.Handle("POST /profile", gate(http.HandlerFunc(h.Profile)))
	mux.Handle("GET /profile/delete", gate(http.HandlerFunc(h.ProfileDelete)))
	mux.Handle("POST /profile/delete", gate(http.HandlerFunc(h.ProfileDelete)))
	mux.Handle("GET /rules", gate(http.HandlerFunc(h.RulesPage)))
	mux.Handle("POST /reservations/{id}/cancel", gate(http.HandlerFunc(h.Cancel)))
	mux.Handle("POST /reservations/{id}/delete", gate(http.HandlerFunc(h.DeleteOwn)))

	// Admin pages: RequireAuth first (anonymous users get the login redirect),
	// then the role check.
	adminPage := func(fn http.HandlerFunc) http.Handler { return gate(h.AdminGate(fn)) }
	mux.Handle("GET /admin/queue", adminPage(h.Queue))
	mux.Handle("POST /admin/queue/{id}", adminPage(h.QueueDecision))
	mux.Handle("GET /admin/reservations/new", adminPage(h.DirectNew))
	mux.Handle("POST /admin/reservations/new", adminPage(h.DirectCreate))
	mux.Handle("GET /admin/users", adminPage(h.Users))
	mux.Handle("POST /admin/users/{id}", adminPage(h.UserAction))
	mux.Handle("GET /admin/audit", adminPage(h.Audit))
	mux.Handle("GET /admin/email", adminPage(h.EmailStatus))
	mux.Handle("GET /admin/rules", adminPage(h.AdminRules))
	mux.Handle("POST /admin/rules", adminPage(h.AdminRulesUpdate))

	// Public: login page, legal pages (login providers require these to be
	// reachable without a session), and static assets.
	mux.HandleFunc("GET /login", h.Login)
	mux.HandleFunc("GET /privacy", h.Privacy)
	mux.HandleFunc("GET /terms", h.Terms)
	mux.Handle("GET /static/", h.static())
	// Clients that ignore <link rel="icon"> (crawlers, some Meta tooling)
	// request /favicon.ico; redirect it to the embedded PNG so it never falls
	// through to the gated "/".
	mux.Handle("GET /favicon.ico", http.RedirectHandler("/static/favicon.png", http.StatusMovedPermanently))
}

// static serves the embedded assets with a short cache outside dev mode.
func (h *Handler) static() http.Handler {
	fileServer := http.FileServerFS(mustSub(staticFS, "static"))
	maxAge := "max-age=3600"
	if h.deps.Cfg.Dev {
		maxAge = "no-cache"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "public, "+maxAge)
		http.StripPrefix("/static/", fileServer).ServeHTTP(w, r)
	})
}

// parseSet builds one page's template set: layout + partials + the page.
func parseSet(page string, read func(name string) ([]byte, error)) (*template.Template, error) {
	t := template.New("layout").Funcs(template.FuncMap{
		"add":        func(a, b int) int { return a + b },
		"sub":        func(a, b int) int { return a - b },
		"humanrange": humanRange,
		"daycount":   dayCount,
		"ruleshtml":  rulesHTML,
	})
	for _, name := range []string{"layout.html", "partials.html", page + ".html"} {
		src, err := read(name)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", name, err)
		}
		if _, err := t.Parse(string(src)); err != nil {
			return nil, fmt.Errorf("parse %s: %w", name, err)
		}
	}
	return t, nil
}

// set returns the template set for a page, reloading from disk per request
// under --dev (falling back to the embedded copy on any read error).
func (h *Handler) set(page string) *template.Template {
	if !h.deps.Cfg.Dev {
		return h.pages[page]
	}
	for _, dir := range devTemplateDirs {
		set, err := parseSet(page, func(n string) ([]byte, error) {
			return os.ReadFile(dir + "/" + n)
		})
		if err == nil {
			return set
		}
	}
	slog.Debug("web: dev template reload from disk failed; using embedded templates")
	return h.pages[page]
}

// renderPage executes the full layout. Every view struct passed here must
// carry the layout's shared fields (Active, Section, PendingCount); a missing
// field errors mid-render after headers are sent.
func (h *Handler) renderPage(w http.ResponseWriter, page string, status int, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := h.set(page).ExecuteTemplate(w, "layout", data); err != nil {
		slog.Error("web: render page", "page", page, "err", err)
	}
}

// renderFragment executes one partial for an htmx swap.
func (h *Handler) renderFragment(w http.ResponseWriter, page, tmpl string, status int, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := h.set(page).ExecuteTemplate(w, tmpl, data); err != nil {
		slog.Error("web: render fragment", "template", tmpl, "err", err)
	}
}

// isHX reports whether the request came from htmx.
func isHX(r *http.Request) bool { return r.Header.Get("HX-Request") == "true" }

// pendingBadge is the nav badge count for admins; zero for everyone else and
// on lookup failure, since the badge is cosmetic and must never fail a page.
func (h *Handler) pendingBadge(r *http.Request) int {
	user := auth.UserFrom(r.Context())
	if user == nil || user.Role != "admin" {
		return 0
	}
	n, err := h.deps.Store.CountPending(r.Context())
	if err != nil {
		slog.Warn("web: count pending for nav badge", "err", err)
		return 0
	}
	return n
}

// csrf returns the request's CSRF token for hidden form fields.
func (h *Handler) csrf(r *http.Request) string { return auth.CSRFToken(r) }

// redirectHX sends htmx requests to a full page navigation and browsers to
// a plain 303.
func redirectHX(w http.ResponseWriter, r *http.Request, to string) {
	if isHX(r) {
		w.Header().Set("HX-Redirect", to)
	}
	http.Redirect(w, r, to, http.StatusSeeOther)
}

func mustSub(f embed.FS, dir string) fs.FS {
	sub, err := fs.Sub(f, dir)
	if err != nil {
		panic("web: embed sub " + dir + ": " + err.Error())
	}
	return sub
}

// providerLabels maps provider names to login-button text.
var providerLabels = map[string]string{
	"google":   "Google",
	"entra":    "Microsoft Entra",
	"github":   "GitHub",
	"facebook": "Facebook",
}

func providerLabel(name string) string {
	if l, ok := providerLabels[name]; ok {
		return l
	}
	return strings.ToUpper(name[:1]) + name[1:]
}
