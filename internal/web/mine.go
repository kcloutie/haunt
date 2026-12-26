package web

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

type mineView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("mine")
	Section      string // admin sub-nav section key; empty outside admin sections
	PendingCount int    // number of pending items for the nav badge
	Rows         []resRow
	Flash        string // short banner text; empty when nothing to report
	FlashClass   string // "success" or "error"
}

// nameUpdatedMsg is the success banner after a display-name change, shown
// both by the profile form's flash key and the admin override.
const nameUpdatedMsg = "Display name updated."

// flashMessages maps ?msg= keys to banner text. Only these fixed strings are
// ever rendered, so the query parameter cannot inject content.
var flashMessages = map[string][2]string{
	"cancelled": {"Reservation cancelled.", "success"},
	"deleted":   {"Reservation deleted.", "success"},
	"renamed":   {nameUpdatedMsg, "success"},
}

// Mine serves GET /mine: the viewer's own reservations with per-row actions.
func (h *Handler) Mine(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	own, err := h.deps.Reservations.ListVisible(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "list reservations", http.StatusInternalServerError)
		return
	}

	loc := h.deps.Cfg.Location()
	today := dateOf(time.Now().In(loc))

	// Decision cells name the admin who decided, so resolve display names.
	names, err := h.userNames(r.Context())
	if err != nil {
		names = map[int64]string{}
	}

	view := mineView{User: user, CSRF: h.csrf(r), Active: "mine", PendingCount: h.pendingBadge(r),
		Rows: toMineRows(own, user.ID, today, names)}
	if f, ok := flashMessages[r.URL.Query().Get("msg")]; ok {
		view.Flash, view.FlashClass = f[0], f[1]
	}

	if isHX(r) {
		h.renderFragment(w, "mine", "mine_list", http.StatusOK, view)
		return
	}
	h.renderPage(w, "mine", http.StatusOK, view)
}

// toMineRows keeps only the viewer's own reservations and sets per-row action
// buttons following the owner rules in service.Cancel and service.Delete.
func toMineRows(res []store.Reservation, viewerID int64, today string, names map[int64]string) []resRow {
	rows := make([]resRow, 0, len(res))
	for _, rv := range res {
		if rv.OwnerID != viewerID {
			continue // /mine is the owner view; other people's rows live on /
		}
		row := resRow{
			ID:        rv.ID,
			Start:     rv.Range.Start,
			End:       rv.Range.End,
			Dates:     humanRange(rv.Range.Start, rv.Range.End),
			Days:      dayCount(rv.Range.Start, rv.Range.End),
			Rel:       relDay(rv.Range.Start, today),
			Status:    string(rv.Status),
			Note:      rv.Note,
			Requested: rv.RequestedAt.Format("Jan 2, 2006"),
			Decision:  decisionText(rv, names),
			IsMine:    true,
			Past:      rv.Range.End < today,
		}
		switch rv.Status {
		case domain.StatusPending:
			row.CanCancel = true
		case domain.StatusApproved:
			// Owners may cancel only while the start is strictly future.
			row.CanCancel = row.Start > today
		default:
			row.CanDelete = true // terminal rows are owner-deletable
		}
		rows = append(rows, row)
	}
	return rows
}

// decisionText fills the Decision column: pending rows await review, decided
// rows name the actor (already public via calendar owner names) and the date.
// An empty string means nothing is known, which the template renders as "-".
func decisionText(rv store.Reservation, names map[int64]string) string {
	if rv.Status == domain.StatusPending {
		return "awaiting review"
	}
	var parts []string
	if rv.DecidedBy != nil {
		if name, ok := names[*rv.DecidedBy]; ok && name != "" {
			parts = append(parts, "by "+name)
		}
	}
	if rv.DecidedAt != nil {
		parts = append(parts, rv.DecidedAt.Format("Jan 2, 2006"))
	}
	return strings.Join(parts, ", ")
}

// Cancel handles POST /reservations/{id}/cancel. Success 303s back to /mine
// with a flash; failure re-renders the list with an error banner.
func (h *Handler) Cancel(w http.ResponseWriter, r *http.Request) {
	h.mutate(w, r, "cancel", func(resID int64) error {
		_, err := h.deps.Reservations.Cancel(r.Context(), auth.UserFrom(r.Context()).ID, resID)
		return err
	}, "cancelled")
}

