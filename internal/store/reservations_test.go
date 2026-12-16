package store_test

import (
	"errors"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

func mustUser(t *testing.T, s *store.Store, email, role string) int64 {
	t.Helper()
	u, err := s.CreateUser(t.Context(), email, email, "", role)
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", email, err)
	}
	return u.ID
}

func TestCreateReservationRoundTrip(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := mustUser(t, s, "owner@example.com", "user")

	want := &store.Reservation{
		OwnerID:     ownerID,
		Range:       domain.DateRange{Start: "2027-01-10", End: "2027-01-12"},
		Status:      domain.StatusPending,
		Note:        "weekend trip",
		RequestedAt: time.Date(2027, 1, 1, 9, 30, 0, 0, time.UTC),
	}
	got, err := s.CreateReservation(ctx, want)
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if got.ID == 0 {
		t.Fatal("created reservation has no id")
	}
	back, err := s.GetReservation(ctx, got.ID)
	if err != nil {
		t.Fatalf("GetReservation: %v", err)
	}
	if back.OwnerID != ownerID || back.Range != want.Range || back.Status != domain.StatusPending {
		t.Errorf("round trip mismatch: %+v", back)
	}
	if back.Note != "weekend trip" {
		t.Errorf("Note = %q", back.Note)
	}
	if !back.RequestedAt.Equal(want.RequestedAt) {
		t.Errorf("RequestedAt = %v, want %v", back.RequestedAt, want.RequestedAt)
	}
	if back.DecidedBy != nil || back.DecidedAt != nil {
		t.Errorf("undecided reservation has decision fields: %+v", back)
	}
	if back.ForceApproved {
		t.Error("ForceApproved should default false")
	}
}

func TestCreateReservationUnknownOwner(t *testing.T) {
	s := openStore(t)
	_, err := s.CreateReservation(t.Context(), &store.Reservation{
		OwnerID: 999,
		Range:   domain.DateRange{Start: "2027-01-10", End: "2027-01-12"},
		Status:  domain.StatusPending,
	})
	if err == nil {
		t.Fatal("expected foreign key failure for unknown owner")
	}
}

func TestGetReservationNotFound(t *testing.T) {
	s := openStore(t)
	_, err := s.GetReservation(t.Context(), 4242)
	if !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("GetReservation error = %v, want ErrNotFound", err)
	}
}

