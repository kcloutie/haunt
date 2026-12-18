package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Rules is the single editable house-rules row. Version bumps on every edit;
// each reservation records which version its owner acknowledged (0 = never).
type Rules struct {
	Body      string
	Version   int64
	UpdatedAt time.Time
}

func getRules(ctx context.Context, q execer) (*Rules, error) {
	var (
		r  Rules
		at string
	)
	err := q.QueryRowContext(ctx,
		`SELECT body, version, updated_at FROM rules WHERE id = 1`).
		Scan(&r.Body, &r.Version, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get rules: %w", err)
	}
	if r.UpdatedAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return nil, fmt.Errorf("parse rules updated_at %q: %w", at, err)
	}
	return &r, nil
}

// updateRules replaces the body and bumps version in one statement so a
// reader never sees new text under an old version.
func updateRules(ctx context.Context, q execer, body string) (*Rules, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	res, err := q.ExecContext(ctx,
		`UPDATE rules SET body = ?, version = version + 1, updated_at = ? WHERE id = 1`,
		body, now)
	if err != nil {
		return nil, fmt.Errorf("update rules: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return getRules(ctx, q)
}

// Store-level methods.

// GetRules returns the current house rules row.
func (s *Store) GetRules(ctx context.Context) (*Rules, error) {
	return getRules(ctx, s.db)
}

// UpdateRules replaces the house rules body and bumps its version.
func (s *Store) UpdateRules(ctx context.Context, body string) (*Rules, error) {
	return updateRules(ctx, s.db, body)
}

// Tx-level methods.

// GetRules returns the current house rules row within the transaction.
func (tx *Tx) GetRules(ctx context.Context) (*Rules, error) {
	return getRules(ctx, tx.tx)
}

// UpdateRules replaces the house rules body and bumps its version within the
// transaction.
func (tx *Tx) UpdateRules(ctx context.Context, body string) (*Rules, error) {
	return updateRules(ctx, tx.tx, body)
}
