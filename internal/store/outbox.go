package store

import (
	"context"
	"fmt"
	"time"
)

// QueuedEmail is a pending outbox row claimed by the notification worker.
// Attempts is the delivery count recorded at claim time (1 on the first try).
type QueuedEmail struct {
	ID        int64
	Event     string
	Recipient string
	Subject   string
	BodyText  string
	BodyHTML  string
	Attempts  int
}

// ClaimDueEmails returns pending messages due at or before now, oldest first,
// and increments their attempt counts in the same transaction so a crash after
// claiming still consumes an attempt. The app runs a single worker process,
// so no cross-process claim lock is needed.
func (s *Store) ClaimDueEmails(ctx context.Context, now time.Time, limit int) ([]QueuedEmail, error) {
	nowStr := formatTS(now)
	var out []QueuedEmail
	err := s.WithTx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx,
			`SELECT id, event, recipient, subject, body_text, body_html, attempts
			 FROM email_outbox
			 WHERE status = 'pending' AND next_attempt_at <= ?
			 ORDER BY next_attempt_at, id
			 LIMIT ?`, nowStr, limit)
		if err != nil {
			return fmt.Errorf("query due emails: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var q QueuedEmail
			if err := rows.Scan(&q.ID, &q.Event, &q.Recipient, &q.Subject,
				&q.BodyText, &q.BodyHTML, &q.Attempts); err != nil {
				return fmt.Errorf("scan due email: %w", err)
			}
			out = append(out, q)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("iterate due emails: %w", err)
		}
		for i := range out {
			if _, err := tx.tx.ExecContext(ctx,
				`UPDATE email_outbox SET attempts = attempts + 1 WHERE id = ?`, out[i].ID); err != nil {
				return fmt.Errorf("claim email %d: %w", out[i].ID, err)
			}
			out[i].Attempts++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// MarkEmailSent records a successful delivery.
func (s *Store) MarkEmailSent(ctx context.Context, id int64, sentAt time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET status = 'sent', sent_at = ?, last_error = '' WHERE id = ?`,
		formatTS(sentAt), id)
	if err != nil {
		return fmt.Errorf("mark email sent: %w", err)
	}
	return nil
}

// MarkEmailSkipped records a message the mailer logged instead of sending
// (development mode without SMTP credentials).
func (s *Store) MarkEmailSkipped(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET status = 'skipped', sent_at = ?, last_error = '' WHERE id = ?`,
		formatTS(at), id)
	if err != nil {
		return fmt.Errorf("mark email skipped: %w", err)
	}
	return nil
}

// RescheduleEmail returns a failed message to pending with a later attempt
// time and the error for operator debugging.
func (s *Store) RescheduleEmail(ctx context.Context, id int64, next time.Time, lastErr string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET status = 'pending', next_attempt_at = ?, last_error = ? WHERE id = ?`,
		formatTS(next), lastErr, id)
	if err != nil {
		return fmt.Errorf("reschedule email: %w", err)
	}
	return nil
}

// formatTS renders a time as the RFC3339Nano UTC string every timestamp
// column uses.
func formatTS(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// MarkEmailFailed gives up on a message after exhausting its attempts.
func (s *Store) MarkEmailFailed(ctx context.Context, id int64, lastErr string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE email_outbox SET status = 'failed', last_error = ? WHERE id = ?`,
		lastErr, id)
	if err != nil {
		return fmt.Errorf("mark email failed: %w", err)
	}
	return nil
}

// RedactOutboxForEmail scrubs mail records addressed to one recipient: the
// address, subject, and both bodies become placeholders so a deleted account
// does not persist in outbox history. Mail addressed to other recipients
// (admin notifications) is the host's record of what was sent and stays.
// Returns the number of rows scrubbed.
func (s *Store) RedactOutboxForEmail(ctx context.Context, email string) (int64, error) {
	return redactOutboxForEmail(ctx, s.db, email)
}

// RedactOutboxForEmailTx is the in-transaction form of RedactOutboxForEmail.
func (tx *Tx) RedactOutboxForEmail(ctx context.Context, email string) (int64, error) {
	return redactOutboxForEmail(ctx, tx.tx, email)
}

func redactOutboxForEmail(ctx context.Context, q execer, email string) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE email_outbox SET recipient = '[redacted]', subject = '[redacted]', body_text = '', body_html = ''
		 WHERE recipient = ?`, email)
	if err != nil {
		return 0, fmt.Errorf("redact outbox for email: %w", err)
	}
	return res.RowsAffected()
}
