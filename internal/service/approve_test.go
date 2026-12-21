package service_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// countOutbox counts outbox rows for an event addressed to one recipient.
func countOutbox(t *testing.T, s *store.Store, event, recipient string) int {
	t.Helper()
	var n int
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM email_outbox WHERE event = ? AND recipient = ?`,
		event, recipient).Scan(&n)
	if err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	return n
}

// outboxBody returns the stored body_text for one outbox row.
func outboxBody(t *testing.T, s *store.Store, event, recipient string) string {
	t.Helper()
	var body string
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT body_text FROM email_outbox WHERE event = ? AND recipient = ?`,
		event, recipient).Scan(&body)
	if err != nil {
		t.Fatalf("outbox body (%s/%s): %v", event, recipient, err)
	}
	return body
}

// auditDetails returns the JSON details of the newest audit row for an action.
func auditDetails(t *testing.T, s *store.Store, action string) map[string]any {
	t.Helper()
	var raw string
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT details FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, action).Scan(&raw)
	if err != nil {
		t.Fatalf("audit details (%s): %v", action, err)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("unmarshal audit details: %v", err)
	}
	return m
}

func TestApprovePending(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	got, err := svc.Approve(ctx, admin, res.ID, false)
	if err != nil {
		t.Fatalf("Approve: %v", err)
	}
	if got.Status != domain.StatusApproved {
		t.Fatalf("status = %q, want approved", got.Status)
	}
	if got.DecidedBy == nil || *got.DecidedBy != admin {
		t.Fatalf("decided_by = %v, want %d", got.DecidedBy, admin)
	}
	if got.DecidedAt == nil {
		t.Fatal("decided_at not set")
	}
	if got.ForceApproved {
		t.Fatal("force_approved set without overlaps")
	}
	if n := countAudit(t, s, "reservation.approved", admin); n != 1 {
		t.Fatalf("approved audit rows = %d, want 1", n)
	}
	d := auditDetails(t, s, "reservation.approved")
	if d["prior_status"] != "pending" || d["force"] == true {
		t.Fatalf("audit details = %v, want prior_status=pending force unset/false", d)
	}
	if n := countOutbox(t, s, "reservation.approved", "owner@example.com"); n != 1 {
		t.Fatalf("approved mail rows = %d, want 1", n)
	}
	if n := countOutbox(t, s, "reservation.overlapped_force", "owner@example.com"); n != 0 {
		t.Fatalf("unexpected overlapped_force mail: %d", n)
	}
}

func TestApproveRequiresAdmin(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	other := createUser(t, s, "other@example.com", "user")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	if _, err := svc.Approve(ctx, other, res.ID, false); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("Approve by non-admin err = %v, want ErrNotAdmin", err)
	}
	if _, err := svc.Approve(ctx, owner, res.ID, true); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("Approve by owner err = %v, want ErrNotAdmin", err)
	}
	cur, err := svc.Get(ctx, owner, res.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if cur.Status != domain.StatusPending {
		t.Fatalf("status = %q, want still pending", cur.Status)
	}
}

func TestApproveUnknownOrNonPending(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.Approve(ctx, admin, 9999, false); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Approve unknown err = %v, want ErrNotFound", err)
	}

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	setStatusID(t, s, res.ID, "rejected")
	if _, err := svc.Approve(ctx, admin, res.ID, true); !errors.Is(err, domain.ErrBadTransition) {
		t.Fatalf("Approve rejected err = %v, want ErrBadTransition", err)
	}
}

