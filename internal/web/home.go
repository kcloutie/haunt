package web

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

const dateLayout = "2006-01-02"

// dateOf formats an instant as the canonical YYYY-MM-DD string. Canonical
// strings compare correctly with plain < and >, which is how day coverage
// and "future" checks are done throughout the web layer.
func dateOf(t time.Time) string { return t.Format(dateLayout) }

var weekdayNames = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

// dayCell is one calendar square. State is "", "pending", or "approved";
// approved wins when both cover the day (a conflict awaiting an admin).
// Names carries per-status occupant labels so the template renders colored
// pills instead of one flat tooltip string. Past days are not selectable.
// Label is the long human date for screen readers; Focus marks the single
// roving-tabindex anchor of each month grid.
type dayCell struct {
	Date    string
	Day     int
	InMonth bool
	IsToday bool
	Past    bool
	State   string
	Names   []cellName
	Label   string
	Focus   bool
}

// cellName is one name pill inside a day cell.
type cellName struct {
	Name   string
	Status string // "approved" or "pending"
	Mine   bool   // the viewer's own stay, rendered as "You"
}

// resRow is one row of a reservation table. CanCancel is set only on owner
// views (/mine). CanDelete marks rows the viewer may erase: owners' terminal
// rows on /mine, and on shared tables every terminal row for admins. Dates
// and Days are precomputed display strings; Start/End stay canonical for
// tooltips and form values.
type resRow struct {
	ID        int64
	Start     string
	End       string
	Dates     string // human range, e.g. "Sat, Jan 2 → Mon, Jan 4, 2027"
	Days      int
	Rel       string // "in 4 days"/"yesterday"; "" when far away
	Status    string
	OwnerName string
	Note      string
	Requested string // when the guest submitted, e.g. "Dec 12, 2026"
	Decision  string // who decided and when; "awaiting review" while pending
	IsMine    bool
	Past      bool
	CanCancel bool
	CanDelete bool
}

// monthView is one rendered calendar month: its heading plus six weeks.
// The page shows a single month at a time; the arrows in home.html move
// between months.
type monthView struct {
	Label string // "June 2027"
	Weeks [][]dayCell
}

type homeView struct {
	User          *store.User
	CSRF          string
	Active        string // nav tab key ("calendar")
	Section       string // admin sub-nav section key; empty outside admin sections
	Months        []monthView
	Flash         string // short banner text; empty when nothing to report
	FlashClass    string // "success" or "error"
	PrevMonth     string // YYYY-MM for the nav links
	NextMonth     string
	WeekdayNames  []string
	Reservations  []resRow
	IsAdmin       bool // shared tables offer admins delete buttons on terminal rows
	ConfirmDelete *deleteConfirm
	MaxSpan       int // domain.MaxRangeDays; the JS clamps drag to this
	PendingCount  int // number of pending items for the nav badge
	formFields        // the request form folded under the calendar
}

// deleteConfirm names the foreign terminal row whose deletion an admin must
// confirm on a server-rendered dialog before service.Delete runs (see
// Handler.renderDeleteConfirm).
type deleteConfirm struct {
	ID     int64
	Dates  string // human range, e.g. "Sat, Jan 2 → Mon, Jan 4, 2027"
	Owner  string // display name of the guest whose row is at stake
	Status string // "rejected" or "cancelled"; only terminal rows confirm
}

// homeFlashMessages maps ?msg= keys to banner text on the calendar page. Only
// these fixed strings are ever rendered, so the query parameter cannot inject
// content.
var homeFlashMessages = map[string][2]string{
	"requested":       {"Request sent. You'll hear back once it's decided.", "success"},
	"deleted":         {"Reservation deleted.", "success"},
	"account-deleted": {"Your account has been deleted.", "success"},
}

// Home serves GET /: month calendar plus the list of visible reservations.
// ?month=YYYY-MM picks the month; invalid or missing values show today's.
func (h *Handler) Home(w http.ResponseWriter, r *http.Request) {
	view, ok := h.buildHomeView(r)
	if !ok {
		http.Error(w, "list reservations", http.StatusInternalServerError)
		return
	}
	if msg, ok := homeFlashMessages[r.URL.Query().Get("msg")]; ok {
		view.Flash, view.FlashClass = msg[0], msg[1]
	}
	if isHX(r) {
		h.renderFragment(w, "home", "home_content", http.StatusOK, view)
		return
	}
	h.renderPage(w, "home", http.StatusOK, view)
}

// buildHomeView assembles the calendar page (or its htmx fragment): one month
// of pending-aware shading plus an empty request form folded underneath.
// CreateRequest re-renders it on success so the calendar shows the new pending
// dates immediately. The bool is false when the reservation list fails and the
// caller must answer 500.
func (h *Handler) buildHomeView(r *http.Request) (homeView, bool) {
	user := auth.UserFrom(r.Context())
	ctx := r.Context()

	visible, err := h.deps.Reservations.ListVisible(ctx, user.ID)
	if err != nil {
		return homeView{}, false
	}
	rules, err := h.deps.Reservations.Rules(ctx)
	if err != nil {
		return homeView{}, false
	}

	loc := h.deps.Cfg.Location()
	today := dateOf(time.Now().In(loc))
	year, month := monthParam(r, today)

	names := h.ownerNames(ctx, visible)
	isAdmin := user.Role == "admin"
	first := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	view := homeView{
		User:         user,
		CSRF:         h.csrf(r),
		Active:       "calendar",
		Months:       []monthView{buildMonth(first, today, visible, names, user.ID)},
		WeekdayNames: weekdayNames,
		Reservations: toRows(visible, user.ID, isAdmin, today, names),
		IsAdmin:      isAdmin,
		MaxSpan:      domain.MaxRangeDays,
		PendingCount: h.pendingBadge(r),
		formFields: formFields{
			Today:        today,
			RulesBody:    rules.Body,
			RulesVersion: rules.Version,
			Conflicts:    conflictJSON(visible, names),
		},
	}
	view.PrevMonth = first.AddDate(0, -1, 0).Format("2006-01")
	view.NextMonth = first.AddDate(0, 1, 0).Format("2006-01")
	return view, true
}

