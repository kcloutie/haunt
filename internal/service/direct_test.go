package service_test

import (
	"errors"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

func TestDirectCreateApproved(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	// Past dates are allowed: direct create exists for backfilling.
	res, err := svc.CreateApproved(ctx, admin, domain.DateRange{Start: "2019-05-01", End: "2019-05-03"}, "backfill", false)
	if err != nil {
		t.Fatalf("CreateApproved: %v", err)
	}
	if res.Status != domain.StatusApproved {
		t.Fatalf("status = %q, want approved", res.Status)
	}
	if res.DecidedBy == nil || *res.DecidedBy != admin {
		t.Fatalf("decided_by = %v, want %d", res.DecidedBy, admin)
	}
	if res.DecidedAt == nil {
		t.Fatal("decided_at not set")
	}
	if res.ForceApproved {
		t.Fatal("force_approved set without overlaps")
	}
	if n := countAudit(t, s, "reservation.direct_created", admin); n != 1 {
		t.Fatalf("direct_created audit rows = %d, want 1", n)
	}
	// Direct creates send no mail (build plan, admin direct create).
	if n := countOutbox(t, s, "reservation.approved", "root@example.com"); n != 0 {
		t.Fatalf("outbox rows after direct create = %d, want 0", n)
	}
}

func TestDirectCreateConflictRequiresForce(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "root@example.com", "admin")
	svc := newSvc(t, s, nil)

	if _, err := svc.CreateApproved(ctx, admin, domain.DateRange{Start: "2030-08-10", End: "2030-08-15"}, "", false); err != nil {
		t.Fatalf("seed CreateApproved: %v", err)
	}

	clash := domain.DateRange{Start: "2030-08-14", End: "2030-08-20"}
	_, err := svc.CreateApproved(ctx, admin, clash, "", false)
	if !errors.Is(err, store.ErrConflict) {
		t.Fatalf("unforced overlapping create err = %v, want conflict", err)
	}
	var conflict *service.ConflictError
	if !errors.As(err, &conflict) || len(conflict.Overlaps) != 1 {
		t.Fatalf("err = %v, want ConflictError with 1 overlap", err)
	}

	res, err := svc.CreateApproved(ctx, admin, clash, "double booked", true)
	if err != nil {
		t.Fatalf("forced CreateApproved: %v", err)
	}
	if !res.ForceApproved {
		t.Fatal("force_approved not set on forced create")
	}
	if n := countAudit(t, s, "reservation.direct_created", admin); n != 2 {
		t.Fatalf("direct_created audit rows = %d, want 2", n)
	}
	if d := auditDetails(t, s, "reservation.direct_created"); d["force"] != true {
		t.Fatalf("audit details force = %v, want true", d["force"])
	}
}

func TestDirectCreateGuards(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	admin := createUser(t, s, "root@example.com", "admin")
	user := createUser(t, s, "pleb@example.com", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.CreateApproved(ctx, user, domain.DateRange{Start: "2030-01-01", End: "2030-01-02"}, "", false); !errors.Is(err, service.ErrNotAdmin) {
		t.Fatalf("non-admin create err = %v, want ErrNotAdmin", err)
	}
	if _, err := svc.CreateApproved(ctx, admin, domain.DateRange{Start: "2030-01-05", End: "2030-01-01"}, "", false); err == nil {
		t.Fatal("reversed range accepted")
	}
	if _, err := svc.CreateApproved(ctx, admin, domain.DateRange{Start: "garbage", End: "2030-01-05"}, "", false); err == nil {
		t.Fatal("unparsable date accepted")
	}
}
