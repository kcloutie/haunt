// Package store owns SQLite access: opening the database, embedded
// migrations, and repository methods. It is the only package that imports
// the SQLite driver; callers match on ErrNotFound / ErrDuplicate.
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"

	sqlite "modernc.org/sqlite"
)

// Sentinel errors for repository results.
var (
	ErrNotFound  = errors.New("not found")
	ErrDuplicate = errors.New("already exists")
	// ErrConflict reports a guarded write whose expected precondition row
	// state no longer holds (status changed concurrently).
	ErrConflict = errors.New("conflict")
)

// Store wraps the SQLite connection pool.
type Store struct {
	db *sql.DB
}

// Open opens (creating if needed) the SQLite database at path with WAL, a
// busy timeout, and foreign keys enabled on every pooled connection.
// Transactions begin IMMEDIATE so a read-then-write use case (approve checks
// overlaps, then flips status) cannot race another writer's upgrade.
// synchronous=NORMAL is safe under WAL (the -wal file is still fsynced at
// checkpoints) and temp_store=MEMORY keeps sort/group scratch off network
// volumes, where full fsync is expensive.
func Open(path string) (*Store, error) {
	dsn := fmt.Sprintf("file:%s?_pragma=%s&_pragma=%s&_pragma=%s&_pragma=%s&_pragma=%s&_txlock=immediate",
		url.QueryEscape(path),
		url.QueryEscape("busy_timeout(5000)"),
		url.QueryEscape("journal_mode(WAL)"),
		url.QueryEscape("foreign_keys(1)"),
		url.QueryEscape("synchronous(NORMAL)"),
		url.QueryEscape("temp_store(MEMORY)"))
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	s := &Store{db: db}
	if err := s.Migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// DB exposes the pool for read-only queries in tests and backup. Application
// code must go through repository methods.
func (s *Store) DB() *sql.DB { return s.db }

// Close closes the pool.
func (s *Store) Close() error { return s.db.Close() }

// sqliteConstraint is SQLITE_CONSTRAINT (19). Drivers report extended codes
// (e.g. 2067 CONSTRAINT_UNIQUE), so compare the primary code only.
const sqliteConstraint = 19

// wrapConstraint maps driver constraint violations to ErrDuplicate, preserving
// the driver message for logs.
func wrapConstraint(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) && se.Code()&0xff == sqliteConstraint {
		return fmt.Errorf("%w: %s", ErrDuplicate, se.Error())
	}
	return err
}
