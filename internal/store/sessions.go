package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Session rows hold only the SHA-256 hash of the cookie value, never the
// raw token. Times are RFC3339Nano UTC strings (sub-second precision keeps
// short TTLs exact in tests).

// CreateSession inserts a session row for tokenHash (hex SHA-256).
func (s *Store) CreateSession(ctx context.Context, tokenHash string, userID int64, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (token_hash, user_id, created_at, expires_at, last_seen)
		 VALUES (?, ?, ?, ?, ?)`,
		tokenHash, userID, now.Format(time.RFC3339Nano), expiresAt.UTC().Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		return fmt.Errorf("create session: %w", wrapConstraint(err))
	}
	return nil
}

// GetSessionUser resolves a token hash to its user and expiry. ErrNotFound
// when the session row or user is gone.
func (s *Store) GetSessionUser(ctx context.Context, tokenHash string) (*User, time.Time, error) {
	var (
		u         User
		disabled  int
		createdAt string
		expires   string
	)
	err := s.db.QueryRowContext(ctx, `SELECT u.id, u.email, u.name, u.avatar_url, u.role, u.disabled, u.created_at, s.expires_at
	  FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, tokenHash).
		Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &disabled, &createdAt, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, time.Time{}, ErrNotFound
	}
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("get session user: %w", err)
	}
	u.Disabled = disabled != 0
	exp, err := time.Parse(time.RFC3339Nano, expires)
	if err != nil {
		return nil, time.Time{}, fmt.Errorf("bad session expiry %q: %w", expires, err)
	}
	return &u, exp, nil
}

// TouchSession refreshes the sliding window (last_seen + expires_at).
func (s *Store) TouchSession(ctx context.Context, tokenHash string, expiresAt time.Time) error {
	return s.execOne(ctx, "touch session",
		"UPDATE sessions SET last_seen = ?, expires_at = ? WHERE token_hash = ?",
		time.Now().UTC().Format(time.RFC3339Nano), expiresAt.UTC().Format(time.RFC3339Nano), tokenHash)
}

// DeleteSession removes one session row; ErrNotFound when absent.
func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	return s.execOne(ctx, "delete session", "DELETE FROM sessions WHERE token_hash = ?", tokenHash)
}

// DeleteSessionsByUser revokes every session for a user (disable, role
// change, logout-everywhere). Returns the number revoked.
func (s *Store) DeleteSessionsByUser(ctx context.Context, userID int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
	if err != nil {
		return 0, fmt.Errorf("delete sessions by user: %w", err)
	}
	return res.RowsAffected()
}

// CountSessionsByUser returns the number of active sessions for a user.
func (s *Store) CountSessionsByUser(ctx context.Context, userID int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sessions WHERE user_id = ?", userID).Scan(&n); err != nil {
		return 0, fmt.Errorf("count sessions by user: %w", err)
	}
	return n, nil
}

// deleteSessionsByUser revokes every session for a user on q (DB or Tx).
func deleteSessionsByUser(ctx context.Context, q execer, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx, "DELETE FROM sessions WHERE user_id = ?", userID)
	if err != nil {
		return 0, fmt.Errorf("delete sessions by user: %w", err)
	}
	return res.RowsAffected()
}

// DeleteSessionsByUser revokes every session for a user inside a transaction.
func (tx *Tx) DeleteSessionsByUser(ctx context.Context, userID int64) (int64, error) {
	return deleteSessionsByUser(ctx, tx.tx, userID)
}

// DeleteExpiredSessions purges rows past their expiry; returns count deleted.
func (s *Store) DeleteExpiredSessions(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", now.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	return res.RowsAffected()
}
