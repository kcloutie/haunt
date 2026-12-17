package web

import (
	"net/http"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
)

// formFields is the request-form state folded under the home calendar. It is
// embedded in homeView so one request_form template renders from either the
// full page or its htmx fragment. Today seeds the date inputs' min attribute
// so past days cannot be picked.
type formFields struct {
	Start string
	End   string
	Note  string
	Error string
	Today string // YYYY-MM-DD; date-input min and JS past-cell floor
}

// CreateRequest handles POST /request. Validation failures re-render the form
// fragment with a 422 so htmx swaps the error in place, keeping the submitted
// values for inline correction. Success re-renders the whole calendar fragment
// (HX-Retarget) so the new pending dates appear on the grid immediately; plain
// browsers get redirected to / with a success flash. Service error messages are
// already user-facing (they only contain dates and limits).
func (h *Handler) CreateRequest(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	start := r.FormValue("start")
	end := r.FormValue("end")
	note := r.FormValue("note")

	_, err := h.deps.Reservations.CreateRequest(r.Context(), user.ID,
		domain.DateRange{Start: start, End: end}, note)

	view, ok := h.buildHomeView(r)
	if !ok {
		http.Error(w, "list reservations", http.StatusInternalServerError)
		return
	}

	if err != nil {
		view.Start, view.End, view.Note = start, end, note // keep values for fixing inline
		view.Error = "Could not submit your request: " + err.Error()
		if isHX(r) {
			h.renderFragment(w, "home", "request_form", http.StatusUnprocessableEntity, view)
			return
		}
		h.renderPage(w, "home", http.StatusUnprocessableEntity, view)
		return
	}

	view.Flash, view.FlashClass = homeFlashMessages["requested"][0], homeFlashMessages["requested"][1]
	if isHX(r) {
		// innerHTML, not outerHTML: the #home-content wrapper lives only in the
		// full page shell, so an outerHTML swap would consume the anchor and
		// every later submit would retarget to a missing element.
		w.Header().Set("HX-Retarget", "#home-content")
		w.Header().Set("HX-Reswap", "innerHTML")
		h.renderFragment(w, "home", "home_content", http.StatusOK, view)
		return
	}
	http.Redirect(w, r, "/?msg=requested", http.StatusSeeOther)
}
