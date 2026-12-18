package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/kcloutier/haunt/internal/auth"
	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// mountAPI registers the JSON API under /api/v1. It mirrors the service layer
// one call per route; all use-case rules (visibility, ownership, force gates)
// live in internal/service and are enforced there, not here. Session cookies
// authenticate; unsafe methods need the X-CSRF-Token header matching the
// csrf cookie (the CSRF middleware in NewRouter enforces this for /api/ too).
func mountAPI(mux *http.ServeMux, deps Deps) {
	api := &apiHandler{deps: deps}
	user := auth.RequireAuth(deps.Sessions)
	admin := auth.RequireAdmin(deps.Sessions)

	mux.Handle("GET /api/v1/rules", user(http.HandlerFunc(api.getRules)))
	mux.Handle("GET /api/v1/reservations", user(http.HandlerFunc(api.listReservations)))
	mux.Handle("POST /api/v1/reservations", user(http.HandlerFunc(api.createReservation)))
	mux.Handle("GET /api/v1/reservations/{id}", user(http.HandlerFunc(api.getReservation)))
	mux.Handle("POST /api/v1/reservations/{id}/cancel", user(http.HandlerFunc(api.cancelReservation)))
	mux.Handle("DELETE /api/v1/reservations/{id}", user(http.HandlerFunc(api.deleteReservation)))
	mux.Handle("POST /api/v1/reservations/{id}/approve", admin(http.HandlerFunc(api.approveReservation)))
	mux.Handle("POST /api/v1/reservations/{id}/reject", admin(http.HandlerFunc(api.rejectReservation)))
	mux.Handle("GET /api/v1/admin/queue", admin(http.HandlerFunc(api.adminQueue)))
	mux.Handle("GET /api/v1/users", admin(http.HandlerFunc(api.listUsers)))
	mux.Handle("PATCH /api/v1/users/{id}", admin(http.HandlerFunc(api.patchUser)))
	mux.Handle("GET /api/v1/audit", admin(http.HandlerFunc(api.listAudit)))
}

// apiHandler holds the same collaborators as the HTML pages; both call the
// service layer directly.
type apiHandler struct {
	deps Deps
}

// maxBodyBytes caps JSON request bodies; legitimate payloads are tiny.
const maxBodyBytes = 1 << 20

// apiStatus maps sentinel errors to HTTP status codes. Invisible or missing
// rows are 404 (never 403) so private dates do not leak their existence;
// conflicts and guarded transitions are 409 per the build plan's table.
var apiStatus = []struct {
	sentinel error
	status   int
}{
	{domain.ErrInvalidDate, http.StatusBadRequest},
	{domain.ErrEmptyRange, http.StatusBadRequest},
	{domain.ErrRangeTooLong, http.StatusBadRequest},
	{domain.ErrDateInPast, http.StatusBadRequest},
	{service.ErrNoteTooLong, http.StatusBadRequest},
	{service.ErrRulesNotAccepted, http.StatusBadRequest},
	{service.ErrInvalidRole, http.StatusBadRequest},
	{service.ErrNotAdmin, http.StatusForbidden},
	{domain.ErrNotOwner, http.StatusForbidden},
	{store.ErrNotFound, http.StatusNotFound},
	{domain.ErrBadTransition, http.StatusConflict},
	{domain.ErrCancelTooLate, http.StatusConflict},
	{store.ErrConflict, http.StatusConflict},
	{service.ErrLastAdmin, http.StatusConflict},
	{service.ErrConfigManaged, http.StatusConflict},
	{service.ErrRulesStale, http.StatusConflict},
}

// writeError converts a service/store error into the table's status plus a
// JSON body. ConflictError additionally carries the overlapping reservations
// so admins can render a force-confirm decision from the response alone.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *service.ConflictError
	if errors.As(err, &conflict) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":    conflict.Error(),
			"overlaps": reservationListJSON(conflict.Overlaps),
		})
		return
	}
	for _, m := range apiStatus {
		if errors.Is(err, m.sentinel) {
			writeJSON(w, m.status, map[string]string{"error": err.Error()})
			return
		}
	}
	slog.Error("api: unhandled error", "path", r.URL.Path, "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("api: encode response", "err", err)
	}
}

