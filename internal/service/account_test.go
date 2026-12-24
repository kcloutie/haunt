package service_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// rawUser reads the users row directly so assertions see exactly what was
// persisted.
func rawUser(t *testing.T, s *store.Store, id int64) (name, email, avatar, role string, disabled int) {
	t.Helper()
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT name, email, avatar_url, role, disabled FROM users WHERE id = ?`, id).
		Scan(&name, &email, &avatar, &role, &disabled)
	if err != nil {
		t.Fatalf("raw user %d: %v", id, err)
	}
	return name, email, avatar, role, disabled
}

func countRows(t *testing.T, s *store.Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return n
}

// insertPastReservation plants an approved stay that has already ended, the
// kind of history deletion must never touch or block on.
func insertPastReservation(t *testing.T, s *store.Store, ownerID int64) int64 {
	t.Helper()
	var id int64
	err := s.DB().QueryRowContext(t.Context(),
		`INSERT INTO reservations (start_date, end_date, status, note, requested_at, owner_id)
		 VALUES ('2026-12-01', '2026-12-03', 'approved', 'Past Guest', '2026-11-01T10:00:00Z', ?)
		 RETURNING id`, ownerID).Scan(&id)
	if err != nil {
		t.Fatalf("insert past reservation: %v", err)
	}
	return id
}

func TestDeleteAccountAnonymizes(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	svc := newSvc(t, s, nil)

	ownerID := createUser(t, s, "guest@example.com", "user")
	if err := s.LinkIdentity(ctx, "google", "delete-me-subject", ownerID); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}
	if err := s.CreateSession(ctx, "session-token-hash", ownerID, time.Now().Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if _, err := svc.SetName(ctx, ownerID, ownerID, "Greta Guest"); err != nil {
		t.Fatalf("SetName: %v", err)
	}
	if _, err := s.EnqueueEmail(ctx, store.OutboxMessage{
		Event: "reservation.requested", Recipient: "guest@example.com",
		Subject: "Your request is in", BodyText: "We got your request.", BodyHTML: "<p>ok</p>",
	}); err != nil {
		t.Fatalf("EnqueueEmail: %v", err)
	}
	pastID := insertPastReservation(t, s, ownerID)

	if err := svc.DeleteAccount(ctx, ownerID); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}

	name, email, avatar, role, disabled := rawUser(t, s, ownerID)
	if name != store.DeletedName {
		t.Errorf("name = %q, want %q", name, store.DeletedName)
	}
	if want := "deleted-user-" + itoa(ownerID) + "@invalid.invalid"; email != want {
		t.Errorf("email = %q, want %q", email, want)
	}
	if avatar != "" || role != "user" || disabled != 1 {
		t.Errorf("avatar/role/disabled = %q/%q/%d, want \"\"/user/1", avatar, role, disabled)
	}

	if n := countRows(t, s, `SELECT COUNT(*) FROM oauth_identities WHERE user_id = ?`, ownerID); n != 0 {
		t.Errorf("identities remain: %d", n)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM sessions WHERE user_id = ?`, ownerID); n != 0 {
		t.Errorf("sessions remain: %d", n)
	}

	// The name-change audit row survives but no longer names anyone.
	var details string
	if err := s.DB().QueryRowContext(t.Context(),
		`SELECT details FROM audit_log WHERE action = 'user.name_change' AND entity = 'user' AND entity_id = ?`,
		ownerID).Scan(&details); err != nil {
		t.Fatalf("read name audit: %v", err)
	}
	if !strings.Contains(details, "[redacted]") || strings.Contains(details, "Greta") ||
		strings.Contains(details, "guest@example.com") {
		t.Errorf("name audit not redacted: %s", details)
	}
	if n := countAudit(t, s, "user.deleted", ownerID); n != 1 {
		t.Errorf("user.deleted audit rows = %d, want 1", n)
	}

	// The guest's outbox mail is scrubbed; the tombstone keeps its history.
	var recipient, subject, bodyText string
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT recipient, subject, body_text FROM email_outbox WHERE event = 'reservation.requested'`).
		Scan(&recipient, &subject, &bodyText)
	if err != nil {
		t.Fatalf("read outbox: %v", err)
	}
	if recipient != "[redacted]" || subject != "[redacted]" || bodyText != "" {
		t.Errorf("outbox row = %q/%q/%q, want [redacted]/[redacted]/\"\"", recipient, subject, bodyText)
	}
	if n := countRows(t, s, `SELECT COUNT(*) FROM reservations WHERE id = ? AND owner_id = ?`,
		pastID, ownerID); n != 1 {
		t.Errorf("past reservation removed from owner: %d", n)
	}

	// Deleting again is a no-op, not an error.
	if err := svc.DeleteAccount(ctx, ownerID); err != nil {
		t.Errorf("second DeleteAccount: %v", err)
	}
}

func TestDeleteAccountBlockedByActiveStays(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	svc := newSvc(t, s, nil)

	ownerID := createUser(t, s, "guest@example.com", "user")
	res := mustCreate(t, svc, ownerID, "2027-01-10", "2027-01-12")
	setStatusID(t, s, res.ID, "approved")

	if err := svc.DeleteAccount(ctx, ownerID); !errors.Is(err, service.ErrActiveStays) {
		t.Fatalf("DeleteAccount error = %v, want ErrActiveStays", err)
	}
	name, email, _, _, disabled := rawUser(t, s, ownerID)
	if name != "Test guest@example.com" || email != "guest@example.com" || disabled != 0 {
		t.Errorf("account changed despite block: %q/%q/%d", name, email, disabled)
	}

	// Cancelling the stay unblocks deletion.
	if _, err := svc.Cancel(ctx, ownerID, res.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if err := svc.DeleteAccount(ctx, ownerID); err != nil {
		t.Fatalf("DeleteAccount after cancel: %v", err)
	}
}

func TestDeleteAccountLastAdmin(t *testing.T) {
	ctx := t.Context()
	s := openStore(t)
	svc := newSvc(t, s, nil)

	adminID := createUser(t, s, "admin@example.com", "admin")
	if err := svc.DeleteAccount(ctx, adminID); !errors.Is(err, service.ErrLastAdmin) {
		t.Fatalf("DeleteAccount error = %v, want ErrLastAdmin", err)
	}

	// A disabled admin does not count as coverage.
	otherID := createUser(t, s, "other@example.com", "admin")
	if err := s.SetUserDisabled(ctx, otherID, true); err != nil {
		t.Fatalf("SetUserDisabled: %v", err)
	}
	if err := svc.DeleteAccount(ctx, adminID); !errors.Is(err, service.ErrLastAdmin) {
		t.Fatalf("DeleteAccount with disabled co-admin = %v, want ErrLastAdmin", err)
	}

	// An active co-admin lets the first admin go.
	if err := s.SetUserDisabled(ctx, otherID, false); err != nil {
		t.Fatalf("SetUserDisabled: %v", err)
	}
	if err := svc.DeleteAccount(ctx, adminID); err != nil {
		t.Fatalf("DeleteAccount with active co-admin: %v", err)
	}
}

func TestDeleteAccountUnknownUser(t *testing.T) {
	s := openStore(t)
	svc := newSvc(t, s, nil)

	if err := svc.DeleteAccount(t.Context(), 999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("DeleteAccount error = %v, want ErrNotFound", err)
	}
}

// itoa formats an id for placeholder-email assertions.
func itoa(n int64) string { return strconv.FormatInt(n, 10) }
