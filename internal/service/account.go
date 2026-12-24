package service

import (
	"context"
	"errors"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

// ErrActiveStays blocks self-service account deletion while the guest still
// has pending or approved stays. They must cancel through the normal flow
// first so the host is notified and the dates are released.
var ErrActiveStays = errors.New("cancel your upcoming stays first")

// DeleteAccount anonymizes a guest's own account in one transaction: the user
// row becomes a tombstone (generic name, placeholder email, no avatar, plain
// role, disabled), OAuth identities are unlinked so the same provider login
// creates a fresh account, sessions are revoked in-tx (same as SetDisabled),
// prior names are redacted from the audit log, and mail addressed to the old
// email is scrubbed. Reservation rows survive untouched (Product Rule 2).
// Guards: the last active admin cannot self-delete (ErrLastAdmin, instance
// lockout protection), and upcoming stays block deletion (ErrActiveStays).
// The user.deleted audit row carries empty details: the identity being
// removed is what the row would otherwise record.
func (s *ReservationService) DeleteAccount(ctx context.Context, userID int64) error {
	today := s.clock().In(s.loc).Format(time.DateOnly)
	return s.st.WithTx(ctx, func(tx *store.Tx) error {
		user, err := tx.GetUser(ctx, userID)
		if err != nil {
			return err // store.ErrNotFound for unknown ids
		}
		if user.Role == "admin" && !user.Disabled {
			n, err := tx.CountAdmins(ctx)
			if err != nil {
				return err
			}
			if n <= 1 {
				return ErrLastAdmin
			}
		}
		upcoming, err := tx.CountUpcomingByOwner(ctx, userID, today)
		if err != nil {
			return err
		}
		if upcoming > 0 {
			return ErrActiveStays
		}
		if err := tx.AnonymizeUser(ctx, userID); err != nil {
			return err
		}
		if _, err := tx.DeleteIdentities(ctx, userID); err != nil {
			return err
		}
		if _, err := tx.DeleteSessionsByUser(ctx, userID); err != nil {
			return err
		}
		if _, err := tx.RedactNameAudit(ctx, userID); err != nil {
			return err
		}
		if _, err := tx.RedactOutboxForEmail(ctx, user.Email); err != nil {
			return err
		}
		return tx.CreateAudit(ctx, &userID, "user.deleted", "user", userID, "{}")
	})
}
