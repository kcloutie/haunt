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

// User is a row in the users table. Email is stored lowercase; inputs are
// normalized before comparison and storage.
type User struct {
	ID        int64
	Email     string
	Name      string
	AvatarURL string
	Role      string // user | admin
	Disabled  bool
	CreatedAt time.Time
}

const userColumns = "id, email, name, avatar_url, role, disabled, created_at"

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// CreateUser inserts a user. Role must be "user" or "admin". Returns
// ErrDuplicate when the email is taken.
func (s *Store) CreateUser(ctx context.Context, email, name, avatarURL, role string) (*User, error) {
	email = normalizeEmail(email)
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO users (email, name, avatar_url, role, disabled, created_at)
		 VALUES (?, ?, ?, ?, 0, ?)`,
		email, name, avatarURL, role, time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("create user: %w", wrapConstraint(err))
	}
	id, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("create user id: %w", err)
	}
	return s.GetUser(ctx, id)
}

// GetUser fetches a user by primary key; ErrNotFound when absent.
func (s *Store) GetUser(ctx context.Context, id int64) (*User, error) {
	return queryUser(ctx, s.db, "SELECT "+userColumns+" FROM users WHERE id = ?", id)
}

// GetUserByEmail fetches a user by email (case-insensitive, trimmed).
func (s *Store) GetUserByEmail(ctx context.Context, email string) (*User, error) {
	return queryUser(ctx, s.db, "SELECT "+userColumns+" FROM users WHERE email = ?", normalizeEmail(email))
}

// GetUserByProviderSubject resolves an OAuth identity to its user.
func (s *Store) GetUserByProviderSubject(ctx context.Context, provider, subject string) (*User, error) {
	return queryUser(ctx, s.db, `SELECT u.id, u.email, u.name, u.avatar_url, u.role, u.disabled, u.created_at
	  FROM users u JOIN oauth_identities i ON i.user_id = u.id
	 WHERE i.provider = ? AND i.subject = ?`, provider, subject)
}

// ListUsers returns all users ordered by email.
func (s *Store) ListUsers(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT "+userColumns+" FROM users ORDER BY email")
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, fmt.Errorf("list users: %w", err)
		}
		out = append(out, *u)
	}
	return out, rows.Err()
}

// SetUserRole changes a user's role. Guards (last admin, config-managed)
// live in the service layer.
func (s *Store) SetUserRole(ctx context.Context, id int64, role string) error {
	return s.execOne(ctx, "set role", "UPDATE users SET role = ? WHERE id = ?", role, id)
}

// SetUserName replaces a user's display name. Validation and auditing live
// in the service layer; the stored value is written verbatim. Returns
// ErrNotFound when no user has the id.
func (s *Store) SetUserName(ctx context.Context, id int64, name string) error {
	return s.execOne(ctx, "set user name", "UPDATE users SET name = ? WHERE id = ?", name, id)
}

// DeletedName is the tombstone display name written by AnonymizeUser. Names
// are resolved through the owner row at render time, so reservation history
// shows it everywhere after a self-service deletion.
const DeletedName = "Deleted guest"

// AnonymizeUser rewrites a user row into its deletion tombstone: generic
// name, per-id placeholder email (email is NOT NULL UNIQUE), no avatar,
// plain role, and disabled so the row can never sign in again. The row is
// kept because reservations reference it (Product Rule 2).
func (s *Store) AnonymizeUser(ctx context.Context, id int64) error {
	return anonymizeUser(ctx, s.db, id)
}

// AnonymizeUserTx is the in-transaction form of AnonymizeUser.
func (tx *Tx) AnonymizeUser(ctx context.Context, id int64) error {
	return anonymizeUser(ctx, tx.tx, id)
}

func anonymizeUser(ctx context.Context, q execer, id int64) error {
	_, err := q.ExecContext(ctx,
		`UPDATE users SET name = ?, email = ?, avatar_url = '', role = 'user', disabled = 1 WHERE id = ?`,
		DeletedName, deletedEmail(id), id)
	if err != nil {
		return fmt.Errorf("anonymize user: %w", err)
	}
	return nil
}

// deletedEmail is the placeholder address for a tombstoned account. The id
// keeps it unique against every other row and future signups; invalid.invalid
// is an RFC 2606 reserved name that can never be a real mail domain.
func deletedEmail(id int64) string { return fmt.Sprintf("deleted-user-%d@invalid.invalid", id) }

// DeleteIdentities unlinks every OAuth identity from a user so a future
// sign-in with the same provider creates a fresh account instead of resolving
// to the disabled tombstone. Returns the number of rows removed.
func (s *Store) DeleteIdentities(ctx context.Context, userID int64) (int64, error) {
	return deleteIdentities(ctx, s.db, userID)
}

// DeleteIdentitiesTx is the in-transaction form of DeleteIdentities.
func (tx *Tx) DeleteIdentities(ctx context.Context, userID int64) (int64, error) {
	return deleteIdentities(ctx, tx.tx, userID)
}

func deleteIdentities(ctx context.Context, q execer, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM oauth_identities WHERE user_id = ?`, userID)
	if err != nil {
		return 0, fmt.Errorf("delete identities: %w", err)
	}
	return res.RowsAffected()
}

