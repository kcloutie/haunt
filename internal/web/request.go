package web

import (
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// formFields is the request-form state shared by the standalone /request page
// and the copy folded under the home calendar. Embedding it in both views lets
// one request_form template render from either. Today seeds the date inputs'
// min attribute so past days cannot be picked.
type formFields struct {
	Start string
	End   string
	Note  string
	Error string
	Today string // YYYY-MM-DD; date-input min and JS past-cell floor
}

type requestView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("request")
	PendingCount int    // number of pending items for the nav badge
	formFields
}

// RequestForm serves GET /request: the blank request form (or an htmx
// fragment of it).
func (h *Handler) RequestForm(w http.ResponseWriter, r *http.Request) {
	view := requestView{User: auth.UserFrom(r.Context()), CSRF: h.csrf(r), Active: "request",
		PendingCount: h.pendingBadge(r), formFields: h.formState()}
	if isHX(r) {
		h.renderFragment(w, "request", "request_form", http.StatusOK, view)
		return
	}
	h.renderPage(w, "request", http.StatusOK, view)
}

// formState seeds a blank request form with today's date for the min attrs.
func (h *Handler) formState() formFields {
	return formFields{Today: dateOf(time.Now().In(h.deps.Cfg.Location()))}
}

// CreateRequest handles POST /request. Validation failures re-render the
// form fragment with a 422 so htmx swaps the error in inline; success
// renders the confirmation fragment for htmx and 303s plain browsers to
// /mine. Service error messages are already user-facing (they only contain
// dates and limits).
func (h *Handler) CreateRequest(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	start := r.FormValue("start")
	end := r.FormValue("end")
	note := r.FormValue("note")

	view := requestView{User: user, CSRF: h.csrf(r), Active: "request",
		PendingCount: h.pendingBadge(r),
		formFields:   formFields{Start: start, End: end, Note: note, Today: dateOf(time.Now().In(h.deps.Cfg.Location()))}}

	created, err := h.deps.Reservations.CreateRequest(r.Context(), user.ID,
		domain.DateRange{Start: start, End: end}, note)
	if err != nil {
		view.Error = "Could not submit your request: " + err.Error()
		if isHX(r) {
			h.renderFragment(w, "request", "request_form", http.StatusUnprocessableEntity, view)
			return
		}
		h.renderPage(w, "request", http.StatusUnprocessableEntity, view)
		return
	}

	if isHX(r) {
		h.renderFragment(w, "request", "request_done", http.StatusOK, created)
		return
	}
	redirectHX(w, r, "/mine")
}
