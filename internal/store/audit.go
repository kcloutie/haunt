package store

import (
	"context"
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
