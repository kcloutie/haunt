package store_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

var errRollback = errors.New("rollback requested")

func TestRulesSeeded(t *testing.T) {
	s := openStore(t)

	rules, err := s.GetRules(t.Context())
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}
	if rules.Version != 1 {
		t.Errorf("seeded version = %d, want 1", rules.Version)
	}
	if strings.TrimSpace(rules.Body) == "" {
		t.Error("seeded rules body should not be empty")
	}
	if rules.UpdatedAt.IsZero() {
		t.Error("seeded updated_at should be set")
	}
}

func TestUpdateRulesBumpsVersion(t *testing.T) {
	s := openStore(t)

	updated, err := s.UpdateRules(t.Context(), "Quiet hours after 10pm.")
	if err != nil {
		t.Fatalf("UpdateRules: %v", err)
	}
	if updated.Version != 2 {
		t.Errorf("version = %d, want 2", updated.Version)
	}
	if updated.Body != "Quiet hours after 10pm." {
		t.Errorf("body = %q, want updated text", updated.Body)
	}

	got, err := s.GetRules(t.Context())
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}
	if *got != *updated {
		t.Errorf("GetRules = %+v, want %+v", got, updated)
	}

	if _, err := s.UpdateRules(t.Context(), "No events."); err != nil {
		t.Fatalf("second UpdateRules: %v", err)
	}
	got, err = s.GetRules(t.Context())
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}
	if got.Version != 3 {
		t.Errorf("version = %d, want 3", got.Version)
	}
}

func TestUpdateRulesTxRollback(t *testing.T) {
	s := openStore(t)
	before, err := s.GetRules(t.Context())
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}

	if err := s.WithTx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.UpdateRules(t.Context(), "discarded"); err != nil {
			return err
		}
		return errRollback
	}); !errors.Is(err, errRollback) {
		t.Fatalf("WithTx err = %v, want rollback sentinel", err)
	}

	after, err := s.GetRules(t.Context())
	if err != nil {
		t.Fatalf("GetRules: %v", err)
	}
	if after.Version != before.Version || after.Body != before.Body {
		t.Errorf("rolled-back rules changed: %+v -> %+v", before, after)
	}
}

func TestReservationRulesVersionRoundTrip(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	userID := mustUser(t, s, "guest@example.com", "user")

	res, err := s.CreateReservation(ctx, &store.Reservation{
		OwnerID:      userID,
		Range:        domain.DateRange{Start: "2027-01-10", End: "2027-01-11"},
		Status:       domain.StatusPending,
		RulesVersion: 4,
	})
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if res.RulesVersion != 4 {
		t.Errorf("returned RulesVersion = %d, want 4", res.RulesVersion)
	}

	got, err := s.GetReservation(ctx, res.ID)
	if err != nil {
		t.Fatalf("GetReservation: %v", err)
	}
	if got.RulesVersion != 4 {
		t.Errorf("stored RulesVersion = %d, want 4", got.RulesVersion)
	}

	// Rows created without an acknowledgment keep the 0 default.
	bare, err := s.CreateReservation(ctx, &store.Reservation{
		OwnerID: userID,
		Range:   domain.DateRange{Start: "2027-02-10", End: "2027-02-11"},
		Status:  domain.StatusPending,
	})
	if err != nil {
		t.Fatalf("CreateReservation: %v", err)
	}
	if bare.RulesVersion != 0 {
		t.Errorf("default RulesVersion = %d, want 0", bare.RulesVersion)
	}
}
