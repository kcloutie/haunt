package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kcloutier/haunt/internal/domain"
)

// Reservation is one row of the reservations table. Dates are inclusive
// whole days; RequestedAt fixes queue position for the life of the row.
type Reservation struct {
	ID            int64
	OwnerID       int64
	Range         domain.DateRange
	Status        domain.Status
	Note          string
	RequestedAt   time.Time
	DecidedBy     *int64
	DecidedAt     *time.Time
	ForceApproved bool

	// RulesVersion is the house-rules version the owner acknowledged when
	// this request was submitted; 0 means never acknowledged. Approval is
	// blocked while it lags the current rules version.
	RulesVersion int64
}

// OutboxMessage is one row of the email_outbox table. Subject and body are
// rendered at enqueue time so a later template change never rewrites history.
type OutboxMessage struct {
	Event     string
	Recipient string
	Subject   string
	BodyText  string
	BodyHTML  string
}

// Tx is a store transaction. It exposes the same reservation, audit, and
// outbox operations as Store so multi-row use cases commit atomically.
type Tx struct {
	tx *sql.Tx
}

// WithTx runs fn inside a transaction, committing on success and rolling back
// on error. The driver opens transactions with BEGIN IMMEDIATE (see Open), so
// the write lock is held from the first statement; busy_timeout absorbs brief
// contention.
func (s *Store) WithTx(ctx context.Context, fn func(*Tx) error) error {
	sqlTx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	tx := &Tx{tx: sqlTx}
	if err := fn(tx); err != nil {
		if rbErr := sqlTx.Rollback(); rbErr != nil {
			return errors.Join(err, fmt.Errorf("rollback: %w", rbErr))
		}
		return err
	}
	if err := sqlTx.Commit(); err != nil {
		return fmt.Errorf("commit tx: %w", err)
	}
	return nil
}

// execer is satisfied by both *sql.DB and *sql.Tx so one implementation of
// each query serves the Store and Tx method sets.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

const reservationCols = `id, owner_id, start_date, end_date, status, note, requested_at,
	decided_by, decided_at, force_approved, rules_version`

func scanReservation(sc scanner) (*Reservation, error) {
	var (
		r      Reservation
		status string
		reqAt  string
		decAt  sql.NullString
	)
	err := sc.Scan(&r.ID, &r.OwnerID, &r.Range.Start, &r.Range.End, &status, &r.Note,
		&reqAt, &r.DecidedBy, &decAt, &r.ForceApproved, &r.RulesVersion)
	if err != nil {
		return nil, err
	}
	r.Status = domain.Status(status)
	if r.RequestedAt, err = time.Parse(time.RFC3339Nano, reqAt); err != nil {
		return nil, fmt.Errorf("parse requested_at %q: %w", reqAt, err)
	}
	if decAt.Valid {
		t, err := time.Parse(time.RFC3339Nano, decAt.String)
		if err != nil {
			return nil, fmt.Errorf("parse decided_at %q: %w", decAt.String, err)
		}
		r.DecidedAt = &t
	}
	return &r, nil
}

