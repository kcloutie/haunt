package web

import (
	"fmt"
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/store"
)

// rulesView renders GET /rules: the current house-rules text, readable by
// any signed-in user. Admins additionally get a link to the edit page.
type rulesView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("" keeps no tab lit)
	Section      string // admin sub-nav section key; empty outside admin sections
	PendingCount int
	Body         string
	Version      int64
	UpdatedAt    time.Time
}

// RulesPage serves GET /rules.
func (h *Handler) RulesPage(w http.ResponseWriter, r *http.Request) {
	rules, err := h.deps.Reservations.Rules(r.Context())
	if err != nil {
		http.Error(w, "load rules", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, "rules", http.StatusOK, rulesView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		PendingCount: h.pendingBadge(r),
		Body:         rules.Body,
		Version:      rules.Version,
		UpdatedAt:    rules.UpdatedAt.In(h.deps.Cfg.Location()),
	})
}

// adminRulesView renders GET/POST /admin/rules: the editable body plus the
// version it was loaded at, so admins see what they are superseding. Error is
// set only when a save was rejected; the submitted text survives the retry.
type adminRulesView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("admin")
	Section      string // admin sub-nav section key ("rules")
	PendingCount int
	Body         string
	Version      int64
	UpdatedAt    time.Time
	Error        string
}

// AdminRules serves GET /admin/rules.
func (h *Handler) AdminRules(w http.ResponseWriter, r *http.Request) {
	rules, err := h.deps.Reservations.Rules(r.Context())
	if err != nil {
		http.Error(w, "load rules", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, "admin_rules", http.StatusOK, h.adminRulesView(r, rules, ""))
}

// AdminRulesUpdate handles POST /admin/rules. Saving bumps the version, so
// pending reservations that acknowledged the old text get flagged in the
// queue and must re-acknowledge before approval. Rejected saves (empty or
// too long) re-render the form with 422 and keep the typed text.
func (h *Handler) AdminRulesUpdate(w http.ResponseWriter, r *http.Request) {
	body := r.FormValue("body")
	admin := auth.UserFrom(r.Context())

	rules, err := h.deps.Reservations.UpdateRules(r.Context(), admin.ID, body)
	if err != nil {
		// The failed save changed nothing, so the current row still carries
		// the live version; only the body is replaced with what was typed.
		cur, cerr := h.deps.Reservations.Rules(r.Context())
		if cerr != nil {
			cur = &store.Rules{}
		}
		cur.Body = body
		h.renderPage(w, "admin_rules", http.StatusUnprocessableEntity,
			h.adminRulesView(r, cur, serviceMessage(err)))
		return
	}
	h.adminFlash(w, r, "/admin/rules", "success",
		fmt.Sprintf("House rules updated (version %d).", rules.Version))
}

// adminRulesView folds a rules row plus optional error into the edit view.
func (h *Handler) adminRulesView(r *http.Request, rules *store.Rules, errMsg string) adminRulesView {
	return adminRulesView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "rules",
		PendingCount: h.pendingBadge(r),
		Body:         rules.Body,
		Version:      rules.Version,
		UpdatedAt:    rules.UpdatedAt.In(h.deps.Cfg.Location()),
		Error:        errMsg,
	}
}
