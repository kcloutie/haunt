package store_test

import (
	"errors"
	"testing"

	"github.com/kcloutier/haunt/internal/store"
)

func TestSetUserName(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	u, err := s.CreateUser(ctx, "guest@example.com", "Old Name", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := s.SetUserName(ctx, u.ID, "New Name"); err != nil {
		t.Fatalf("SetUserName: %v", err)
	}
	got, err := s.GetUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Name != "New Name" {
		t.Errorf("Name = %q, want %q", got.Name, "New Name")
	}

	if err := s.SetUserName(ctx, u.ID+999, "Nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("SetUserName(missing id) = %v, want ErrNotFound", err)
	}
}

func TestCollidingNames(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	users := []struct{ email, name string }{
		{"a@example.com", "Sam"},
		{"b@example.com", " sam "}, // case- and whitespace-insensitive duplicate
		{"c@example.com", "Alice"},
		{"d@example.com", ""},   // unnamed users never collide
		{"e@example.com", "  "}, // whitespace-only names never collide
		{"f@example.com", "Zoë"},
		{"g@example.com", "zoë"}, // Unicode case pair: SQLite LOWER would miss it
	}
	for _, uc := range users {
		if _, err := s.CreateUser(ctx, uc.email, uc.name, "", "user"); err != nil {
			t.Fatalf("CreateUser(%s): %v", uc.email, err)
		}
	}

	got, err := s.CollidingNames(ctx)
	if err != nil {
		t.Fatalf("CollidingNames: %v", err)
	}
	if !got["sam"] {
		t.Errorf("CollidingNames missing %q: %v", "sam", got)
	}
	if !got["zoë"] {
		t.Errorf("CollidingNames missing Unicode-folded %q: %v", "zoë", got)
	}
	if len(got) != 2 {
		t.Errorf("CollidingNames = %v, want only sam and zoë", got)
	}
}