// decodeBody parses a JSON request body. An empty body decodes into the zero
// value so optional-payload endpoints (approve without force) stay simple.
func decodeBody(r *http.Request, v any) error {
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// reservationJSON is the wire shape of a reservation. Times are RFC3339 UTC.
type reservationJSON struct {
	ID            int64      `json:"id"`
	OwnerID       int64      `json:"owner_id"`
	StartDate     string     `json:"start_date"`
	EndDate       string     `json:"end_date"`
	Status        string     `json:"status"`
	Note          string     `json:"note,omitempty"`
	RequestedAt   time.Time  `json:"requested_at"`
	DecidedBy     *int64     `json:"decided_by,omitempty"`
	DecidedAt     *time.Time `json:"decided_at,omitempty"`
	ForceApproved bool       `json:"force_approved,omitempty"`
	RulesVersion  int64      `json:"rules_version"`
}

func reservationJSONOf(r *store.Reservation) reservationJSON {
	return reservationJSON{
		ID:            r.ID,
		OwnerID:       r.OwnerID,
		StartDate:     r.Range.Start,
		EndDate:       r.Range.End,
		Status:        string(r.Status),
		Note:          r.Note,
		RequestedAt:   r.RequestedAt,
		DecidedBy:     r.DecidedBy,
		DecidedAt:     r.DecidedAt,
		ForceApproved: r.ForceApproved,
		RulesVersion:  r.RulesVersion,
	}
}

func reservationListJSON(rows []store.Reservation) []reservationJSON {
	out := make([]reservationJSON, 0, len(rows))
	for i := range rows {
		out = append(out, reservationJSONOf(&rows[i]))
	}
	return out
}

// pathID parses the {id} route segment.
func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id must be a positive integer"})
		return 0, false
	}
	return id, true
}

// listReservations returns what the viewer may see (Product Rule 3), with
// optional from/to overlap and exact-status filters applied here. Visibility
// itself is the service's job; these parameters only narrow its result set.
func (a *apiHandler) listReservations(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	q := r.URL.Query()

	var from, to time.Time
	for _, key := range []struct {
		name string
		dst  *time.Time
	}{{"from", &from}, {"to", &to}} {
		if v := q.Get(key.name); v != "" {
			d, err := domain.ParseDate(v)
			if err != nil {
				writeError(w, r, err)
				return
			}
			*key.dst = d
		}
	}
	if !to.IsZero() && to.Before(from) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "to is before from"})
		return
	}
	status := q.Get("status")
	if status != "" && !domain.Status(status).Valid() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown status"})
		return
	}

	rows, err := a.deps.Reservations.ListVisible(r.Context(), user.ID)
	if err != nil {
		writeError(w, r, err)
		return
	}
	filtered := rows[:0]
	for _, res := range rows {
		if status != "" && string(res.Status) != status {
			continue
		}
		if !from.IsZero() || !to.IsZero() {
			start, err1 := domain.ParseDate(res.Range.Start)
			end, err2 := domain.ParseDate(res.Range.End)
			if err1 != nil || err2 != nil {
				continue // corrupt rows never surface in a list
			}
			if !to.IsZero() && start.After(to) {
				continue
			}
			if !from.IsZero() && end.Before(from) {
				continue
			}
		}
		filtered = append(filtered, res)
	}
	writeJSON(w, http.StatusOK, reservationListJSON(filtered))
}

// createReservation creates a pending request; admins may pass
// "status":"approved" for a direct create (Product Rule 5), which skips the
// past-date rule and sends no mail. force applies to both paths' conflict
// gates.
func (a *apiHandler) createReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	var body struct {
		StartDate    string `json:"start_date"`
		EndDate      string `json:"end_date"`
		Note         string `json:"note"`
		Status       string `json:"status"`
		Force        bool   `json:"force"`
		RulesVersion int64  `json:"rules_version"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	rng := domain.DateRange{Start: body.StartDate, End: body.EndDate}

	var (
		res *store.Reservation
		err error
	)
	switch body.Status {
	case "", string(domain.StatusPending):
		if body.RulesVersion == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{
				"error": "rules_version is required: GET /api/v1/rules and acknowledge the current version",
			})
			return
		}
		res, err = a.deps.Reservations.CreateRequest(r.Context(), user.ID, rng, body.Note, body.RulesVersion)
	case string(domain.StatusApproved):
		if user.Role != "admin" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "only admins may create approved reservations"})
			return
		}
		res, err = a.deps.Reservations.CreateApproved(r.Context(), user.ID, rng, body.Note, body.Force)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "status must be pending or approved"})
		return
	}
	if err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("Location", "/api/v1/reservations/"+strconv.FormatInt(res.ID, 10))
	writeJSON(w, http.StatusCreated, reservationJSONOf(res))
}

// getRules exposes the current house rules so clients can read the body and
// acknowledge its version when creating a request.
func (a *apiHandler) getRules(w http.ResponseWriter, r *http.Request) {
	rules, err := a.deps.Reservations.Rules(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"body":       rules.Body,
		"version":    rules.Version,
		"updated_at": rules.UpdatedAt,
	})
}

func (a *apiHandler) getReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	res, err := a.deps.Reservations.Get(r.Context(), user.ID, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reservationJSONOf(res))
}

func (a *apiHandler) cancelReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	res, err := a.deps.Reservations.Cancel(r.Context(), user.ID, id)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reservationJSONOf(res))
}

func (a *apiHandler) deleteReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := a.deps.Reservations.Delete(r.Context(), user.ID, id); err != nil {
		writeError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *apiHandler) approveReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Force bool `json:"force"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	res, err := a.deps.Reservations.Approve(r.Context(), user.ID, id, body.Force)
	if err != nil {
		writeError(w, r, err) // unforced overlap -> 409 with overlaps
		return
	}
	writeJSON(w, http.StatusOK, reservationJSONOf(res))
}