// CollidingNames returns the folded display names (see domain.FoldName)
// shared by two or more users. Unnamed (blank) users are excluded because
// they render as their unique email and never need disambiguation. The web
// layer uses the set at render time to label duplicates with their email;
// names are not denormalized into reservations. Folding happens in Go, not
// SQL: SQLite's LOWER/TRIM only fold ASCII, which would miss Unicode case
// variants that domain.FoldName catches.
func (s *Store) CollidingNames(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT name FROM users`)
	if err != nil {
		return nil, fmt.Errorf("colliding names: %w", err)
	}
	defer rows.Close()

	counts := make(map[string]int)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("colliding names scan: %w", err)
		}
		if folded := domain.FoldName(name); folded != "" {
			counts[folded]++
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("colliding names: %w", err)
	}

	out := make(map[string]bool)
	for folded, n := range counts {
		if n > 1 {
			out[folded] = true
		}
	}
	return out, nil
}

// SetUserDisabled flips the disabled flag. Session revocation on disable is
// a service-layer transaction concern (build plan, Product Rule 5).
func (s *Store) SetUserDisabled(ctx context.Context, id int64, disabled bool) error {
	return setUserDisabled(ctx, s.db, id, disabled)
}

// setUserDisabled flips the disabled flag on q (DB or Tx).
func setUserDisabled(ctx context.Context, q execer, id int64, disabled bool) error {
	v := 0
	if disabled {
		v = 1
	}
	res, err := q.ExecContext(ctx, "UPDATE users SET disabled = ? WHERE id = ?", v, id)
	if err != nil {
		return fmt.Errorf("set disabled: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// setUserRole changes a role on q (DB or Tx).
func setUserRole(ctx context.Context, q execer, id int64, role string) error {
	res, err := q.ExecContext(ctx, "UPDATE users SET role = ? WHERE id = ?", role, id)
	if err != nil {
		return fmt.Errorf("set role: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// countAdmins counts active (not disabled) admins on q.
func countAdmins(ctx context.Context, q execer) (int, error) {
	var n int
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM users WHERE role = 'admin' AND disabled = 0").Scan(&n); err != nil {
		return 0, fmt.Errorf("count admins: %w", err)
	}
	return n, nil
}

// CountAdmins counts active (not disabled) admins. The service uses it for
// the last-admin demotion guard.
func (s *Store) CountAdmins(ctx context.Context) (int, error) {
	return countAdmins(ctx, s.db)
}

// SetUserRole changes a user's role inside a transaction.
func (tx *Tx) SetUserRole(ctx context.Context, id int64, role string) error {
	return setUserRole(ctx, tx.tx, id, role)
}

// SetUserDisabled flips the disabled flag inside a transaction.
func (tx *Tx) SetUserDisabled(ctx context.Context, id int64, disabled bool) error {
	return setUserDisabled(ctx, tx.tx, id, disabled)
}

// SetUserName replaces a user's display name inside a transaction.
func (tx *Tx) SetUserName(ctx context.Context, id int64, name string) error {
	res, err := tx.tx.ExecContext(ctx, "UPDATE users SET name = ? WHERE id = ?", name, id)
	if err != nil {
		return fmt.Errorf("set user name: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CountAdmins counts active admins inside a transaction.
func (tx *Tx) CountAdmins(ctx context.Context) (int, error) {
	return countAdmins(ctx, tx.tx)
}

// LinkIdentity attaches (or re-attaches) an OAuth identity to a user.
func (s *Store) LinkIdentity(ctx context.Context, provider, subject string, userID int64) error {
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO oauth_identities (provider, subject, user_id) VALUES (?, ?, ?)
		 ON CONFLICT(provider, subject) DO UPDATE SET user_id = excluded.user_id`,
		provider, subject, userID)
	if err != nil {
		return fmt.Errorf("link identity: %w", wrapConstraint(err))
	}
	return nil
}

func (s *Store) execOne(ctx context.Context, label, q string, args ...any) error {
	res, err := s.db.ExecContext(ctx, q, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func queryUser(ctx context.Context, q execer, query string, args ...any) (*User, error) {
	row := q.QueryRowContext(ctx, query, args...)
	u, err := scanUser(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get user: %w", err)
	}
	return u, nil
}

// listAdminEmails returns normalized emails of active admins on any executor.
func listAdminEmails(ctx context.Context, q execer) ([]string, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT email FROM users WHERE role = 'admin' AND disabled = 0 ORDER BY email`)
	if err != nil {
		return nil, fmt.Errorf("list admin emails: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, fmt.Errorf("scan admin email: %w", err)
		}
		out = append(out, normalizeEmail(email))
	}
	return out, rows.Err()
}

// ListAdminEmails returns normalized emails of active admins.
func (s *Store) ListAdminEmails(ctx context.Context) ([]string, error) {
	return listAdminEmails(ctx, s.db)
}

type scanner interface {
	Scan(dest ...any) error
}

func scanUser(r scanner) (*User, error) {
	var u User
	var disabled int
	var createdAt string
	if err := r.Scan(&u.ID, &u.Email, &u.Name, &u.AvatarURL, &u.Role, &disabled, &createdAt); err != nil {
		return nil, err
	}
	u.Disabled = disabled != 0
	t, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return nil, fmt.Errorf("bad created_at %q: %w", createdAt, err)
	}
	u.CreatedAt = t
	return &u, nil
}
