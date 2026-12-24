package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// insertAudit appends one audit row on any executor so the Store and Tx
// method sets share one implementation. actorID may be nil for CLI/system
// actions; details is a JSON object (empty string becomes "{}").
func insertAudit(ctx context.Context, q execer, actorID *int64, action, entity string, entityID int64, details string) error {
	if details == "" {
		details = "{}"
	}
	_, err := q.ExecContext(ctx,
		`INSERT INTO audit_log (at, actor_id, action, entity, entity_id, details) VALUES (?, ?, ?, ?, ?, ?)`,
		time.Now().UTC().Format(time.RFC3339Nano), actorID, action, entity, entityID, details)
	if err != nil {
		return fmt.Errorf("insert audit: %w", err)
	}
	return nil
}

// CreateAudit appends one audit row. actorID may be nil for CLI/system
// actions; details is a JSON object (empty string becomes "{}").
func (s *Store) CreateAudit(ctx context.Context, actorID *int64, action, entity string, entityID int64, details string) error {
	return insertAudit(ctx, s.db, actorID, action, entity, entityID, details)
}

// RedactNameAudit rewrites the details of every user.name_change row for one
// target account to a placeholder, keeping the who/when rows intact.
// Self-service deletion calls it so prior display names do not outlive the
// account (/privacy#deletion). The keys mirror service.nameDetails. Returns
// the number of rows rewritten.
func (s *Store) RedactNameAudit(ctx context.Context, targetID int64) (int64, error) {
	return redactNameAudit(ctx, s.db, targetID)
}

// RedactNameAuditTx is the in-transaction form of RedactNameAudit.
func (tx *Tx) RedactNameAudit(ctx context.Context, targetID int64) (int64, error) {
	return redactNameAudit(ctx, tx.tx, targetID)
}

func redactNameAudit(ctx context.Context, q execer, targetID int64) (int64, error) {
	details, err := json.Marshal(map[string]string{"from": "[redacted]", "to": "[redacted]"})
	if err != nil {
		return 0, fmt.Errorf("marshal redacted details: %w", err)
	}
	res, err := q.ExecContext(ctx,
		`UPDATE audit_log SET details = ? WHERE action = 'user.name_change' AND entity = 'user' AND entity_id = ?`,
		string(details), targetID)
	if err != nil {
		return 0, fmt.Errorf("redact name-change audit: %w", err)
	}
	return res.RowsAffected()
}