func TestApproveOverApprovedNeedsForce(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerA := createUser(t, s, "a@example.com", "user")
	ownerB := createUser(t, s, "b@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	// A is approved; B overlaps it and is pending.
	a := mustCreate(t, svc, ownerA, "2027-01-10", "2027-01-14")
	setStatusID(t, s, a.ID, "approved")
	b := mustCreate(t, svc, ownerB, "2027-01-13", "2027-01-16")

	_, err := svc.Approve(ctx, admin, b.ID, false)
	var conflict *service.ConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, store.ErrConflict) {
		t.Fatalf("unforced overlap approve err = %v, want ConflictError (store.ErrConflict)", err)
	}
	if conflict.ReservationID != b.ID {
		t.Fatalf("conflict ReservationID = %d, want %d", conflict.ReservationID, b.ID)
	}
	if len(conflict.Overlaps) != 1 || conflict.Overlaps[0].ID != a.ID {
		t.Fatalf("conflict overlaps = %+v, want just reservation %d", conflict.Overlaps, a.ID)
	}
	cur, err := svc.Get(ctx, ownerB, b.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if cur.Status != domain.StatusPending {
		t.Fatalf("status = %q, want still pending", cur.Status)
	}
	if n := countAudit(t, s, "reservation.approved", admin); n != 0 {
		t.Fatalf("approved audit rows = %d, want 0", n)
	}

	// Pending-only overlaps never block an approve.
	p := mustCreate(t, svc, ownerA, "2027-01-15", "2027-01-17")
	if _, err := svc.Approve(ctx, admin, p.ID, false); err != nil {
		t.Fatalf("approve over pending-only overlap: %v", err)
	}
}

func TestForceApproveOverApproved(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerA := createUser(t, s, "a@example.com", "user")
	ownerC := createUser(t, s, "c@example.com", "user")
	ownerB := createUser(t, s, "b@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	a := mustCreate(t, svc, ownerA, "2027-01-10", "2027-01-14")
	setStatusID(t, s, a.ID, "approved")
	c := mustCreate(t, svc, ownerC, "2027-01-13", "2027-01-15")
	setStatusID(t, s, c.ID, "approved")
	b := mustCreate(t, svc, ownerB, "2027-01-13", "2027-01-16")

	got, err := svc.Approve(ctx, admin, b.ID, true)
	if err != nil {
		t.Fatalf("force Approve: %v", err)
	}
	if got.Status != domain.StatusApproved || !got.ForceApproved {
		t.Fatalf("status/force = %q/%v, want approved/true", got.Status, got.ForceApproved)
	}
	d := auditDetails(t, s, "reservation.approved")
	if d["force"] != true {
		t.Fatalf("audit details = %v, want force=true", d)
	}

	// B's owner gets an approved mail that mentions the forced overlap.
	body := outboxBody(t, s, "reservation.approved", "b@example.com")
	if !strings.Contains(body, a.Range.Start) || !strings.Contains(strings.ToLower(body), "overlap") {
		t.Fatalf("approved mail body = %q, want overlap mention with %s", body, a.Range.Start)
	}
	if !strings.Contains(body, svcGuestLink) {
		t.Errorf("approved mail body missing guest link: %q", body)
	}

	// Each affected owner gets exactly one overlapped_force mail.
	if n := countOutbox(t, s, "reservation.overlapped_force", "a@example.com"); n != 1 {
		t.Fatalf("overlapped_force to a = %d, want 1", n)
	}
	if n := countOutbox(t, s, "reservation.overlapped_force", "c@example.com"); n != 1 {
		t.Fatalf("overlapped_force to c = %d, want 1", n)
	}
	fb := outboxBody(t, s, "reservation.overlapped_force", "a@example.com")
	if !strings.Contains(fb, b.Range.Start) || !strings.Contains(fb, a.Range.Start) {
		t.Fatalf("overlapped_force body = %q, want both ranges", fb)
	}
	if !strings.Contains(fb, svcGuestLink) {
		t.Errorf("overlapped_force body missing guest link: %q", fb)
	}
}

func TestForceApproveDedupesAffectedOwners(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerA := createUser(t, s, "a@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	// Same owner holds two approved rows; both overlap the new one.
	a1 := mustCreate(t, svc, ownerA, "2027-01-10", "2027-01-12")
	setStatusID(t, s, a1.ID, "approved")
	a2 := mustCreate(t, svc, ownerA, "2027-01-14", "2027-01-16")
	setStatusID(t, s, a2.ID, "approved")
	b := mustCreate(t, svc, ownerA, "2027-01-11", "2027-01-15")

	if _, err := svc.Approve(ctx, admin, b.ID, true); err != nil {
		t.Fatalf("force Approve: %v", err)
	}
	if n := countOutbox(t, s, "reservation.overlapped_force", "a@example.com"); n != 1 {
		t.Fatalf("overlapped_force rows = %d, want 1 (deduped per owner)", n)
	}
}

func TestRejectPending(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	got, err := svc.Reject(ctx, admin, res.ID, "already booked that weekend")
	if err != nil {
		t.Fatalf("Reject: %v", err)
	}
	if got.Status != domain.StatusRejected {
		t.Fatalf("status = %q, want rejected", got.Status)
	}
	if got.DecidedBy == nil || *got.DecidedBy != admin {
		t.Fatalf("decided_by = %v, want %d", got.DecidedBy, admin)
	}
	if n := countAudit(t, s, "reservation.rejected", admin); n != 1 {
		t.Fatalf("rejected audit rows = %d, want 1", n)
	}
	d := auditDetails(t, s, "reservation.rejected")
	if d["reason"] != "already booked that weekend" {
		t.Fatalf("audit details = %v, want reason", d)
	}
	body := outboxBody(t, s, "reservation.rejected", "owner@example.com")
	if !strings.Contains(body, "already booked that weekend") {
		t.Fatalf("rejected mail body = %q, want reason", body)
	}
	if !strings.Contains(body, svcGuestLink) {
		t.Errorf("rejected mail body missing guest link: %q", body)
	}

	// Non-pending and unknown behave like approve.
	if _, err := svc.Reject(ctx, admin, res.ID, ""); !errors.Is(err, domain.ErrBadTransition) {
		t.Fatalf("Reject rejected-row err = %v, want ErrBadTransition", err)
	}
	if _, err := svc.Reject(ctx, admin, 9999, ""); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Reject unknown err = %v, want ErrNotFound", err)
	}
	other := createUser(t, s, "other@example.com", "user")
	p2 := mustCreate(t, svc, owner, "2027-01-20", "2027-01-21")
	if _, err := svc.Reject(ctx, other, p2.ID, ""); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("Reject by non-admin err = %v, want ErrNotAdmin", err)
	}
}

func TestAdminQueue(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerA := createUser(t, s, "a@example.com", "user")
	ownerB := createUser(t, s, "b@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	// Approved anchor; two pending requests overlap it (and each other).
	appr := mustCreate(t, svc, ownerA, "2027-01-10", "2027-01-14")
	setStatusID(t, s, appr.ID, "approved")

	// Create the newer request first so ordering must come from requested_at.
	newer := mustCreate(t, svc, ownerB, "2027-01-13", "2027-01-15")
	older := mustCreate(t, svc, ownerA, "2027-01-12", "2027-01-13")
	// Terminal rows must not appear in the queue or its annotations.
	rejected := mustCreate(t, svc, ownerB, "2027-01-12", "2027-01-13")
	setStatusID(t, s, rejected.ID, "rejected")

	// Stagger requested_at: older asked first despite being created second.
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE reservations SET requested_at = ? WHERE id IN (?, ?)`,
		"2027-01-03T00:00:00Z", appr.ID, older.ID); err != nil {
		t.Fatalf("age requested_at: %v", err)
	}
	if _, err := s.DB().ExecContext(ctx,
		`UPDATE reservations SET requested_at = ? WHERE id IN (?, ?)`,
		"2027-01-04T00:00:00Z", newer.ID, rejected.ID); err != nil {
		t.Fatalf("age requested_at: %v", err)
	}

	queue, err := svc.AdminQueue(ctx)
	if err != nil {
		t.Fatalf("AdminQueue: %v", err)
	}
	if !equalIDs(idsOfEntries(queue), []int64{older.ID, newer.ID}) {
		t.Fatalf("queue order = %v, want [%d %d] (oldest first)", idsOfEntries(queue), older.ID, newer.ID)
	}

	// The approved anchor is not in the queue but annotates both entries.
	first := queue[0]
	if first.Reservation.ID != older.ID {
		t.Fatalf("first entry = %d, want %d", first.Reservation.ID, older.ID)
	}
	if !hasOverlap(first.Overlaps, appr.ID, domain.StatusApproved) {
		t.Fatalf("older overlaps = %+v, want approved %d", first.Overlaps, appr.ID)
	}
	if !hasOverlap(first.Overlaps, newer.ID, domain.StatusPending) {
		t.Fatalf("older overlaps = %+v, want pending %d", first.Overlaps, newer.ID)
	}
	if hasOverlap(first.Overlaps, older.ID, domain.StatusPending) {
		t.Fatal("queue entry lists itself as an overlap")
	}
	if hasOverlap(first.Overlaps, rejected.ID, domain.StatusRejected) {
		t.Fatal("queue entry lists a rejected reservation as an overlap")
	}
	// Annotations carry timestamps so admins can see who asked first.
	for _, o := range first.Overlaps {
		if o.RequestedAt.IsZero() {
			t.Fatalf("overlap %d has zero RequestedAt", o.ID)
		}
	}

	second := queue[1]
	if !hasOverlap(second.Overlaps, appr.ID, domain.StatusApproved) {
		t.Fatalf("newer overlaps = %+v, want approved %d", second.Overlaps, appr.ID)
	}

	// Approving the older one unforced still conflicts over the approved anchor.
	if _, err := svc.Approve(ctx, admin, older.ID, false); err == nil {
		t.Fatal("approve over approved anchor without force: want conflict")
	}
}

func idsOfEntries(entries []service.QueueEntry) []int64 {
	out := make([]int64, len(entries))
	for i, e := range entries {
		out[i] = e.Reservation.ID
	}
	return out
}

func hasOverlap(overlaps []store.Reservation, id int64, status domain.Status) bool {
	for _, o := range overlaps {
		if o.ID == id && o.Status == status {
			return true
		}
	}
	return false
}
