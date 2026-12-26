package service_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

// setStatusID forces a reservation status directly (test fixture setup; real
// transitions go through the service).
func setStatusID(t *testing.T, s *store.Store, resID int64, status string) {
	t.Helper()
	if _, err := s.DB().ExecContext(t.Context(),
		`UPDATE reservations SET status = ? WHERE id = ?`, status, resID); err != nil {
		t.Fatalf("set status: %v", err)
	}
}

// countAudit counts audit rows for an action attributed to a given actor.
func countAudit(t *testing.T, s *store.Store, action string, actorID int64) int {
	t.Helper()
	var n int
	err := s.DB().QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM audit_log WHERE action = ? AND actor_id = ?`, action, actorID).Scan(&n)
	if err != nil {
		t.Fatalf("count audit: %v", err)
	}
	return n
}

// mustCreate requests a range (acknowledging the current house rules) and
// fails the test on error.
func mustCreate(t *testing.T, svc *service.ReservationService, ownerID int64, start, end string) *store.Reservation {
	t.Helper()
	res, err := svc.CreateRequest(t.Context(), ownerID, domain.DateRange{Start: start, End: end}, "", curAck(t, svc))
	if err != nil {
		t.Fatalf("CreateRequest(%s..%s): %v", start, end, err)
	}
	return res
}

func idsOf(res []store.Reservation) []int64 {
	out := make([]int64, len(res))
	for i, r := range res {
		out[i] = r.ID
	}
	return out
}

func equalIDs(got, want []int64) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestListVisible(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	other := createUser(t, s, "other@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	pendA := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	apprB := mustCreate(t, svc, owner, "2027-01-15", "2027-01-16")
	rejC := mustCreate(t, svc, owner, "2027-01-20", "2027-01-21")
	cancD := mustCreate(t, svc, owner, "2027-01-25", "2027-01-26")
	pendE := mustCreate(t, svc, other, "2027-01-30", "2027-01-31")
	rejF := mustCreate(t, svc, other, "2027-02-05", "2027-02-06")
	setStatusID(t, s, apprB.ID, "approved")
	setStatusID(t, s, rejC.ID, "rejected")
	setStatusID(t, s, cancD.ID, "cancelled")
	setStatusID(t, s, rejF.ID, "rejected")

	// A plain user sees all pending+approved plus their own terminal rows.
	got, err := svc.ListVisible(ctx, other)
	if err != nil {
		t.Fatalf("ListVisible(other): %v", err)
	}
	if want := []int64{pendA.ID, apprB.ID, pendE.ID, rejF.ID}; !equalIDs(idsOf(got), want) {
		t.Errorf("other sees %v, want %v", idsOf(got), want)
	}

	// The owner sees their own rejected/cancelled rows and everyone's live
	// rows, but not other people's terminal rows.
	got, err = svc.ListVisible(ctx, owner)
	if err != nil {
		t.Fatalf("ListVisible(owner): %v", err)
	}
	if want := []int64{pendA.ID, apprB.ID, rejC.ID, cancD.ID, pendE.ID}; !equalIDs(idsOf(got), want) {
		t.Errorf("owner sees %v, want %v", idsOf(got), want)
	}

	// Admins see everything.
	got, err = svc.ListVisible(ctx, admin)
	if err != nil {
		t.Fatalf("ListVisible(admin): %v", err)
	}
	if want := []int64{pendA.ID, apprB.ID, rejC.ID, cancD.ID, pendE.ID, rejF.ID}; !equalIDs(idsOf(got), want) {
		t.Errorf("admin sees %v, want %v", idsOf(got), want)
	}
}

func TestOwnerWithdrawPending(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	got, err := svc.Cancel(ctx, owner, res.ID)
	if err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if got.Status != domain.StatusCancelled {
		t.Errorf("status = %q, want cancelled", got.Status)
	}
	if n := countAudit(t, s, "reservation.cancelled", owner); n != 1 {
		t.Errorf("reservation.cancelled audit rows = %d, want 1", n)
	}
	// Owner-initiated actions send no mail (Product Rule 9).
	if rs := outboxRecipients(t, s, "reservation.cancelled_by_admin"); len(rs) != 0 {
		t.Errorf("owner cancel must not enqueue admin-cancel mail, got %v", rs)
	}
}

func TestOwnerCancelApprovedCutoff(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	svc := newSvc(t, s, nil)

	// Local today is 2027-01-04 (fixedClock). A stay starting exactly today
	// is not strictly in the future, so self-cancel must fail.
	today := mustCreate(t, svc, owner, "2027-01-04", "2027-01-05")
	setStatusID(t, s, today.ID, "approved")
	if _, err := svc.Cancel(ctx, owner, today.ID); !errors.Is(err, domain.ErrCancelTooLate) {
		t.Errorf("cancel starting today err = %v, want ErrCancelTooLate", err)
	}

	// Starting tomorrow is strictly future: allowed.
	tomorrow := mustCreate(t, svc, owner, "2027-01-05", "2027-01-06")
	setStatusID(t, s, tomorrow.ID, "approved")
	got, err := svc.Cancel(ctx, owner, tomorrow.ID)
	if err != nil {
		t.Fatalf("cancel starting tomorrow: %v", err)
	}
	if got.Status != domain.StatusCancelled {
		t.Errorf("status = %q, want cancelled", got.Status)
	}
}

func TestCancelTerminalIsBadTransition(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	setStatusID(t, s, res.ID, "rejected")
	if _, err := svc.Cancel(ctx, owner, res.ID); !errors.Is(err, domain.ErrBadTransition) {
		t.Errorf("err = %v, want ErrBadTransition", err)
	}
}

func TestCancelByStranger(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	stranger := createUser(t, s, "stranger@example.com", "user")
	svc := newSvc(t, s, nil)

	// Pending rows are visible to everyone but only owner/admin may cancel.
	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	if _, err := svc.Cancel(ctx, stranger, res.ID); !errors.Is(err, domain.ErrNotOwner) {
		t.Errorf("cancel pending as stranger err = %v, want ErrNotOwner", err)
	}

	// Terminal rows are invisible to strangers: 404 semantics, not 403.
	setStatusID(t, s, res.ID, "cancelled")
	if _, err := svc.Cancel(ctx, stranger, res.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("cancel terminal as stranger err = %v, want ErrNotFound", err)
	}

	if n := countAudit(t, s, "reservation.cancelled", stranger); n != 0 {
		t.Errorf("stranger cancel must not audit, got %d rows", n)
	}
}

func TestAdminCancelEnqueuesOwnerMail(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	setStatusID(t, s, res.ID, "approved")
	got, err := svc.Cancel(ctx, admin, res.ID) // admin cancels at any time
	if err != nil {
		t.Fatalf("admin Cancel: %v", err)
	}
	if got.Status != domain.StatusCancelled {
		t.Errorf("status = %q, want cancelled", got.Status)
	}
	if rs := outboxRecipients(t, s, "reservation.cancelled_by_admin"); len(rs) != 1 || rs[0] != "owner@example.com" {
		t.Errorf("cancelled_by_admin recipients = %v, want [owner@example.com]", rs)
	}
	if body := outboxBody(t, s, "reservation.cancelled_by_admin", "owner@example.com"); !strings.Contains(body, svcGuestLink) {
		t.Errorf("cancelled_by_admin body missing guest link: %q", body)
	}
	if n := countAudit(t, s, "reservation.cancelled", admin); n != 1 {
		t.Errorf("audit actor = %d rows, want 1", n)
	}

	// An admin cancelling their own reservation notifies nobody.
	own := mustCreate(t, svc, admin, "2027-02-10", "2027-02-11")
	if _, err := svc.Cancel(ctx, admin, own.ID); err != nil {
		t.Fatalf("admin cancel own: %v", err)
	}
	if rs := outboxRecipients(t, s, "reservation.cancelled_by_admin"); len(rs) != 1 {
		t.Errorf("self-cancel must not enqueue mail, got %v", rs)
	}
}

func TestDeleteTerminalByOwner(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	stranger := createUser(t, s, "stranger@example.com", "user")
	svc := newSvc(t, s, nil)

	res := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	setStatusID(t, s, res.ID, "cancelled")

	// Stranger cannot even see it.
	if err := svc.Delete(ctx, stranger, res.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("delete as stranger err = %v, want ErrNotFound", err)
	}

	if err := svc.Delete(ctx, owner, res.ID); err != nil {
		t.Fatalf("owner Delete: %v", err)
	}
	if _, err := svc.Get(ctx, owner, res.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("Get after delete err = %v, want ErrNotFound", err)
	}
	if n := countAudit(t, s, "reservation.deleted", owner); n != 1 {
		t.Errorf("reservation.deleted audit rows = %d, want 1", n)
	}

	// Non-terminal rows cannot be deleted.
	live := mustCreate(t, svc, owner, "2027-01-20", "2027-01-21")
	if err := svc.Delete(ctx, owner, live.ID); !errors.Is(err, domain.ErrBadTransition) {
		t.Errorf("delete pending err = %v, want ErrBadTransition", err)
	}
}

func TestAdminDeleteOthersRows(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	// Admins may delete other people's terminal rows to clean up stale
	// rejected/cancelled requests; the audit row records who did it and no
	// mail goes to the guest.
	rejected := mustCreate(t, svc, owner, "2027-01-10", "2027-01-12")
	setStatusID(t, s, rejected.ID, "rejected")

	outboxBefore := outboxCount(t, s)
	if err := svc.Delete(ctx, admin, rejected.ID); err != nil {
		t.Fatalf("admin delete other's terminal row err = %v, want nil", err)
	}
	if _, err := s.GetReservation(ctx, rejected.ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("reservation %d still exists after admin delete", rejected.ID)
	}
	if n := countAudit(t, s, "reservation.deleted", admin); n != 1 {
		t.Errorf("deleted audit attributed to admin = %d rows, want 1", n)
	}
	if n := outboxCount(t, s); n != outboxBefore {
		t.Errorf("admin delete enqueued %d emails, want 0", n-outboxBefore)
	}

	// Live rows (pending or approved) stay protected from admin deletion.
	pending := mustCreate(t, svc, owner, "2027-02-10", "2027-02-12")
	if err := svc.Delete(ctx, admin, pending.ID); !errors.Is(err, domain.ErrBadTransition) {
		t.Errorf("admin delete other's pending row err = %v, want ErrBadTransition", err)
	}
	approved := mustCreate(t, svc, owner, "2027-03-10", "2027-03-12")
	setStatusID(t, s, approved.ID, "approved")
	if err := svc.Delete(ctx, admin, approved.ID); !errors.Is(err, domain.ErrBadTransition) {
		t.Errorf("admin delete other's approved row err = %v, want ErrBadTransition", err)
	}
}