// monthParam parses ?month=YYYY-MM, defaulting to the month of today.
func monthParam(r *http.Request, today string) (int, time.Month) {
	if m := r.URL.Query().Get("month"); len(m) == 7 {
		if t, err := time.Parse("2006-01", m); err == nil {
			return t.Year(), t.Month()
		}
	}
	t, err := time.Parse(dateLayout, today)
	if err != nil {
		t = time.Now().UTC()
	}
	return t.Year(), t.Month()
}

// buildMonth lays out six Monday-start weeks for the month containing first.
// Canonical YYYY-MM-DD strings compare correctly, so coverage and past-day
// checks are plain string comparisons. Approved names sort before pending ones
// in a cell so a settled day reads as settled first; the viewer's own stays
// are flagged for the template to render as "You". The first selectable day
// (today when it falls in this month) carries Focus so the grid has exactly
// one roving-tabindex anchor for keyboard users.
func buildMonth(first time.Time, today string, res []store.Reservation, names map[int64]string, viewer int64) monthView {
	year, month := first.Year(), first.Month()
	gridStart := first.AddDate(0, 0, -int((first.Weekday()+6)%7)) // back to Monday

	weeks := make([][]dayCell, 6)
	focused := false
	for wk := range weeks {
		row := make([]dayCell, 7)
		for d := range row {
			day := gridStart.AddDate(0, 0, wk*7+d)
			ds := day.Format(dateLayout)

			var approved, pending []cellName
			for i := range res {
				rv := &res[i]
				if rv.Range.Start > ds || ds > rv.Range.End {
					continue
				}
				cn := cellName{Name: names[rv.OwnerID], Status: string(rv.Status), Mine: rv.OwnerID == viewer}
				switch rv.Status {
				case domain.StatusApproved:
					approved = append(approved, cn)
				case domain.StatusPending:
					pending = append(pending, cn)
				}
			}
			cell := dayCell{
				Date:    ds,
				Day:     day.Day(),
				InMonth: day.Month() == month && day.Year() == year,
				IsToday: ds == today,
				Past:    ds < today,
				Names:   append(approved, pending...),
				Label:   day.Format("Monday, January 2, 2006"),
			}
			switch {
			case len(approved) > 0:
				cell.State = "approved"
			case len(pending) > 0:
				cell.State = "pending"
			}
			if cell.InMonth && !cell.Past && !focused {
				cell.Focus = true
				focused = true
			}
			row[d] = cell
		}
		weeks[wk] = row
	}
	return monthView{Label: first.Format("January 2006"), Weeks: weeks}
}

// toRows converts reservations (already visibility-filtered) into table rows.
func toRows(res []store.Reservation, viewerID int64, isAdmin bool, today string, names map[int64]string) []resRow {
	rows := make([]resRow, 0, len(res))
	for _, rv := range res {
		rows = append(rows, resRow{
			ID:        rv.ID,
			Start:     rv.Range.Start,
			End:       rv.Range.End,
			Dates:     humanRange(rv.Range.Start, rv.Range.End),
			Days:      dayCount(rv.Range.Start, rv.Range.End),
			Rel:       relDay(rv.Range.Start, today),
			Status:    string(rv.Status),
			OwnerName: names[rv.OwnerID],
			Note:      rv.Note,
			IsMine:    rv.OwnerID == viewerID,
			Past:      rv.Range.End < today,
			CanDelete: isAdmin && rv.Status.IsTerminal(),
		})
	}
	return rows
}

// conflictInfo is one entry of the advisory overlap list embedded on the
// request form (see formFields.Conflicts).
type conflictInfo struct {
	Start  string `json:"start"`
	End    string `json:"end"`
	Status string `json:"status"`
	Owner  string `json:"owner"`
}

// conflictJSON marshals every visible non-terminal reservation as the advisory
// clash list for the request form. A submittable range may start on any future
// day, so no bounded window covers every selectable range; the full non-terminal
// set is embedded instead (the page already lists these same rows). Terminal
// rows are skipped: a cancelled or rejected stay can never clash with a new
// request, and admins see terminal rows in their visible list. Notes are never
// included; owner names already appear on the calendar. The result is always
// valid JSON ("[]" when nothing is booked).
func conflictJSON(visible []store.Reservation, names map[int64]string) string {
	out := make([]conflictInfo, 0, len(visible))
	for _, rv := range visible {
		if rv.Status.IsTerminal() {
			continue
		}
		out = append(out, conflictInfo{
			Start:  rv.Range.Start,
			End:    rv.Range.End,
			Status: string(rv.Status),
			Owner:  names[rv.OwnerID],
		})
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ownerNames resolves distinct reservation owners to display labels (see
// displayLabel). A failed lookup degrades to "user #id" rather than failing
// the whole page.
func (h *Handler) ownerNames(ctx context.Context, res []store.Reservation) map[int64]string {
	colliding := h.collidingNames(ctx)
	names := make(map[int64]string)
	for _, rv := range res {
		if _, done := names[rv.OwnerID]; done {
			continue
		}
		u, err := h.deps.Store.GetUser(ctx, rv.OwnerID)
		if err != nil {
			names[rv.OwnerID] = fmt.Sprintf("user #%d", rv.OwnerID)
			continue
		}
		names[rv.OwnerID] = displayLabel(*u, colliding)
	}
	return names
}
