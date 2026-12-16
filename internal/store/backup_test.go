package store_test

import (
	"path/filepath"
	"testing"

	"github.com/kcloutier/haunt/internal/store"
)

func TestBackupProducesUsableCopy(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	u, err := s.CreateUser(ctx, "zed@example.com", "Zed", "", "admin")
	if err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "snapshot.db")
	if err := s.Backup(ctx, dest); err != nil {
		t.Fatalf("Backup: %v", err)
	}

	// The snapshot is a standalone database with the same content.
	dup, err := store.Open(dest)
	if err != nil {
		t.Fatalf("open backup: %v", err)
	}
	defer dup.Close()
	got, err := dup.GetUserByEmail(ctx, "zed@example.com")
	if err != nil {
		t.Fatalf("backup missing user: %v", err)
	}
	if got.ID != u.ID || got.Role != "admin" {
		t.Errorf("backup user = %+v, want id %d role admin", got, u.ID)
	}

	// Destination must not exist: second backup to the same path refuses.
	if err := s.Backup(ctx, dest); err == nil {
		t.Fatal("second Backup to existing path should fail")
	}
}
