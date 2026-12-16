package store_test

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/kcloutier/haunt/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestOpenCreatesAllTables(t *testing.T) {
	s := openStore(t)
	tables := []string{"users", "oauth_identities", "reservations", "sessions", "audit_log", "email_outbox"}
	for _, tbl := range tables {
		var name string
		err := s.DB().QueryRow("SELECT name FROM sqlite_master WHERE type='table' AND name=?", tbl).Scan(&name)
		if err != nil {
			t.Errorf("table %s missing: %v", tbl, err)
		}
	}
	// Reopening is idempotent.
	if err := s.Migrate(); err != nil {
		t.Errorf("second Migrate: %v", err)
	}
}

func TestOpenSetsWALAndForeignKeys(t *testing.T) {
	s := openStore(t)
	var mode string
	if err := s.DB().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil {
		t.Fatal(err)
	}
	if mode != "wal" {
		t.Errorf("journal_mode = %s, want wal", mode)
	}
	var fk int
	if err := s.DB().QueryRow("PRAGMA foreign_keys").Scan(&fk); err != nil {
		t.Fatal(err)
	}
	if fk != 1 {
		t.Errorf("foreign_keys = %d, want 1", fk)
	}
}

func TestUserCRUD(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	u, err := s.CreateUser(ctx, "Alice@Example.com", "Alice", "", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if u.Email != "alice@example.com" {
		t.Errorf("Email = %q, want lowercased", u.Email)
	}

	got, err := s.GetUserByEmail(ctx, "ALICE@example.com ")
	if err != nil {
		t.Fatalf("GetUserByEmail: %v", err)
	}
	if got.ID != u.ID || got.Name != "Alice" {
		t.Errorf("got %+v, want id %d name Alice", got, u.ID)
	}

	if _, err := s.CreateUser(ctx, "alice@example.com", "Dup", "", "user"); !errors.Is(err, store.ErrDuplicate) {
		t.Errorf("duplicate email err = %v, want ErrDuplicate", err)
	}

	if _, err := s.CreateUser(ctx, "bob@example.com", "Bob", "", "user"); err != nil {
		t.Fatal(err)
	}
	users, err := s.ListUsers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 2 {
		t.Fatalf("ListUsers = %d, want 2", len(users))
	}

	if err := s.SetUserRole(ctx, u.ID, "user"); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetUser(ctx, u.ID)
	if got.Role != "user" {
		t.Errorf("Role = %q, want user", got.Role)
	}

	if err := s.SetUserDisabled(ctx, u.ID, true); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetUser(ctx, u.ID)
	if !got.Disabled {
		t.Error("Disabled = false, want true")
	}

	if _, err := s.GetUser(ctx, 9999); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing user err = %v, want ErrNotFound", err)
	}
	if _, err := s.GetUserByEmail(ctx, "nobody@example.com"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing email err = %v, want ErrNotFound", err)
	}
}

func TestInvalidRoleRejected(t *testing.T) {
	s := openStore(t)
	if _, err := s.CreateUser(t.Context(), "x@example.com", "X", "", "wizard"); err == nil {
		t.Fatal("bogus role should fail")
	}
}

func TestIdentityLinking(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	u, err := s.CreateUser(ctx, "carol@example.com", "Carol", "", "user")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LinkIdentity(ctx, "google", "g-123", u.ID); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}

	got, err := s.GetUserByProviderSubject(ctx, "google", "g-123")
	if err != nil {
		t.Fatalf("GetUserByProviderSubject: %v", err)
	}
	if got.ID != u.ID {
		t.Errorf("linked user id = %d, want %d", got.ID, u.ID)
	}

	// Same subject on a different provider is a separate identity.
	if _, err := s.GetUserByProviderSubject(ctx, "github", "g-123"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("github identity err = %v, want ErrNotFound", err)
	}

	// Re-linking the same provider+subject moves it (email-change repair path).
	v, _ := s.CreateUser(ctx, "dave@example.com", "Dave", "", "user")
	if err := s.LinkIdentity(ctx, "google", "g-123", v.ID); err != nil {
		t.Fatal(err)
	}
	got, _ = s.GetUserByProviderSubject(ctx, "google", "g-123")
	if got.ID != v.ID {
		t.Errorf("relinked user id = %d, want %d", got.ID, v.ID)
	}

	// Unknown subject returns ErrNotFound.
	if _, err := s.GetUserByProviderSubject(ctx, "google", "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("err = %v, want ErrNotFound", err)
	}

	// Foreign key: linking to a missing user fails.
	if err := s.LinkIdentity(ctx, "google", "g-999", 4242); err == nil {
		t.Fatal("linking to missing user should fail")
	}
}
