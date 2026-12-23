package service_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

func TestSetNameValidates(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetName(ctx, ownerID, ownerID, ""); !errors.Is(err, service.ErrNameEmpty) {
		t.Errorf("SetName(empty) = %v, want ErrNameEmpty", err)
	}
	if _, err := svc.SetName(ctx, ownerID, ownerID, "   "); !errors.Is(err, service.ErrNameEmpty) {
		t.Errorf("SetName(blank) = %v, want ErrNameEmpty", err)
	}

	long := strings.Repeat("é", domain.MaxNameLen+1)
	if _, err := svc.SetName(ctx, ownerID, ownerID, long); !errors.Is(err, service.ErrNameTooLong) {
		t.Errorf("SetName(%d runes) = %v, want ErrNameTooLong", utf8.RuneCountInString(long), err)
	}

	exact := strings.Repeat("é", domain.MaxNameLen)
	if _, err := svc.SetName(ctx, ownerID, ownerID, exact); err != nil {
		t.Fatalf("SetName(exactly %d runes): %v", domain.MaxNameLen, err)
	}

	if _, err := svc.SetName(ctx, ownerID, ownerID, "  Sam  "); err != nil {
		t.Fatalf("SetName(padded): %v", err)
	}
	got, err := s.GetUser(ctx, ownerID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Name != "Sam" {
		t.Errorf("Name = %q, want trimmed %q", got.Name, "Sam")
	}
}

func TestSetNameSelfAdminAndOutsider(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	adminID := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetName(ctx, ownerID, ownerID, "Self Named"); err != nil {
		t.Fatalf("self SetName: %v", err)
	}
	if _, err := svc.SetName(ctx, adminID, ownerID, "Admin Named"); err != nil {
		t.Fatalf("admin SetName: %v", err)
	}

	if _, err := svc.SetName(ctx, ownerID, adminID, "Takeover"); !errors.Is(err, service.ErrNotAdmin) {
		t.Errorf("outsider SetName = %v, want ErrNotAdmin", err)
	}
	if _, err := svc.SetName(ctx, adminID, ownerID+999, "Nobody"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing target SetName = %v, want ErrNotFound", err)
	}

	got, err := s.GetUser(ctx, adminID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Name != "Test root@example.com" {
		t.Errorf("admin name = %q, want unchanged by refused takeover", got.Name)
	}
}

func TestSetNameAuditsChange(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	adminID := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.SetName(ctx, adminID, ownerID, "Renamed"); err != nil {
		t.Fatalf("SetName: %v", err)
	}
	details := auditDetails(t, s, "user.name_change")
	if details["from"] == nil || details["to"] != "Renamed" {
		t.Errorf("audit details = %v, want from/to with to=Renamed", details)
	}

	// Re-applying the same name is a no-op: no second audit row.
	if _, err := svc.SetName(ctx, adminID, ownerID, "Renamed"); err != nil {
		t.Fatalf("repeat SetName: %v", err)
	}
	if _, err := svc.SetName(ctx, adminID, ownerID, "  Renamed  "); err != nil {
		t.Fatalf("padded repeat SetName: %v", err)
	}
	var n int
	if err := s.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE action = 'user.name_change'`).Scan(&n); err != nil {
		t.Fatalf("count audit: %v", err)
	}
	if n != 1 {
		t.Errorf("name-change audit rows = %d, want 1 (no-op edits must not add noise)", n)
	}
}
