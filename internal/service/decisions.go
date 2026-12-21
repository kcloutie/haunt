package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/notify"
	"github.com/kcloutier/haunt/internal/store"
)

// ErrNotAdmin rejects admin-only actions from accounts that are not active
// admins. Disabled accounts fail the same way: no admin powers either way.
var ErrNotAdmin = errors.New("admin role required")

// ConflictError reports an approve attempt on a pending reservation that
// overlaps already-approved reservations. Nothing changed; re-approve with
// force to accept the overlap. errors.Is(err, store.ErrConflict) matches so
// HTTP can map it to 409 with the overlap list in the body.
type ConflictError struct {
	ReservationID int64
	Overlaps      []store.Reservation // approved rows blocking an unforced approve
}

func (e *ConflictError) Error() string {
	if e.ReservationID == 0 { // direct create: the row does not exist yet
		return fmt.Sprintf("new reservation overlaps %d approved reservation(s); retry with force",
			len(e.Overlaps))
	}
	return fmt.Sprintf("reservation %d overlaps %d approved reservation(s); re-approve with force",
		e.ReservationID, len(e.Overlaps))
}

// Unwrap lets callers match the conflict with errors.Is(err, store.ErrConflict).
func (e *ConflictError) Unwrap() error { return store.ErrConflict }

// QueueEntry is one pending reservation in the admin queue, annotated with
// the non-terminal reservations that overlap it (status and requested_at
// included) so admins can see who asked first.
type QueueEntry struct {
	Reservation store.Reservation
	Overlaps    []store.Reservation
}

// decisionDetails is the audit_log details JSON for approve and reject.
type decisionDetails struct {
	PriorStatus string `json:"prior_status"`
	Force       bool   `json:"force,omitempty"`
	Reason      string `json:"reason,omitempty"`
}

// requireAdmin loads the actor and requires an active admin role.
func requireAdmin(ctx context.Context, tx *store.Tx, id int64) (*store.User, error) {
	u, err := tx.GetUser(ctx, id)
	if err != nil {
		return nil, err // store.ErrNotFound for unknown actors
	}
	if u.Role != "admin" || u.Disabled {
		return nil, ErrNotAdmin
	}
	return u, nil
}

// Approve moves a pending reservation to approved. The guest's house-rules
// acknowledgment must still match the current version; if an admin edited the
// rules after the request, approval is blocked until the guest re-acknowledges
// (re-submits). Overlaps with already approved reservations require force;
// without it nothing changes and a *ConflictError lists the blockers. A forced
// approve stamps force_approved and notifies each owner whose approved
// reservation is now overlapped. The conflict check, status flip, audit row,
// and outbox rows run in one IMMEDIATE transaction so two admins cannot both
// approve the same row or slip past each other's conflict check.
func (s *ReservationService) Approve(ctx context.Context, adminID, resID int64, force bool) (*store.Reservation, error) {
	var decided *store.Reservation
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, adminID); err != nil {
			return err
		}
		res, err := tx.GetReservation(ctx, resID)
		if err != nil {
			return err // store.ErrNotFound for unknown ids
		}
		if res.Status != domain.StatusPending {
			return fmt.Errorf("approve %d: %w (status %q)", resID, domain.ErrBadTransition, res.Status)
		}
		rules, err := tx.GetRules(ctx)
		if err != nil {
			return err
		}
		if err := checkRulesAck(rules, res.RulesVersion); err != nil {
			return fmt.Errorf("approve %d: guest must re-accept the house rules: %w", resID, err)
		}
		blocked, err := tx.ListOverlapping(ctx, res.Range, domain.StatusApproved)
		if err != nil {
			return err
		}
		if len(blocked) > 0 && !force {
			return &ConflictError{ReservationID: resID, Overlaps: blocked}
		}
		forced := len(blocked) > 0
		if err := tx.UpdateDecision(ctx, resID, domain.StatusPending, domain.StatusApproved, adminID, s.clock(), forced); err != nil {
			return err // store.ErrConflict when another admin decided first
		}
		details, err := json.Marshal(decisionDetails{PriorStatus: string(res.Status), Force: forced})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &adminID, "reservation.approved", "reservation", resID, string(details)); err != nil {
			return err
		}
		if decided, err = tx.GetReservation(ctx, resID); err != nil {
			return err
		}
		owner, err := tx.GetUser(ctx, res.OwnerID)
		if err != nil {
			return err
		}
		subject, bodyText, bodyHTML, err := notify.Render(notify.EventApproved, notify.Data{
			RecipientName: owner.Name, RecipientEmail: owner.Email,
			Range: res.Range, Forced: forced, Blocked: emailRanges(blocked),
			AppURL: s.appLink(guestReservationsPath),
		})
		if err != nil {
			return err
		}
		if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
			Event:     string(notify.EventApproved),
			Recipient: owner.Email,
			Subject:   subject,
			BodyText:  bodyText,
			BodyHTML:  bodyHTML,
		}); err != nil {
			return err
		}
		if forced {
			return s.notifyOverlappedOwners(ctx, tx, res.Range, blocked)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decided, nil
}

