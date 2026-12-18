package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// directDetails is the audit_log details JSON for admin direct creates.
type directDetails struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Note  string `json:"note,omitempty"`
	Force bool   `json:"force,omitempty"`
}

// CreateApproved records a reservation that lands as approved immediately
// (build plan, Product Rule 5: admin direct create). It exists for backfilling
// past dates, so the not-past rule is skipped; range validation still applies.
// Overlaps with already approved reservations require force, the same gate as
// Approve: force is the only way to stack approved days (Product Rule 4). No
// mail is sent; direct creates are visible in the calendar without one. The
// admin is recorded as owner and decider, the row is audited, and it carries
// the current house-rules version as its acknowledgment.
func (s *ReservationService) CreateApproved(ctx context.Context, adminID int64, rng domain.DateRange, note string, force bool) (*store.Reservation, error) {
	if len(note) > MaxNoteLen {
		return nil, fmt.Errorf("%w: maximum is %d characters", ErrNoteTooLong, MaxNoteLen)
	}
	if err := rng.Validate(); err != nil {
		return nil, err
	}

	var created *store.Reservation
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, adminID); err != nil {
			return err
		}
		blocked, err := tx.ListOverlapping(ctx, rng, domain.StatusApproved)
		if err != nil {
			return err
		}
		if len(blocked) > 0 && !force {
			return &ConflictError{Overlaps: blocked}
		}
		now := s.clock().UTC()
		forced := len(blocked) > 0
		rules, err := tx.GetRules(ctx)
		if err != nil {
			return err
		}
		if created, err = tx.CreateReservation(ctx, &store.Reservation{
			OwnerID:       adminID,
			Range:         rng,
			Status:        domain.StatusApproved,
			Note:          note,
			RequestedAt:   now,
			DecidedBy:     &adminID,
			DecidedAt:     &now,
			ForceApproved: forced,
			RulesVersion:  rules.Version,
		}); err != nil {
			return err
		}
		details, err := json.Marshal(directDetails{
			Start: rng.Start, End: rng.End, Note: note, Force: forced,
		})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		return tx.CreateAudit(ctx, &adminID, "reservation.direct_created", "reservation", created.ID, string(details))
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}
