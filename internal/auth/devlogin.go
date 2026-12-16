package auth

import (
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strings"

	"github.com/kcloutier/haunt/internal/store"
)

// DevLogin is a dev-mode-only login that skips OAuth: it creates (or reuses)
// the user for a typed email and issues a session directly. New accounts get
// role user; the config admin list still promotes, so dev mode alone never
// mints admins. Every login is audited as user.dev_login.
type DevLogin struct {
	store    *store.Store
	sessions *SessionManager
	admins   map[string]bool
}

// NewDevLogin builds the handler. admins is the lowercased bootstrap set.
func NewDevLogin(s *store.Store, sm *SessionManager, admins []string) *DevLogin {
	set := make(map[string]bool, len(admins))
	for _, a := range admins {
		set[strings.ToLower(strings.TrimSpace(a))] = true
	}
	return &DevLogin{store: s, sessions: sm, admins: set}
}

var devLoginForm = template.Must(template.New("dev").Parse(`<!doctype html>
<html><head><title>Haunt dev login</title></head>
<body style="font-family:sans-serif;max-width:24rem;margin:4rem auto">
<h1>DEV MODE login</h1>
<form method="post" action="/login/dev">
<input type="hidden" name="csrf_token" value="{{.CSRF}}">
<p><label>Email<br><input name="email" type="email" required autofocus></label></p>
<p><label>Name<br><input name="name"></label></p>
<button type="submit">Sign in</button>
</form>
<p><small>No OAuth needed in dev mode. Emails listed in the config admin set
sign in as admins.</small></p>
</body></html>`))

// ServeHTTP renders the form on GET and logs in on POST. The CSRF middleware
// guards the unsafe method; the hidden form field echoes the double-submit
// token for plain (non-htmx) browser posts.
func (d *DevLogin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if err := devLoginForm.Execute(w, struct{ CSRF string }{CSRFToken(r)}); err != nil {
			slog.Error("dev login: render", "err", err)
		}
	case http.MethodPost:
		d.login(w, r)
	default:
		w.Header().Set("Allow", "GET, POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (d *DevLogin) login(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	email := strings.ToLower(strings.TrimSpace(r.FormValue("email")))
	if email == "" || !strings.Contains(email, "@") {
		http.Error(w, "email is required", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	user, err := d.store.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		name := strings.TrimSpace(r.FormValue("name"))
		if name == "" {
			name = email
		}
		user, err = d.store.CreateUser(ctx, email, name, "", "user")
	}
	if err != nil {
		slog.Error("dev login: user lookup", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	if user.Disabled {
		http.Error(w, "account disabled", http.StatusForbidden)
		return
	}

	if d.admins[email] && user.Role != "admin" {
		if err := d.store.SetUserRole(ctx, user.ID, "admin"); err != nil {
			slog.Error("dev login: promote", "err", err)
			http.Error(w, "login failed", http.StatusInternalServerError)
			return
		}
		user.Role = "admin"
	}

	if err := d.store.CreateAudit(ctx, &user.ID, "user.dev_login", "user", user.ID, "{}"); err != nil {
		slog.Error("dev login: audit", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}

	cookie, err := d.sessions.Issue(ctx, user.ID)
	if err != nil {
		slog.Error("dev login: session", "err", err)
		http.Error(w, "login failed", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, cookie)
	slog.Info("dev login", "email", email, "user_id", user.ID)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}