func (a *apiHandler) rejectReservation(w http.ResponseWriter, r *http.Request) {
	user := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Reason string `json:"reason"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	res, err := a.deps.Reservations.Reject(r.Context(), user.ID, id, body.Reason)
	if err != nil {
		writeError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, reservationJSONOf(res))
}

// adminQueue lists pending requests oldest first with the approved rows each
// one overlaps, mirroring the HTML queue page.
func (a *apiHandler) adminQueue(w http.ResponseWriter, r *http.Request) {
	entries, err := a.deps.Reservations.AdminQueue(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	type queueJSON struct {
		Reservation reservationJSON   `json:"reservation"`
		Overlaps    []reservationJSON `json:"overlaps"`
	}
	out := make([]queueJSON, 0, len(entries))
	for _, e := range entries {
		out = append(out, queueJSON{
			Reservation: reservationJSONOf(&e.Reservation),
			Overlaps:    reservationListJSON(e.Overlaps),
		})
	}
	writeJSON(w, http.StatusOK, out)
}

// userJSON is the admin-facing wire shape; avatar URLs stay off the API.
type userJSON struct {
	ID       int64  `json:"id"`
	Email    string `json:"email"`
	Name     string `json:"name"`
	Role     string `json:"role"`
	Disabled bool   `json:"disabled"`
}

func (a *apiHandler) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.deps.Store.ListUsers(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	out := make([]userJSON, 0, len(users))
	for _, u := range users {
		out = append(out, userJSON{ID: u.ID, Email: u.Email, Name: u.Name, Role: u.Role, Disabled: u.Disabled})
	}
	writeJSON(w, http.StatusOK, out)
}

// patchUser changes role and/or disabled in one call. The service enforces
// the last-admin guard, the config-managed role refusal, and session
// revocation on disable.
func (a *apiHandler) patchUser(w http.ResponseWriter, r *http.Request) {
	admin := auth.UserFrom(r.Context())
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var body struct {
		Role     *string `json:"role"`
		Disabled *bool   `json:"disabled"`
	}
	if err := decodeBody(r, &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return
	}
	if body.Role == nil && body.Disabled == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "provide role and/or disabled"})
		return
	}

	var (
		user *store.User
		err  error
	)
	if body.Role != nil {
		user, err = a.deps.Reservations.SetRole(r.Context(), admin.ID, id, *body.Role)
		if err != nil {
			writeError(w, r, err)
			return
		}
	}
	if body.Disabled != nil {
		user, err = a.deps.Reservations.SetDisabled(r.Context(), admin.ID, id, *body.Disabled)
		if err != nil {
			writeError(w, r, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, userJSON{ID: user.ID, Email: user.Email, Name: user.Name, Role: user.Role, Disabled: user.Disabled})
}

// listAudit pages the audit log newest first. limit defaults to 50 and caps
// at 200 so one request cannot drain the table.
func (a *apiHandler) listAudit(w http.ResponseWriter, r *http.Request) {
	const defaultLimit, maxLimit = 50, 200
	limit := defaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "limit must be a positive integer"})
			return
		}
		if n > maxLimit {
			n = maxLimit
		}
		limit = n
	}
	offset := 0
	if v := r.URL.Query().Get("offset"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "offset must be a non-negative integer"})
			return
		}
		offset = n
	}

	entries, err := a.deps.Store.ListAudit(r.Context(), limit, offset)
	if err != nil {
		writeError(w, r, err)
		return
	}
	total, err := a.deps.Store.CountAudit(r.Context())
	if err != nil {
		writeError(w, r, err)
		return
	}
	type auditJSON struct {
		ID        int64     `json:"id"`
		At        time.Time `json:"at"`
		ActorID   *int64    `json:"actor_id,omitempty"`
		ActorName string    `json:"actor_name"`
		Action    string    `json:"action"`
		Entity    string    `json:"entity"`
		EntityID  int64     `json:"entity_id"`
		Details   string    `json:"details,omitempty"`
	}
	out := make([]auditJSON, 0, len(entries))
	for _, e := range entries {
		out = append(out, auditJSON{
			ID:        e.ID,
			At:        e.At,
			ActorID:   e.ActorID,
			ActorName: e.ActorName,
			Action:    e.Action,
			Entity:    e.Entity,
			EntityID:  e.EntityID,
			Details:   e.Details,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries": out,
		"total":   total,
		"limit":   limit,
		"offset":  offset,
	})
}
