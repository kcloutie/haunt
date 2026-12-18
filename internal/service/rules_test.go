package service_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
)

// curAck returns the rules version currently in force, i.e. what an honest
// guest who just read the page would acknowledge.
func curAck(t *testing.T, svc *service.ReservationService) int64 {
	t.Helper()
	rules, err := svc.Rules(t.Context())
	if err != nil {
		t.Fatalf("Rules: %v", err)
	}
	return rules.Version
}

func TestCreateRequestRequiresRulesAck(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	// No acknowledgment at all.
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", 0); !errors.Is(err, service.ErrRulesNotAccepted) {
		t.Fatalf("ack=0 err = %v, want ErrRulesNotAccepted", err)
	}
	// A version number that was never issued is not an acknowledgment either.
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", 99); !errors.Is(err, service.ErrRulesStale) {
		t.Fatalf("ack=99 err = %v, want ErrRulesStale", err)
	}

	visible, err := svc.ListVisible(ctx, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(visible) != 0 {
		t.Fatalf("visible reservations = %d, want 0 (rejected requests must not persist)", len(visible))
	}
}

func TestCreateRequestRejectsStaleAck(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	oldAck := curAck(t, svc)
	if _, err := svc.UpdateRules(ctx, admin, "No fires after dark."); err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}

	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", oldAck); !errors.Is(err, service.ErrRulesStale) {
		t.Fatalf("stale ack err = %v, want ErrRulesStale", err)
	}

	// Acknowledging the new version succeeds.
	res, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", curAck(t, svc))
	if err != nil {
		t.Fatalf("CreateRequest with current ack: %v", err)
	}
	rules, err := svc.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.RulesVersion != rules.Version {
		t.Errorf("RulesVersion = %d, want %d", res.RulesVersion, rules.Version)
	}
}

func TestUpdateRulesBumpsAndAudits(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	before, err := svc.Rules(ctx)
	if err != nil {
		t.Fatalf("Rules: %v", err)
	}
	updated, err := svc.UpdateRules(ctx, admin, "Quiet hours after 10pm.")
	if err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}
	if updated.Version != before.Version+1 {
		t.Errorf("version = %d, want %d", updated.Version, before.Version+1)
	}
	if updated.Body != "Quiet hours after 10pm." {
		t.Errorf("body = %q", updated.Body)
	}
	if n := countAudit(t, s, "rules.update", admin); n != 1 {
		t.Fatalf("rules.update audit rows = %d, want 1", n)
	}

	if _, err := svc.UpdateRules(ctx, admin, "   "); !errors.Is(err, service.ErrRulesEmpty) {
		t.Errorf("blank body err = %v, want ErrRulesEmpty", err)
	}
	if _, err := svc.UpdateRules(ctx, admin, strings.Repeat("x", service.MaxRulesLen+1)); !errors.Is(err, service.ErrRulesTooLong) {
		t.Errorf("oversize body err = %v, want ErrRulesTooLong", err)
	}

	user := createUser(t, s, "renter@example.com", "user")
	if _, err := svc.UpdateRules(ctx, user, "hijacked"); !errors.Is(err, service.ErrNotAdmin) {
		t.Errorf("non-admin UpdateRules err = %v, want ErrNotAdmin", err)
	}
}

func TestApproveRejectsStaleAgreement(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := createUser(t, s, "owner@example.com", "user")
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	res, err := svc.CreateRequest(ctx, owner, domain.DateRange{Start: "2027-01-10", End: "2027-01-12"}, "", curAck(t, svc))
	if err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}

	if _, err := svc.UpdateRules(ctx, admin, "New rules: no parties."); err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}

	if _, err := svc.Approve(ctx, admin, res.ID, false); !errors.Is(err, service.ErrRulesStale) {
		t.Fatalf("Approve err = %v, want ErrRulesStale", err)
	}
	cur, err := svc.Get(ctx, owner, res.ID)
	if err != nil {
		t.Fatal(err)
	}
	if cur.Status != domain.StatusPending {
		t.Fatalf("status = %q, want still pending", cur.Status)
	}

	// The guest re-acknowledges by resubmitting the request under the new
	// version; approving that one goes through.
	res2, err := svc.CreateRequest(ctx, owner, domain.DateRange{Start: "2027-01-15", End: "2027-01-16"}, "", curAck(t, svc))
	if err != nil {
		t.Fatalf("re-acked CreateRequest: %v", err)
	}
	if _, err := svc.Approve(ctx, admin, res2.ID, false); err != nil {
		t.Fatalf("Approve after re-ack: %v", err)
	}
}

func TestCreateApprovedRecordsCurrentRules(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	res, err := svc.CreateApproved(ctx, admin, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", false)
	if err != nil {
		t.Fatalf("CreateApproved: %v", err)
	}
	rules, err := svc.Rules(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if res.RulesVersion != rules.Version {
		t.Errorf("RulesVersion = %d, want current %d", res.RulesVersion, rules.Version)
	}
}