// DeleteOwn handles POST /reservations/{id}/delete. Owners delete their own
// terminal rows; admins additionally erase other people's terminal rows, but
// only after a server-rendered confirmation step (mirrors the queue's forced
// approval): the first POST renders a dialog on /, and only a resubmit with
// confirm=1 reaches service.Delete.
func (h *Handler) DeleteOwn(w http.ResponseWriter, r *http.Request) {
	resID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	user := auth.UserFrom(ctx)

	rv, err := h.deps.Reservations.Get(ctx, user.ID, resID)
	if err != nil {
		h.renderMineError(w, r, actionError("delete", err))
		return
	}
	foreign := rv.OwnerID != user.ID
	if foreign && r.FormValue("confirm") != "1" {
		// service.Get hid rows the viewer may not see, so a foreign row here
		// means an admin. Live rows fall through to Delete's state check; only
		// deletable (terminal) rows earn the confirmation dialog.
		if rv.Status.IsTerminal() {
			h.renderDeleteConfirm(w, r, rv)
			return
		}
	}
	if err := h.deps.Reservations.Delete(ctx, user.ID, resID); err != nil {
		h.renderMineError(w, r, actionError("delete", err))
		return
	}
	dest := "/mine?msg=deleted"
	if foreign {
		dest = "/?msg=deleted" // the row was listed on /, not /mine
	}
	redirectHX(w, r, dest)
}

// renderDeleteConfirm re-renders the calendar page with a dialog naming the
// foreign terminal row about to be erased, answering 409 so automated clients
// must resubmit with confirm=1 (see renderQueueConflict for the same pattern).
func (h *Handler) renderDeleteConfirm(w http.ResponseWriter, r *http.Request, rv *store.Reservation) {
	view, ok := h.buildHomeView(r)
	if !ok {
		http.Error(w, "list reservations", http.StatusInternalServerError)
		return
	}
	view.ConfirmDelete = &deleteConfirm{
		ID:     rv.ID,
		Dates:  humanRange(rv.Range.Start, rv.Range.End),
		Owner:  h.ownerNames(r.Context(), []store.Reservation{*rv})[rv.OwnerID],
		Status: string(rv.Status),
	}
	if isHX(r) {
		h.renderFragment(w, "home", "home_content", http.StatusConflict, view)
		return
	}
	h.renderPage(w, "home", http.StatusConflict, view)
}

// mutate runs one owner action on {id} and re-renders /mine either way.
func (h *Handler) mutate(w http.ResponseWriter, r *http.Request, action string, fn func(int64) error, flashKey string) {
	resID, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.Error(w, "bad id", http.StatusBadRequest)
		return
	}
	if err := fn(resID); err != nil {
		h.renderMineError(w, r, actionError(action, err))
		return
	}
	redirectHX(w, r, "/mine?msg="+flashKey)
}

// actionError turns a service failure into banner text. Unknown errors are
// logged and reported generically so internals never reach the browser.
func actionError(action string, err error) string {
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "That reservation no longer exists."
	case errors.Is(err, domain.ErrNotOwner):
		return "You can only change your own reservations."
	case errors.Is(err, domain.ErrBadTransition):
		return "That reservation can no longer be " + action + "d."
	case errors.Is(err, domain.ErrCancelTooLate):
		return "An approved stay can only be cancelled before it starts."
	default:
		return "Could not " + action + " the reservation. Try again."
	}
}

// renderMineError re-renders the /mine list with an error banner (fragment
// for htmx, full page otherwise).
func (h *Handler) renderMineError(w http.ResponseWriter, r *http.Request, msg string) {
	user := auth.UserFrom(r.Context())
	own, err := h.deps.Reservations.ListVisible(r.Context(), user.ID)
	if err != nil {
		http.Error(w, "list reservations", http.StatusInternalServerError)
		return
	}
	today := dateOf(time.Now().In(h.deps.Cfg.Location()))
	names, err := h.userNames(r.Context())
	if err != nil {
		names = map[int64]string{}
	}
	view := mineView{
		User:         user,
		CSRF:         h.csrf(r),
		Active:       "mine",
		PendingCount: h.pendingBadge(r),
		Rows:         toMineRows(own, user.ID, today, names),
		Flash:        msg,
		FlashClass:   "error",
	}
	if isHX(r) {
		h.renderFragment(w, "mine", "mine_list", http.StatusUnprocessableEntity, view)
		return
	}
	h.renderPage(w, "mine", http.StatusUnprocessableEntity, view)
}
