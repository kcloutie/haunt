package web

import (
	"net/http"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/store"
)

type profileView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("profile")
	Section      string // admin sub-nav section key; empty outside admin sections
	PendingCount int    // number of pending items for the nav badge
	Name         string // form value: what was typed on retry, stored name otherwise
	Flash        string // short banner text; empty when nothing to report
	FlashClass   string // "success" or "error"
	Error        string // inline validation message; empty when the form is clean
}

// Profile serves GET/POST /profile: the viewer edits their own display name.
// Validation lives in service.SetName; a rejected POST re-renders the form
// with 422 and keeps the typed text (the same pattern as CreateRequest), so
// only the message changes, never what the user wrote. Success redirects with
// a fixed flash key so a refresh cannot resubmit the change.
func (h *Handler) Profile(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	view := profileView{User: user, CSRF: h.csrf(r), Active: "profile",
		PendingCount: h.pendingBadge(r), Name: user.Name}

	if r.Method == http.MethodPost {
		typed := r.FormValue("name")
		view.Name = typed
		if _, err := h.deps.Reservations.SetName(r.Context(), user.ID, user.ID, typed); err != nil {
			view.Error = serviceMessage(err)
			h.renderPage(w, "profile", http.StatusUnprocessableEntity, view)
			return
		}
		redirectHX(w, r, "/profile?msg=renamed")
		return
	}

	if f, ok := flashMessages[r.URL.Query().Get("msg")]; ok {
		view.Flash, view.FlashClass = f[0], f[1]
	}
	h.renderPage(w, "profile", http.StatusOK, view)
}