func insertReservation(ctx context.Context, q execer, r *Reservation) (int64, error) {
	var decAt any
	if r.DecidedAt != nil {
		decAt = r.DecidedAt.UTC().Format(time.RFC3339Nano)
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO reservations (owner_id, start_date, end_date, status, note, requested_at,
		    decided_by, decided_at, force_approved, rules_version)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.OwnerID, r.Range.Start, r.Range.End, string(r.Status), r.Note,
		r.RequestedAt.UTC().Format(time.RFC3339Nano), r.DecidedBy, decAt, r.ForceApproved,
		r.RulesVersion)
	if err != nil {
		return 0, wrapConstraint(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

func getReservation(ctx context.Context, q execer, id int64) (*Reservation, error) {
	row := q.QueryRowContext(ctx,
		`SELECT `+reservationCols+` FROM reservations WHERE id = ?`, id)
	r, err := scanReservation(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get reservation: %w", err)
	}
	return r, nil
}

// CountUpcomingByOwner counts a user's pending or approved reservations whose
// inclusive range still covers today or later (canonical YYYY-MM-DD strings
// compare correctly). Self-service account deletion is blocked while this is
// non-zero: the guest cancels through the normal flow first so the host is
// notified and the dates are released.
func (s *Store) CountUpcomingByOwner(ctx context.Context, ownerID int64, today string) (int64, error) {
	return countUpcomingByOwner(ctx, s.db, ownerID, today)
}

// CountUpcomingByOwnerTx is the in-transaction form of CountUpcomingByOwner.
func (tx *Tx) CountUpcomingByOwner(ctx context.Context, ownerID int64, today string) (int64, error) {
	return countUpcomingByOwner(ctx, tx.tx, ownerID, today)
}

func countUpcomingByOwner(ctx context.Context, q execer, ownerID int64, today string) (int64, error) {
	var n int64
	err := q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM reservations
		 WHERE owner_id = ? AND status IN ('pending','approved') AND end_date >= ?`,
		ownerID, today).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("count upcoming by owner: %w", err)
	}
	return n, nil
}

// statusPlaceholders builds the ?, ? ,... fragment for a status IN (...) list.
func statusPlaceholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func statusArgs(statuses []domain.Status) []any {
	args := make([]any, len(statuses))
	for i, s := range statuses {
		args[i] = string(s)
	}
	return args
}

// listOverlapping returns reservations whose inclusive range shares at least
// one day with rng, ordered by queue position (oldest request first). An
// empty status set defaults to the publicly visible statuses: pending and
// approved. The overlap predicate is lexicographic on canonical dates, which
// matches calendar order for YYYY-MM-DD.
func listOverlapping(ctx context.Context, q execer, rng domain.DateRange, statuses ...domain.Status) ([]Reservation, error) {
	if len(statuses) == 0 {
		statuses = []domain.Status{domain.StatusPending, domain.StatusApproved}
	}
	rows, err := q.QueryContext(ctx,
		`SELECT `+reservationCols+` FROM reservations
		 WHERE start_date <= ? AND ? <= end_date AND status IN (`+statusPlaceholders(len(statuses))+`)
		 ORDER BY requested_at, id`,
		append([]any{rng.End, rng.Start}, statusArgs(statuses)...)...)
	if err != nil {
		return nil, fmt.Errorf("list overlapping: %w", err)
	}
	defer rows.Close()

	var out []Reservation
	for rows.Next() {
		r, err := scanReservation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan overlapping: %w", err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// listForViewer returns pending and approved rows for everyone, plus terminal
// (rejected/cancelled) rows: all of them for admins, only the viewer's own
// otherwise (Product Rule 3). Ordered chronologically by start day.
func listForViewer(ctx context.Context, q execer, viewerID int64, isAdmin bool) ([]Reservation, error) {
	query := `SELECT ` + reservationCols + ` FROM reservations`
	var args []any
	if !isAdmin {
		query += ` WHERE status IN ('pending','approved') OR owner_id = ?`
		args = append(args, viewerID)
	}
	query += ` ORDER BY start_date, id`

	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list visible: %w", err)
	}
	defer rows.Close()

	var out []Reservation
	for rows.Next() {
		r, err := scanReservation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan visible: %w", err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// listByStatus returns reservations with the given statuses in admin-queue
// order: requested_at ascending (oldest first), id as tie-break.
func listByStatus(ctx context.Context, q execer, statuses ...domain.Status) ([]Reservation, error) {
	query := `SELECT ` + reservationCols + ` FROM reservations WHERE status IN (` +
		statusPlaceholders(len(statuses)) + `) ORDER BY requested_at, id`
	rows, err := q.QueryContext(ctx, query, statusArgs(statuses)...)
	if err != nil {
		return nil, fmt.Errorf("list by status: %w", err)
	}
	defer rows.Close()

	var out []Reservation
	for rows.Next() {
		r, err := scanReservation(rows)
		if err != nil {
			return nil, fmt.Errorf("scan by status: %w", err)
		}
		out = append(out, *r)
	}
	return out, rows.Err()
}

// updateStatus flips a reservation's status guarded by its current value;
// ErrConflict means another writer moved it first. decided_by/decided_at are
// reserved for approve/reject and stay untouched here (cancel is audited).
func updateStatus(ctx context.Context, q execer, id int64, from, to domain.Status) error {
	res, err := q.ExecContext(ctx,
		`UPDATE reservations SET status = ? WHERE id = ? AND status = ?`,
		string(to), id, string(from))
	if err != nil {
		return fmt.Errorf("update status: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrConflict
	}
	return nil
}

func deleteReservation(ctx context.Context, q execer, id int64) error {
	res, err := q.ExecContext(ctx, `DELETE FROM reservations WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("delete reservation: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func enqueueEmail(ctx context.Context, q execer, msg OutboxMessage) (int64, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := q.ExecContext(ctx,
		`INSERT INTO email_outbox (event, recipient, subject, body_text, body_html, status, attempts, next_attempt_at, created_at)
		 VALUES (?, ?, ?, ?, ?, 'pending', 0, ?, ?)`,
		msg.Event, normalizeEmail(msg.Recipient), msg.Subject, msg.BodyText, msg.BodyHTML, now, now)
	if err != nil {
		return 0, fmt.Errorf("enqueue email: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("last insert id: %w", err)
	}
	return id, nil
}

// Store-level methods.

// CreateReservation inserts a reservation row and returns it with its id.
func (s *Store) CreateReservation(ctx context.Context, r *Reservation) (*Reservation, error) {
	id, err := insertReservation(ctx, s.db, r)
	if err != nil {
		return nil, err
	}
	r.ID = id
	return r, nil
}

// GetReservation fetches one reservation by id (visibility is the caller's
// concern; use the service layer for role-scoped access).
func (s *Store) GetReservation(ctx context.Context, id int64) (*Reservation, error) {
	return getReservation(ctx, s.db, id)
}

// ListOverlapping returns reservations overlapping rng with the given
// statuses (empty means pending + approved), oldest request first.
func (s *Store) ListOverlapping(ctx context.Context, rng domain.DateRange, statuses ...domain.Status) ([]Reservation, error) {
	return listOverlapping(ctx, s.db, rng, statuses...)
}

// EnqueueEmail adds a message to the transactional outbox.
func (s *Store) EnqueueEmail(ctx context.Context, msg OutboxMessage) (int64, error) {
	return enqueueEmail(ctx, s.db, msg)
}

// ListForViewer returns the rows visible to viewerID: pending+approved for
// everyone, terminal rows only for their owner unless isAdmin.
func (s *Store) ListForViewer(ctx context.Context, viewerID int64, isAdmin bool) ([]Reservation, error) {
	return listForViewer(ctx, s.db, viewerID, isAdmin)
}

// UpdateStatus flips a reservation status guarded by its current value.
func (s *Store) UpdateStatus(ctx context.Context, id int64, from, to domain.Status) error {
	return updateStatus(ctx, s.db, id, from, to)
}

// ListByStatus returns reservations with the given statuses in admin-queue
// order (requested_at ascending, id tie-break).
func (s *Store) ListByStatus(ctx context.Context, statuses ...domain.Status) ([]Reservation, error) {
	return listByStatus(ctx, s.db, statuses...)
}

// UpdateDecision records an admin decision: it flips status with the same
// guard as UpdateStatus and stamps decided_by, decided_at, and force_approved
// in one statement so a half-recorded decision cannot be observed. It returns
// ErrConflict when the row is no longer in `from`.
func updateDecision(ctx context.Context, q execer, id int64, from, to domain.Status, decidedBy int64, at time.Time, forceApproved bool) error {
	var forceVal int
	if forceApproved {
		forceVal = 1
	}
	res, err := q.ExecContext(ctx,
		`UPDATE reservations
		    SET status = ?, decided_by = ?, decided_at = ?, force_approved = ?
		  WHERE id = ? AND status = ?`,
		string(to), decidedBy, at.UTC().Format(time.RFC3339Nano), forceVal, id, string(from))
	if err != nil {
		return fmt.Errorf("decide reservation %d: %w", id, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("decide reservation %d: %w", id, err)
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

// UpdateDecision records an approve or reject decision atomically.
func (s *Store) UpdateDecision(ctx context.Context, id int64, from, to domain.Status, decidedBy int64, at time.Time, forceApproved bool) error {
	return updateDecision(ctx, s.db, id, from, to, decidedBy, at, forceApproved)
}

// DeleteReservation hard-deletes a reservation row (audit history remains).
func (s *Store) DeleteReservation(ctx context.Context, id int64) error {
	return deleteReservation(ctx, s.db, id)
}

// Tx-level methods.

// CreateReservation inserts a reservation row within the transaction.
func (tx *Tx) CreateReservation(ctx context.Context, r *Reservation) (*Reservation, error) {
	id, err := insertReservation(ctx, tx.tx, r)
	if err != nil {
		return nil, err
	}
	r.ID = id
	return r, nil
}

// GetReservation fetches one reservation within the transaction.
func (tx *Tx) GetReservation(ctx context.Context, id int64) (*Reservation, error) {
	return getReservation(ctx, tx.tx, id)
}

// ListOverlapping lists overlapping reservations within the transaction.
func (tx *Tx) ListOverlapping(ctx context.Context, rng domain.DateRange, statuses ...domain.Status) ([]Reservation, error) {
	return listOverlapping(ctx, tx.tx, rng, statuses...)
}

// CreateAudit appends an audit row within the transaction.
func (tx *Tx) CreateAudit(ctx context.Context, actorID *int64, action, entity string, entityID int64, details string) error {
	return insertAudit(ctx, tx.tx, actorID, action, entity, entityID, details)
}

// EnqueueEmail adds an outbox message within the transaction.
func (tx *Tx) EnqueueEmail(ctx context.Context, msg OutboxMessage) (int64, error) {
	return enqueueEmail(ctx, tx.tx, msg)
}

// ListAdminEmails returns normalized emails of active role=admin users.
func (tx *Tx) ListAdminEmails(ctx context.Context) ([]string, error) {
	return listAdminEmails(ctx, tx.tx)
}

// GetUser fetches a user within the transaction.
func (tx *Tx) GetUser(ctx context.Context, id int64) (*User, error) {
	return queryUser(ctx, tx.tx, "SELECT "+userColumns+" FROM users WHERE id = ?", id)
}

// UpdateStatus flips a reservation status guarded by its current value.
func (tx *Tx) UpdateStatus(ctx context.Context, id int64, from, to domain.Status) error {
	return updateStatus(ctx, tx.tx, id, from, to)
}

// UpdateDecision records an approve or reject decision atomically.
func (tx *Tx) UpdateDecision(ctx context.Context, id int64, from, to domain.Status, decidedBy int64, at time.Time, forceApproved bool) error {
	return updateDecision(ctx, tx.tx, id, from, to, decidedBy, at, forceApproved)
}

// ListByStatus returns reservations with the given statuses in admin-queue
// order (requested_at ascending, id tie-break).
func (tx *Tx) ListByStatus(ctx context.Context, statuses ...domain.Status) ([]Reservation, error) {
	return listByStatus(ctx, tx.tx, statuses...)
}

// DeleteReservation hard-deletes a reservation row within the transaction.
func (tx *Tx) DeleteReservation(ctx context.Context, id int64) error {
	return deleteReservation(ctx, tx.tx, id)
}

// ListForViewer returns the rows visible to viewerID within the transaction.
func (tx *Tx) ListForViewer(ctx context.Context, viewerID int64, isAdmin bool) ([]Reservation, error) {
	return listForViewer(ctx, tx.tx, viewerID, isAdmin)
}
