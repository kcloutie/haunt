package web

import (
	"net/http"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/store"
)

// legalView carries only the layout's shared fields; the privacy and terms
// bodies are static template text, so there is nothing else to pass.
type legalView struct {
	User         *store.User // set by OptionalAuth when already signed in
	CSRF         string
	Active       string // nav tab key; empty on legal pages (not in the top nav)
	Section      string // admin sub-nav section key; always empty here
	PendingCount int    // nav badge field parity; nonzero only for a signed-in admin
}

// Privacy serves the public GET /privacy page. Login providers require a
// reachable privacy policy (and account-deletion instructions, anchored at
// #deletion) before review, so the page must render for anonymous visitors.
func (h *Handler) Privacy(w http.ResponseWriter, r *http.Request) {
	view := legalView{User: auth.UserFrom(r.Context()), CSRF: h.csrf(r), PendingCount: h.pendingBadge(r)}
	h.renderPage(w, "privacy", http.StatusOK, view)
}

// Terms serves the public GET /terms page: the account/service agreement,
// distinct from the editable house rules guests acknowledge per request.
func (h *Handler) Terms(w http.ResponseWriter, r *http.Request) {
	view := legalView{User: auth.UserFrom(r.Context()), CSRF: h.csrf(r), PendingCount: h.pendingBadge(r)}
	h.renderPage(w, "terms", http.StatusOK, view)
}