func TestListOverlapping(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := mustUser(t, s, "owner@example.com", "user")

	insert := func(start, end string, status domain.Status) {
		t.Helper()
		if _, err := s.CreateReservation(ctx, &store.Reservation{
			OwnerID:     ownerID,
			Range:       domain.DateRange{Start: start, End: end},
			Status:      status,
			RequestedAt: time.Now().UTC(),
		}); err != nil {
			t.Fatalf("CreateReservation(%s..%s,%s): %v", start, end, status, err)
		}
	}

	insert("2027-01-06", "2027-01-08", domain.StatusApproved)  // touches query start
	insert("2027-01-04", "2027-01-05", domain.StatusPending)   // ends day before query start
	insert("2027-01-09", "2027-01-20", domain.StatusPending)   // touches query end
	insert("2027-01-06", "2027-01-07", domain.StatusRejected)  // overlaps but filtered out
	insert("2027-01-06", "2027-01-07", domain.StatusCancelled) // overlaps but filtered out
	insert("2027-02-01", "2027-02-03", domain.StatusApproved)  // far away

	got, err := s.ListOverlapping(ctx,
		domain.DateRange{Start: "2027-01-08", End: "2027-01-09"},
		domain.StatusPending, domain.StatusApproved)
	if err != nil {
		t.Fatalf("ListOverlapping: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("overlaps = %d (%+v), want 2 (boundary touches count, filtered statuses excluded)", len(got), got)
	}

	// Empty status set defaults to the visible set (pending + approved).
	got, err = s.ListOverlapping(ctx, domain.DateRange{Start: "2027-01-06", End: "2027-01-09"})
	if err != nil {
		t.Fatalf("ListOverlapping default statuses: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("default-status overlaps = %d, want 2 (approved + pending, not rejected/cancelled)", len(got))
	}

	// All statuses includes the terminal rows.
	got, err = s.ListOverlapping(ctx, domain.DateRange{Start: "2027-01-06", End: "2027-01-07"},
		domain.StatusPending, domain.StatusApproved, domain.StatusRejected, domain.StatusCancelled)
	if err != nil {
		t.Fatalf("ListOverlapping all statuses: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("all-status overlaps = %d, want 3", len(got))
	}
}

func TestEnqueueEmail(t *testing.T) {
	s := openStore(t)
	id, err := s.EnqueueEmail(t.Context(), store.OutboxMessage{
		Event:     "reservation.requested",
		Recipient: "admin@example.com",
		Subject:   "New request",
		BodyText:  "body",
	})
	if err != nil {
		t.Fatalf("EnqueueEmail: %v", err)
	}
	var status, recipient string
	var attempts int
	err = s.DB().QueryRow(`SELECT status, recipient, attempts FROM email_outbox WHERE id = ?`, id).
		Scan(&status, &recipient, &attempts)
	if err != nil {
		t.Fatalf("query outbox: %v", err)
	}
	if status != "pending" || recipient != "admin@example.com" || attempts != 0 {
		t.Errorf("outbox row = (%s, %s, %d), want (pending, admin@example.com, 0)", status, recipient, attempts)
	}
	var nextAttempt string
	if err := s.DB().QueryRow(`SELECT next_attempt_at FROM email_outbox WHERE id = ?`, id).Scan(&nextAttempt); err != nil {
		t.Fatal(err)
	}
	if nextAttempt == "" {
		t.Error("next_attempt_at not set")
	}
}

func TestWithTxCommitAndRollback(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := mustUser(t, s, "owner@example.com", "admin")

	boom := errors.New("boom")
	err := s.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.CreateReservation(ctx, &store.Reservation{
			OwnerID:     ownerID,
			Range:       domain.DateRange{Start: "2027-01-10", End: "2027-01-11"},
			Status:      domain.StatusPending,
			RequestedAt: time.Now().UTC(),
		}); err != nil {
			return err
		}
		if err := tx.CreateAudit(ctx, &ownerID, "reservation.requested", "reservation", 1, "{}"); err != nil {
			return err
		}
		if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
			Event: "reservation.requested", Recipient: "a@example.com", Subject: "s", BodyText: "b",
		}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithTx error = %v, want boom", err)
	}

	var resCount, auditCount, outboxCount int
	s.DB().QueryRow(`SELECT COUNT(*) FROM reservations`).Scan(&resCount)
	s.DB().QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&auditCount)
	s.DB().QueryRow(`SELECT COUNT(*) FROM email_outbox`).Scan(&outboxCount)
	if resCount != 0 || auditCount != 0 || outboxCount != 0 {
		t.Fatalf("rollback left rows: reservations=%d audit=%d outbox=%d", resCount, auditCount, outboxCount)
	}

	// Commit path: all three rows land together.
	err = s.WithTx(ctx, func(tx *store.Tx) error {
		res, err := tx.CreateReservation(ctx, &store.Reservation{
			OwnerID:     ownerID,
			Range:       domain.DateRange{Start: "2027-01-10", End: "2027-01-11"},
			Status:      domain.StatusPending,
			RequestedAt: time.Now().UTC(),
		})
		if err != nil {
			return err
		}
		if err := tx.CreateAudit(ctx, &ownerID, "reservation.requested", "reservation", res.ID, "{}"); err != nil {
			return err
		}
		_, err = tx.EnqueueEmail(ctx, store.OutboxMessage{
			Event: "reservation.requested", Recipient: "a@example.com", Subject: "s", BodyText: "b",
		})
		return err
	})
	if err != nil {
		t.Fatalf("WithTx commit: %v", err)
	}
	s.DB().QueryRow(`SELECT COUNT(*) FROM reservations`).Scan(&resCount)
	s.DB().QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&auditCount)
	s.DB().QueryRow(`SELECT COUNT(*) FROM email_outbox`).Scan(&outboxCount)
	if resCount != 1 || auditCount != 1 || outboxCount != 1 {
		t.Fatalf("commit rows = (%d, %d, %d), want (1, 1, 1)", resCount, auditCount, outboxCount)
	}
}

func TestTxListAdminEmails(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	mustUser(t, s, "admin1@example.com", "admin")
	mustUser(t, s, "Admin2@Example.com", "admin")
	mustUser(t, s, "renter@example.com", "user")

	err := s.WithTx(ctx, func(tx *store.Tx) error {
		got, err := tx.ListAdminEmails(ctx)
		if err != nil {
			return err
		}
		want := map[string]bool{"admin1@example.com": true, "admin2@example.com": true}
		if len(got) != 2 {
			t.Fatalf("admin emails = %v, want 2", got)
		}
		for _, e := range got {
			if !want[e] {
				t.Errorf("unexpected admin email %q", e)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithTx: %v", err)
	}
}
