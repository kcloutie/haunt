package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// adminAuditPageSize is the rows per page of the audit viewer.
const adminAuditPageSize = 50

// AdminGate admits only signed-in admins; everyone else gets a plain 403.
// It runs after RequireAuth, so user is non-nil in practice but the nil
// check keeps it safe if mounted alone.
func (h *Handler) AdminGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user := auth.UserFrom(r.Context())
		if user == nil || user.Role != "admin" {
			http.Error(w, "admin access required", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// adminFlash redirects back to path with a fixed-class banner. text is
// strconv.Quote-d so the query parameter round-trips exactly what we built;
// only our own strings are ever rendered.
func (h *Handler) adminFlash(w http.ResponseWriter, r *http.Request, path, class, msg string) {
	http.Redirect(w, r, path+"?msg="+class+"&text="+strconv.Quote(msg), http.StatusSeeOther)
}

// adminFlashText decodes the ?text= parameter written by adminFlash.
func adminFlashText(r *http.Request) string {
	text, err := strconv.Unquote(r.URL.Query().Get("text"))
	if err != nil {
		return ""
	}
	return text
}

// userNames maps every user id to a display label (see displayLabel) for the
// admin and decision tables.
func (h *Handler) userNames(ctx context.Context) (map[int64]string, error) {
	users, err := h.deps.Store.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	colliding := h.collidingNames(ctx)
	names := make(map[int64]string, len(users))
	for _, u := range users {
		names[u.ID] = displayLabel(u, colliding)
	}
	return names, nil
}

// serviceMessage maps a service error to user-facing text. Service errors are
// already plain sentences (dates, limits); unknown ones get truncated so
// internals never leak into the page.
func serviceMessage(err error) string {
	if errors.Is(err, store.ErrConflict) {
		return "That reservation overlaps approved dates."
	}
	if errors.Is(err, store.ErrNotFound) {
		return "Not found (it may have been deleted)."
	}
	msg := err.Error()
	if len(msg) > 200 {
		msg = msg[:200]
	}
	return msg
}

// --- Admin queue ---------------------------------------------------------

type queueOverlap struct {
	Res   store.Reservation
	Owner string
}

// queueRow is one pending request with the requester's name and the exact
// overlapping reservations (status + requested time) so admins can see who
// asked first before deciding. Stale marks a guest whose acknowledged rules
// version was superseded; approving such a row fails until they re-accept.
type queueRow struct {
	Res      store.Reservation
	Owner    string
	Overlaps []queueOverlap
	Stale    bool
}

// conflictRow is one blocker listed in the force-approve dialog.
type conflictRow struct {
	Res   store.Reservation
	Owner string
}

type queueView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("admin")
	Section      string // admin sub-nav section key ("queue")
	PendingCount int    // number of pending items for the nav badge
	Rows         []queueRow
	ConflictID   int64 // non-zero while the force-approve dialog is open
	Conflicts    []conflictRow
	Flash        string
	FlashClass   string // "success" or "error"
}

// queueRows builds the annotated pending list: owner names, overlap
// annotations, and stale-agreement flags resolved once for the whole page.
func (h *Handler) queueRows(ctx context.Context) ([]queueRow, error) {
	entries, err := h.deps.Reservations.AdminQueue(ctx)
	if err != nil {
		return nil, err
	}
	names, err := h.userNames(ctx)
	if err != nil {
		return nil, err
	}
	rules, err := h.deps.Reservations.Rules(ctx)
	if err != nil {
		return nil, err
	}
	rows := make([]queueRow, 0, len(entries))
	for _, e := range entries {
		row := queueRow{
			Res:   e.Reservation,
			Owner: names[e.Reservation.OwnerID],
			Stale: e.Reservation.RulesVersion != rules.Version,
		}
		for _, o := range e.Overlaps {
			row.Overlaps = append(row.Overlaps, queueOverlap{Res: o, Owner: names[o.OwnerID]})
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// Queue serves GET /admin/queue: pending requests oldest first with overlap
// annotations (Product Rule 4).
func (h *Handler) Queue(w http.ResponseWriter, r *http.Request) {
	rows, err := h.queueRows(r.Context())
	if err != nil {
		http.Error(w, "admin queue", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, "admin_queue", http.StatusOK, queueView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "queue",
		PendingCount: len(rows),
		Rows:         rows,
		Flash:        adminFlashText(r),
		FlashClass:   r.URL.Query().Get("msg"),
	})
}

// QueueDecision handles POST /admin/queue/{id}: approve or reject. Approving
// over approved overlaps answers 409 with an in-page confirmation dialog; the
// dialog resubmits with force=1 only after the admin confirms, so forcing is
// always an explicit, audited act (Product Rule 4).
func (h *Handler) QueueDecision(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad reservation id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	admin := auth.UserFrom(r.Context())
	force := r.FormValue("force") == "1"

	switch action := r.FormValue("action"); action {
	case "approve":
		res, err := h.deps.Reservations.Approve(r.Context(), admin.ID, id, force)
		switch {
		case err == nil:
			h.adminFlash(w, r, "/admin/queue", "success",
				fmt.Sprintf("Approved %s to %s.", res.Range.Start, res.Range.End))
		case !force && errors.As(err, new(*service.ConflictError)):
			var conflict *service.ConflictError
			errors.As(err, &conflict)
			h.renderQueueConflict(w, r, id, conflict)
		default:
			h.adminFlash(w, r, "/admin/queue", "error", serviceMessage(err))
		}
	case "reject":
		if _, err := h.deps.Reservations.Reject(r.Context(), admin.ID, id, r.FormValue("reason")); err != nil {
			h.adminFlash(w, r, "/admin/queue", "error", serviceMessage(err))
			return
		}
		h.adminFlash(w, r, "/admin/queue", "success", "Rejected.")
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// renderQueueConflict repaints the queue with a server-side confirmation
// dialog listing the conflicting dates. The browser's native confirm() cannot
// show server data, so the dialog is rendered here and its Approve-anyway
// button resubmits with force=1.
func (h *Handler) renderQueueConflict(w http.ResponseWriter, r *http.Request, id int64, conflict *service.ConflictError) {
	names, err := h.userNames(r.Context())
	if err != nil {
		http.Error(w, "conflict", http.StatusInternalServerError)
		return
	}
	rows := make([]conflictRow, 0, len(conflict.Overlaps))
	for _, o := range conflict.Overlaps {
		rows = append(rows, conflictRow{Res: o, Owner: names[o.OwnerID]})
	}
	// Repaint the live queue behind the dialog so the list and badge stay
	// truthful while the admin decides.
	queue, err := h.queueRows(r.Context())
	if err != nil {
		http.Error(w, "conflict", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, "admin_queue", http.StatusConflict, queueView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "queue",
		PendingCount: len(queue),
		Rows:         queue,
		ConflictID:   id,
		Conflicts:    rows,
		Flash:        fmt.Sprintf("Reservation %d overlaps approved dates. Approve anyway?", id),
		FlashClass:   "error",
	})
}

// --- Direct create ---------------------------------------------------------

type directNewView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("admin")
	Section      string // admin sub-nav section key ("queue")
	PendingCount int    // number of pending items for the nav badge
	Start        string
	End          string
	Note         string
	Error        string
	Conflict     string // non-empty while the force-confirm notice is shown
}

// DirectNew serves GET /admin/reservations/new: the direct-create form.
func (h *Handler) DirectNew(w http.ResponseWriter, r *http.Request) {
	h.renderPage(w, "admin_direct_new", http.StatusOK, directNewView{
		User: auth.UserFrom(r.Context()), CSRF: h.csrf(r), Active: "admin", Section: "queue",
		PendingCount: h.pendingBadge(r),
	})
}

// DirectCreate handles POST /admin/reservations/new. The reservation lands as
// approved (backfill use case: past dates are allowed). Overlapping approved
// dates answer 409 with a confirm notice; resubmitting with force=1 records
// the forced approval. No email is sent for direct creates.
func (h *Handler) DirectCreate(w http.ResponseWriter, r *http.Request) {
	view := directNewView{User: auth.UserFrom(r.Context()), CSRF: h.csrf(r), Active: "admin", Section: "queue",
		PendingCount: h.pendingBadge(r)}
	view.Start, view.End, view.Note = r.FormValue("start"), r.FormValue("end"), r.FormValue("note")
	admin := auth.UserFrom(r.Context())

	res, err := h.deps.Reservations.CreateApproved(r.Context(), admin.ID,
		domain.DateRange{Start: view.Start, End: view.End}, view.Note, r.FormValue("force") == "1")
	switch {
	case err == nil:
		h.adminFlash(w, r, "/admin/queue", "success",
			fmt.Sprintf("Created approved reservation %s to %s.", res.Range.Start, res.Range.End))
	case errors.Is(err, store.ErrConflict):
		view.Conflict = "These dates overlap approved reservations. Press the button again to approve anyway."
		h.renderPage(w, "admin_direct_new", http.StatusConflict, view)
	default:
		view.Error = serviceMessage(err)
		h.renderPage(w, "admin_direct_new", http.StatusUnprocessableEntity, view)
	}
}

// --- Users -----------------------------------------------------------------

type adminUserRow struct {
	U       store.User
	IsSelf  bool
	Managed bool // config-listed admin: role changes here would fight the config
}

type usersView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("admin")
	Section      string // admin sub-nav section key ("users")
	PendingCount int    // number of pending items for the nav badge
	Rows         []adminUserRow
	Flash        string
	FlashClass   string
}

// Users serves GET /admin/users: role and account management table.
func (h *Handler) Users(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	users, err := h.deps.Store.ListUsers(ctx)
	if err != nil {
		http.Error(w, "list users", http.StatusInternalServerError)
		return
	}
	me := auth.UserFrom(ctx)
	rows := make([]adminUserRow, 0, len(users))
	for _, u := range users {
		rows = append(rows, adminUserRow{
			U:       u,
			IsSelf:  u.ID == me.ID,
			Managed: h.deps.Reservations.IsConfigAdmin(u.Email),
		})
	}
	h.renderPage(w, "admin_users", http.StatusOK, usersView{
		User:         me,
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "users",
		PendingCount: h.pendingBadge(r),
		Rows:         rows,
		Flash:        adminFlashText(r),
		FlashClass:   r.URL.Query().Get("msg"),
	})
}

// UserAction handles POST /admin/users/{id}: set role or disable/enable. The
// service enforces the last-admin and config-managed guards; their messages
// surface as banners here. Disabling an account revokes its sessions.
func (h *Handler) UserAction(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.Error(w, "bad user id", http.StatusBadRequest)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	admin := auth.UserFrom(r.Context())

	switch action := r.FormValue("action"); action {
	case "set-name":
		if _, err := h.deps.Reservations.SetName(r.Context(), admin.ID, id, r.FormValue("name")); err != nil {
			h.adminFlash(w, r, "/admin/users", "error", serviceMessage(err))
			return
		}
		h.adminFlash(w, r, "/admin/users", "success", nameUpdatedMsg)
	case "set-role":
		if _, err := h.deps.Reservations.SetRole(r.Context(), admin.ID, id, r.FormValue("role")); err != nil {
			h.adminFlash(w, r, "/admin/users", "error", serviceMessage(err))
			return
		}
		h.adminFlash(w, r, "/admin/users", "success", "Role updated.")
	case "set-disabled":
		disabled := r.FormValue("disabled") == "1"
		if _, err := h.deps.Reservations.SetDisabled(r.Context(), admin.ID, id, disabled); err != nil {
			h.adminFlash(w, r, "/admin/users", "error", serviceMessage(err))
			return
		}
		state := "enabled"
		if disabled {
			state = "disabled"
		}
		h.adminFlash(w, r, "/admin/users", "success", "Account "+state+".")
	default:
		http.Error(w, "unknown action", http.StatusBadRequest)
	}
}

// --- Audit viewer ------------------------------------------------------------

type auditView struct {
	User         *store.User
	CSRF         string
	Active       string // nav tab key ("admin")
	Section      string // admin sub-nav section key ("audit")
	PendingCount int    // number of pending items for the nav badge
	Rows         []store.AuditEntry
	Page         int // 1-based for pager labels
	Prev, Next   bool
}

// Audit serves GET /admin/audit: audit rows newest first, paginated.
func (h *Handler) Audit(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	page := 1
	if p, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil && p > 0 {
		page = p
	}
	total, err := h.deps.Store.CountAudit(ctx)
	if err != nil {
		http.Error(w, "count audit", http.StatusInternalServerError)
		return
	}
	offset := (page - 1) * adminAuditPageSize
	if offset >= total { // stale or forged page numbers fall back to the first page
		page, offset = 1, 0
	}
	entries, err := h.deps.Store.ListAudit(ctx, adminAuditPageSize, offset)
	if err != nil {
		http.Error(w, "list audit", http.StatusInternalServerError)
		return
	}
	loc := h.deps.Cfg.Location()
	for i := range entries {
		entries[i].At = entries[i].At.In(loc)
	}
	h.renderPage(w, "admin_audit", http.StatusOK, auditView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "audit",
		PendingCount: h.pendingBadge(r),
		Rows:         entries,
		Page:         page,
		Prev:         page > 1,
		Next:         offset+adminAuditPageSize < total,
	})
}

// --- Email status panel --------------------------------------------------------

type emailView struct {
	User   *store.User
	CSRF   string
	Active string // nav tab key ("admin")
	// Section is the admin sub-nav section key ("email"). PendingCount is the
	// reservation queue badge; Pending below is outbox rows.
	Section      string
	PendingCount int
	Counts       map[string]int
	Pending      []store.OutboxRow
	Failed       []store.OutboxRow
	Sent         []store.OutboxRow
	Provider     string
}

// EmailStatus serves GET /admin/email: outbox health (pending, failed with
// last error, recent sent) plus the configured provider.
func (h *Handler) EmailStatus(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	counts, err := h.deps.Store.OutboxCounts(ctx)
	if err != nil {
		http.Error(w, "outbox counts", http.StatusInternalServerError)
		return
	}
	fetch := func(status string, limit int) ([]store.OutboxRow, error) {
		rows, err := h.deps.Store.RecentOutbox(ctx, status, limit)
		if err != nil {
			return nil, err
		}
		for i := range rows { // localize timestamps for display
			rows[i].CreatedAt = rows[i].CreatedAt.In(h.deps.Cfg.Location())
			if rows[i].SentAt != nil {
				t := rows[i].SentAt.In(h.deps.Cfg.Location())
				rows[i].SentAt = &t
			}
		}
		return rows, nil
	}
	failed, err := fetch("failed", 20)
	if err != nil {
		http.Error(w, "outbox failed", http.StatusInternalServerError)
		return
	}
	sent, err := fetch("sent", 10)
	if err != nil {
		http.Error(w, "outbox sent", http.StatusInternalServerError)
		return
	}
	pending, err := fetch("pending", 10)
	if err != nil {
		http.Error(w, "outbox pending", http.StatusInternalServerError)
		return
	}
	h.renderPage(w, "admin_email", http.StatusOK, emailView{
		User:         auth.UserFrom(r.Context()),
		CSRF:         h.csrf(r),
		Active:       "admin",
		Section:      "email",
		PendingCount: h.pendingBadge(r),
		Counts:       counts,
		Pending:      pending,
		Failed:       failed,
		Sent:         sent,
		Provider:     h.deps.Cfg.EmailProvider(),
	})
}
