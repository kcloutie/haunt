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

// devLoginForm is a standalone page (auth cannot import web without an import
// cycle) but links the app stylesheet so it follows the same theme. Inline
// styles are forbidden: the production CSP blocks them. Quick-pick buttons
// post their own single email field, so they live in separate forms from the
// typed-email input. The CSRF middleware guards the unsafe method; the hidden
// field echoes the double-submit token for plain browser posts.
var devLoginForm = template.Must(template.New("dev").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Dev login &middot; Haunt</title>
<link rel="stylesheet" href="/static/app.css">
</head>
<body>
<main class="login-card dev-login">
<h1>Haunt</h1>
<p class="dev-note">Dev mode: no passwords. Emails in the config admin set sign in as admins.</p>
{{if .Error}}<p class="alert error" role="alert">{{.Error}}</p>{{end}}
{{if .Users}}
<div class="dev-users">
  {{range .Users}}<form method="post" action="/login/dev"><input type="hidden" name="csrf_token" value="{{$.CSRF}}"><input type="hidden" name="email" value="{{.Email}}">
  <button type="submit">{{if .Name}}{{.Name}}{{else}}{{.Email}}{{end}}{{if eq .Role "admin"}} (admin){{end}}</button></form>{{end}}
</div>
<p class="hint">or sign in as another email</p>
{{end}}
<form method="post" action="/login/dev" class="dev-email">
  <input type="hidden" name="csrf_token" value="{{.CSRF}}">
  <label>Email<input type="email" name="email" value="{{.Email}}" placeholder="you@example.com" required autofocus></label>
  <label>Name<input type="text" name="name" placeholder="optional, for new accounts"></label>
  <button type="submit">Sign in</button>
</form>
<p class="hint"><a href="/login">Back to normal login</a></p>
</main>
</body>
</html>`))

// devLoginData builds the template data for GET and inline-error re-renders.
// The user list is best-effort: a failed read only hides the quick-pick
// buttons on this dev-only page. Typed email is echoed so a failed submit
// keeps what the user entered.
func (d *DevLogin) devLoginData(r *http.Request, email, errMsg string) map[string]any {
	data := map[string]any{"CSRF": CSRFToken(r), "Email": email, "Error": errMsg}
	users, err := d.store.ListUsers(r.Context())
	if err != nil {
		slog.WarnContext(r.Context(), "dev login quick-pick list failed", "err", err)
		return data
	}
	data["Users"] = users
	return data
}

func (d *DevLogin) render(w http.ResponseWriter, r *http.Request, status int, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := devLoginForm.Execute(w, data); err != nil {
		slog.Error("dev login render", "err", err)
	}
}

// ServeHTTP renders the form on GET and logs in on POST. Invalid input
// re-renders the form with an inline error at 400/403 instead of a bare
// error page.
func (d *DevLogin) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		d.render(w, r, http.StatusOK, d.devLoginData(r, "", ""))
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
		d.render(w, r, http.StatusBadRequest, d.devLoginData(r, r.FormValue("email"), "Enter a valid email address."))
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
		d.render(w, r, http.StatusForbidden, d.devLoginData(r, email, "That account is disabled."))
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
