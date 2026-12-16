package store_test

import (
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

func TestListAuditActorNamesAndPaging(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	if err := s.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	named, err := s.CreateUser(ctx, "named@example.com", "Named Person", "", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	blank, err := s.CreateUser(ctx, "blank@example.com", "", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	for i := 0; i < 3; i++ {
		if err := s.CreateAudit(ctx, &named.ID, "reservation.approved", "reservation", int64(i), "{}"); err != nil {
			t.Fatalf("CreateAudit: %v", err)
		}
	}
	if err := s.CreateAudit(ctx, &blank.ID, "user.role_changed", "user", named.ID, "{}"); err != nil {
		t.Fatalf("CreateAudit: %v", err)
	}
	if err := s.CreateAudit(ctx, nil, "system.backup", "system", 0, "{}"); err != nil {
		t.Fatalf("CreateAudit: %v", err)
	}

	total, err := s.CountAudit(ctx)
	if err != nil {
		t.Fatalf("CountAudit: %v", err)
	}
	if total != 5 {
		t.Fatalf("CountAudit = %d, want 5", total)
	}

	page1, err := s.ListAudit(ctx, 2, 0)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	if len(page1) != 2 {
		t.Fatalf("page1 rows = %d, want 2", len(page1))
	}
	if page1[0].ActorName != "system" { // NULL actor falls back to "system"
		t.Fatalf("newest ActorName = %q, want system", page1[0].ActorName)
	}
	if page1[1].Action != "user.role_changed" {
		t.Fatalf("second action = %q, want user.role_changed (newest first)", page1[1].Action)
	}
	if page1[1].ActorName != "blank@example.com" { // empty name falls back to email
		t.Fatalf("page1[1] ActorName = %q, want blank@example.com", page1[1].ActorName)
	}

	page2, err := s.ListAudit(ctx, 2, 2)
	if err != nil {
		t.Fatalf("ListAudit page2: %v", err)
	}
	if len(page2) != 2 {
		t.Fatalf("page2 rows = %d, want 2", len(page2))
	}
	if page2[0].ActorName != "Named Person" || page2[1].ActorName != "Named Person" {
		t.Fatalf("page2 actor names = %q, %q; want Named Person", page2[0].ActorName, page2[1].ActorName)
	}
}

func TestOutboxCountsAndRecent(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	if err := s.Migrate(); err != nil {
		t.Fatalf("Migrate: %v", err)
	}

	for _, r := range []store.OutboxMessage{
		{Event: "reservation.requested", Recipient: "a@example.com", Subject: "Request received"},
		{Event: "reservation.approved", Recipient: "b@example.com", Subject: "Approved"},
	} {
		if _, err := s.EnqueueEmail(ctx, r); err != nil {
			t.Fatalf("EnqueueEmail: %v", err)
		}
	}

	counts, err := s.OutboxCounts(ctx)
	if err != nil {
		t.Fatalf("OutboxCounts: %v", err)
	}
	if counts["pending"] != 2 {
		t.Fatalf("pending count = %d, want 2", counts["pending"])
	}

	// Move one row to failed with an error, the other to sent.
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE email_outbox SET status='failed', attempts=5, last_error='smtp timeout' WHERE recipient='a@example.com'`); err != nil {
		t.Fatalf("mark failed: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE email_outbox SET status='sent', sent_at=? WHERE recipient='b@example.com'`,
		time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatalf("mark sent: %v", err)
	}

	counts, err = s.OutboxCounts(ctx)
	if err != nil {
		t.Fatalf("OutboxCounts: %v", err)
	}
	if counts["failed"] != 1 || counts["sent"] != 1 || counts["pending"] != 0 {
		t.Fatalf("counts = %v, want failed=1 sent=1 pending absent", counts)
	}

	failed, err := s.RecentOutbox(ctx, "failed", 10)
	if err != nil {
		t.Fatalf("RecentOutbox failed: %v", err)
	}
	if len(failed) != 1 || failed[0].Recipient != "a@example.com" ||
		failed[0].LastError != "smtp timeout" || failed[0].Attempts != 5 {
		t.Fatalf("failed row = %+v", failed)
	}

	sent, err := s.RecentOutbox(ctx, "sent", 10)
	if err != nil {
		t.Fatalf("RecentOutbox sent: %v", err)
	}
	if len(sent) != 1 || sent[0].SentAt == nil {
		t.Fatalf("sent row = %+v, want one row with sent_at", sent)
	}

	if none, err := s.RecentOutbox(ctx, "skipped", 10); err != nil || len(none) != 0 {
		t.Fatalf("RecentOutbox skipped = %v, %v; want empty", none, err)
	}
}
