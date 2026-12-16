package store

import (
	"context"
	"fmt"
	"os"
)

// Backup writes a transactionally consistent snapshot of the database to
// dest via VACUUM INTO, which produces a compacted copy without blocking
// readers. The destination must not exist: SQLite refuses to overwrite, and
// pre-checking gives a clearer message than the driver error.
func (s *Store) Backup(ctx context.Context, dest string) error {
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("backup destination %q already exists", dest)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat backup destination: %w", err)
	}
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		return fmt.Errorf("backup to %q: %w", dest, err)
	}
	return nil
}
