package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/kcloutier/haunt/internal/domain"
)

// AuditEntry is one audit_log row annotated with the actor's display name.
// ActorName falls back to "system" when actor_id is NULL (CLI actions).
type AuditEntry struct {
	ID        int64
	At        time.Time
	ActorID   *int64
	ActorName string
	Action    string
	Entity    string
	EntityID  int64
	Details   string
}

// ListAudit returns audit rows newest first for the admin viewer. offset
// paginates from the top; limit caps the page size.
func (s *Store) ListAudit(ctx context.Context, limit, offset int) ([]AuditEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT a.id, a.at, a.actor_id, COALESCE(NULLIF(u.name, ''), u.email, 'system'),
		        a.action, a.entity, a.entity_id, a.details
		 FROM audit_log a LEFT JOIN users u ON u.id = a.actor_id
		 ORDER BY a.id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("list audit: %w", err)
	}
	defer rows.Close()
	var out []AuditEntry
	for rows.Next() {
		var (
			e     AuditEntry
			atStr string
		)
		if err := rows.Scan(&e.ID, &atStr, &e.ActorID, &e.ActorName,
			&e.Action, &e.Entity, &e.EntityID, &e.Details); err != nil {
			return nil, fmt.Errorf("list audit: %w", err)
		}
		if e.At, err = time.Parse(time.RFC3339Nano, atStr); err != nil {
			return nil, fmt.Errorf("list audit: parse at %q: %w", atStr, err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// CountAudit counts all audit rows so the viewer can paginate.
func (s *Store) CountAudit(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count audit: %w", err)
	}
	return n, nil
}

// CountPending counts pending reservations so the nav badge can flag queued
// work for admins without loading the queue itself.
func (s *Store) CountPending(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM reservations WHERE status = ?`, string(domain.StatusPending)).Scan(&n); err != nil {
		return 0, fmt.Errorf("count pending: %w", err)
	}
	return n, nil
}

// OutboxRow is one email_outbox row for the admin status panel. Body columns
// are omitted: the panel shows delivery state, not message content.
type OutboxRow struct {
	ID        int64
	Event     string
	Recipient string
	Subject   string
	Status    string
	Attempts  int
	LastError string
	CreatedAt time.Time
	SentAt    *time.Time
}

// OutboxCounts returns outbox row counts grouped by status (pending, sent,
// failed, skipped). Statuses with no rows are absent from the map.
func (s *Store) OutboxCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT status, COUNT(*) FROM email_outbox GROUP BY status`)
	if err != nil {
		return nil, fmt.Errorf("outbox counts: %w", err)
	}
	defer rows.Close()
	out := make(map[string]int, 4)
	for rows.Next() {
		var status string
		var n int
		if err := rows.Scan(&status, &n); err != nil {
			return nil, fmt.Errorf("outbox counts: %w", err)
		}
		out[status] = n
	}
	return out, rows.Err()
}

// RecentOutbox lists the newest rows with the given status (for example all
// "failed" rows, or recent "sent" ones) ordered newest first.
func (s *Store) RecentOutbox(ctx context.Context, status string, limit int) ([]OutboxRow, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, event, recipient, subject, status, attempts, last_error, created_at, sent_at
		 FROM email_outbox WHERE status = ? ORDER BY id DESC LIMIT ?`, status, limit)
	if err != nil {
		return nil, fmt.Errorf("recent outbox: %w", err)
	}
	defer rows.Close()
	var out []OutboxRow
	for rows.Next() {
		var (
			r         OutboxRow
			createdAt string
			sentAt    sql.NullString
		)
		if err := rows.Scan(&r.ID, &r.Event, &r.Recipient, &r.Subject, &r.Status,
			&r.Attempts, &r.LastError, &createdAt, &sentAt); err != nil {
			return nil, fmt.Errorf("recent outbox: %w", err)
		}
		if r.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt); err != nil {
			return nil, fmt.Errorf("recent outbox: parse created_at %q: %w", createdAt, err)
		}
		if sentAt.Valid {
			t, err := time.Parse(time.RFC3339Nano, sentAt.String)
			if err != nil {
				return nil, fmt.Errorf("recent outbox: parse sent_at %q: %w", sentAt.String, err)
			}
			r.SentAt = &t
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