// Reject moves a pending reservation to rejected with an optional reason the
// owner is told about. Only pending rows can be rejected; terminal rows are
// final (cancel instead).
func (s *ReservationService) Reject(ctx context.Context, adminID, resID int64, reason string) (*store.Reservation, error) {
	var decided *store.Reservation
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, adminID); err != nil {
			return err
		}
		res, err := tx.GetReservation(ctx, resID)
		if err != nil {
			return err // store.ErrNotFound for unknown ids
		}
		if res.Status != domain.StatusPending {
			return fmt.Errorf("reject %d: %w (status %q)", resID, domain.ErrBadTransition, res.Status)
		}
		if err := tx.UpdateDecision(ctx, resID, domain.StatusPending, domain.StatusRejected, adminID, s.clock(), false); err != nil {
			return err // store.ErrConflict when another admin decided first
		}
		details, err := json.Marshal(decisionDetails{PriorStatus: string(res.Status), Reason: reason})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &adminID, "reservation.rejected", "reservation", resID, string(details)); err != nil {
			return err
		}
		if decided, err = tx.GetReservation(ctx, resID); err != nil {
			return err
		}
		owner, err := tx.GetUser(ctx, res.OwnerID)
		if err != nil {
			return err
		}
		subject, bodyText, bodyHTML, err := notify.Render(notify.EventRejected, notify.Data{
			RecipientName: owner.Name, RecipientEmail: owner.Email,
			Range: res.Range, Reason: reason,
			AppURL: s.appLink(guestReservationsPath),
		})
		if err != nil {
			return err
		}
		if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
			Event:     string(notify.EventRejected),
			Recipient: owner.Email,
			Subject:   subject,
			BodyText:  bodyText,
			BodyHTML:  bodyHTML,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decided, nil
}

// AdminQueue lists pending reservations oldest-first (requested_at, the same
// order decisions are made in) with overlap annotations. Terminal rows never
// appear as entries or annotations: a rejected or cancelled reservation does
// not block anything.
func (s *ReservationService) AdminQueue(ctx context.Context) ([]QueueEntry, error) {
	var entries []QueueEntry
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		pending, err := tx.ListByStatus(ctx, domain.StatusPending)
		if err != nil {
			return err
		}
		for _, p := range pending {
			overlaps, err := tx.ListOverlapping(ctx, p.Range) // default: pending + approved
			if err != nil {
				return err
			}
			kept := overlaps[:0]
			for _, o := range overlaps {
				if o.ID != p.ID {
					kept = append(kept, o)
				}
			}
			entries = append(entries, QueueEntry{Reservation: p, Overlaps: kept})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}

// notifyOverlappedOwners sends one reservation.overlapped_force mail per
// affected owner (deduped when they hold several overlapped rows), in order
// of first appearance so outbox rows are deterministic.
func (s *ReservationService) notifyOverlappedOwners(ctx context.Context, tx *store.Tx, forced domain.DateRange, blocked []store.Reservation) error {
	var ownerIDs []int64
	byOwner := make(map[int64][]store.Reservation, len(blocked))
	for _, b := range blocked {
		if _, seen := byOwner[b.OwnerID]; !seen {
			ownerIDs = append(ownerIDs, b.OwnerID)
		}
		byOwner[b.OwnerID] = append(byOwner[b.OwnerID], b)
	}
	for _, id := range ownerIDs {
		owner, err := tx.GetUser(ctx, id)
		if err != nil {
			return err
		}
		subject, bodyText, bodyHTML, err := notify.Render(notify.EventOverlappedForce, notify.Data{
			RecipientName: owner.Name, RecipientEmail: owner.Email,
			Range: forced, Blocked: emailRanges(byOwner[id]),
			AppURL: s.appLink(guestReservationsPath),
		})
		if err != nil {
			return err
		}
		if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
			Event:     string(notify.EventOverlappedForce),
			Recipient: owner.Email,
			Subject:   subject,
			BodyText:  bodyText,
			BodyHTML:  bodyHTML,
		}); err != nil {
			return err
		}
	}
	return nil
}

// emailRanges projects reservations to their date ranges for mail templates.
func emailRanges(rs []store.Reservation) []domain.DateRange {
	out := make([]domain.DateRange, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Range)
	}
	return out
}
