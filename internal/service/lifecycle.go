package service

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/notify"
	"github.com/kcloutier/haunt/internal/store"
)

// visibleTo implements Product Rule 3: pending and approved rows are visible
// to every signed-in user; rejected and cancelled rows only to their owner
// and admins.
func visibleTo(res *store.Reservation, viewer *store.User) bool {
	if !res.Status.IsTerminal() {
		return true
	}
	return viewer.Role == "admin" || res.OwnerID == viewer.ID
}

// ListVisible returns every reservation the viewer may see, oldest start
// date first.
func (s *ReservationService) ListVisible(ctx context.Context, viewerID int64) ([]store.Reservation, error) {
	viewer, err := s.st.GetUser(ctx, viewerID)
	if err != nil {
		return nil, err
	}
	return s.st.ListForViewer(ctx, viewerID, viewer.Role == "admin")
}

// Get fetches one reservation. Rows invisible to the viewer report
// ErrNotFound, not ErrNotOwner, so private dates never leak their existence.
func (s *ReservationService) Get(ctx context.Context, viewerID, resID int64) (*store.Reservation, error) {
	viewer, err := s.st.GetUser(ctx, viewerID)
	if err != nil {
		return nil, err
	}
	res, err := s.st.GetReservation(ctx, resID)
	if err != nil {
		return nil, err
	}
	if !visibleTo(res, viewer) {
		return nil, store.ErrNotFound
	}
	return res, nil
}

// Cancel moves a pending or approved reservation to cancelled. The owner may
// withdraw any pending request and cancel an approved stay only while its
// start is strictly in the future (property timezone); admins may cancel at
// any time. Owner-initiated cancels send no mail; an admin cancelling someone
// else's reservation notifies the owner through the outbox.
func (s *ReservationService) Cancel(ctx context.Context, actorID, resID int64) (*store.Reservation, error) {
	var updated *store.Reservation
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		actor, err := tx.GetUser(ctx, actorID)
		if err != nil {
			return err
		}
		isAdmin := actor.Role == "admin"

		res, err := tx.GetReservation(ctx, resID)
		if err != nil {
			return err
		}
		if !visibleTo(res, actor) {
			return store.ErrNotFound // invisible private row: 404 semantics
		}
		if !isAdmin && actorID != res.OwnerID {
			return domain.ErrNotOwner
		}
		if !domain.CanTransition(res.Status, domain.StatusCancelled) {
			return fmt.Errorf("%w: %s to cancelled", domain.ErrBadTransition, res.Status)
		}
		if actorID == res.OwnerID && res.Status == domain.StatusApproved {
			if err := res.Range.ValidateStartsFuture(s.clock().In(s.loc)); err != nil {
				return err
			}
		}

		if err := tx.UpdateStatus(ctx, resID, res.Status, domain.StatusCancelled); err != nil {
			return err
		}
		cancelledByAdmin := isAdmin && actorID != res.OwnerID
		details, err := json.Marshal(map[string]any{
			"start": res.Range.Start, "end": res.Range.End,
			"from": string(res.Status), "cancelled_by_admin": cancelledByAdmin,
		})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &actorID, "reservation.cancelled", "reservation", resID, string(details)); err != nil {
			return err
		}

		if cancelledByAdmin {
			owner, err := tx.GetUser(ctx, res.OwnerID)
			if err != nil {
				return err
			}
			subject, bodyText, bodyHTML, err := notify.Render(notify.EventCancelledByAdmin, notify.Data{
				RecipientName: owner.Name, RecipientEmail: owner.Email,
				ActorName: actor.Name, ActorEmail: actor.Email,
				Range:  res.Range,
				AppURL: s.appLink(guestReservationsPath),
			})
			if err != nil {
				return err
			}
			if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
				Event:     string(notify.EventCancelledByAdmin),
				Recipient: owner.Email,
				Subject:   subject,
				BodyText:  bodyText,
				BodyHTML:  bodyHTML,
			}); err != nil {
				return err
			}
		}

		res.Status = domain.StatusCancelled
		updated = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// Delete hard-deletes a terminal (rejected or cancelled) reservation. The
// owner may delete their own rows; admins may also delete other people's
// terminal rows to clear stale rejected/cancelled requests, silently (no mail
// to the guest). Live rows are undeletable by anyone. Audit history remains
// after the row is gone (Product Rule 2).
func (s *ReservationService) Delete(ctx context.Context, actorID, resID int64) error {
	return s.st.WithTx(ctx, func(tx *store.Tx) error {
		actor, err := tx.GetUser(ctx, actorID)
		if err != nil {
			return err
		}
		res, err := tx.GetReservation(ctx, resID)
		if err != nil {
			return err
		}
		if !visibleTo(res, actor) {
			return store.ErrNotFound
		}
		if actorID != res.OwnerID && actor.Role != "admin" {
			return domain.ErrNotOwner
		}
		if !res.Status.IsTerminal() {
			return fmt.Errorf("%w: only rejected or cancelled reservations can be deleted", domain.ErrBadTransition)
		}

		if err := tx.DeleteReservation(ctx, resID); err != nil {
			return err
		}
		details, err := json.Marshal(map[string]any{
			"start": res.Range.Start, "end": res.Range.End,
			"owner_id": res.OwnerID, "status": string(res.Status),
		})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		return tx.CreateAudit(ctx, &actorID, "reservation.deleted", "reservation", resID, string(details))
	})
}
