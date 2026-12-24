package web

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// profileDeleteView renders the typed-confirmation page for account deletion.
// Upcoming is the count of stays that still block deletion (0 when unknown).
type profileDeleteView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("profile")
	Section      string // admin sub-nav section key; empty outside admin sections
	PendingCount int    // number of pending items for the nav badge
	Flash        string // short banner text; empty when nothing to report
	FlashClass   string // "success" or "error"
	Upcoming     int64
}

// ProfileDelete serves GET/POST /profile/delete: self-service account
// deletion behind a typed-email confirmation. The service revokes every
// session in the same transaction, so on success the response also clears the
// cookie (the logout pattern) and lands on / with a fixed flash key. A wrong
// email or a blocked account re-renders the page with 422 and never writes.
func (h *Handler) ProfileDelete(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	view := profileDeleteView{User: user, CSRF: h.csrf(r), Active: "profile",
		PendingCount: h.pendingBadge(r)}

	if r.Method == http.MethodPost {
		typed := strings.ToLower(strings.TrimSpace(r.FormValue("confirm_email")))
		if typed != user.Email {
			view.Flash, view.FlashClass = "That address does not match your account.", "error"
			h.fillUpcoming(r, &view)
			h.renderPage(w, "profile_delete", http.StatusUnprocessableEntity, view)
			return
		}
		if err := h.deps.Reservations.DeleteAccount(r.Context(), user.ID); err != nil {
			view.Flash, view.FlashClass = deleteBlockMessage(err), "error"
			h.fillUpcoming(r, &view)
			h.renderPage(w, "profile_delete", http.StatusUnprocessableEntity, view)
			return
		}
		http.SetCookie(w, h.deps.Sessions.ClearCookie())
		redirectHX(w, r, "/?msg=account-deleted")
		return
	}

	h.fillUpcoming(r, &view)
	h.renderPage(w, "profile_delete", http.StatusOK, view)
}

// fillUpcoming loads the count of stays that still block deletion so the page
// can point at /mine. A failed count only hides the hint; the POST re-checks
// inside the deletion transaction anyway.
func (h *Handler) fillUpcoming(r *http.Request, view *profileDeleteView) {
	today := dateOf(time.Now().In(h.deps.Cfg.Location()))
	n, err := h.deps.Store.CountUpcomingByOwner(r.Context(), view.User.ID, today)
	if err != nil {
		slog.Warn("web: count upcoming stays for delete page", "err", err)
		return
	}
	view.Upcoming = n
}

// deleteBlockMessage maps the guards DeleteAccount can reject to page copy.
func deleteBlockMessage(err error) string {
	switch {
	case errors.Is(err, service.ErrActiveStays):
		return "You still have upcoming stays. Cancel them first."
	case errors.Is(err, service.ErrLastAdmin):
		return "You are the last active admin. Promote another admin before deleting this account."
	default:
		return serviceMessage(err)
	}
}
