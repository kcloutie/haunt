package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// ErrNameEmpty rejects a blank display name: names render in shared views,
// so an empty one would leave reservations unattributable. Users who never
// set a name fall back to their email at render time instead.
var ErrNameEmpty = errors.New("display name cannot be empty")

// ErrNameTooLong rejects display names over domain.MaxNameLen characters.
var ErrNameTooLong = errors.New("display name too long")

// nameDetails is the audit_log details JSON for user.name_change.
type nameDetails struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SetName changes a user's display name. The actor may be the user themself
// (profile page) or an active admin (admin users page); anyone else gets
// ErrNotAdmin. Names are trimmed, required, and capped at domain.MaxNameLen
// runes; uniqueness is deliberately not enforced. Re-applying the current
// name is a no-op (no write, no audit noise). The change is audited as
// user.name_change with the prior and new name.
func (s *ReservationService) SetName(ctx context.Context, actorID, targetID int64, name string) (*store.User, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, ErrNameEmpty
	}
	if utf8.RuneCountInString(name) > domain.MaxNameLen {
		return nil, fmt.Errorf("%w: maximum is %d characters", ErrNameTooLong, domain.MaxNameLen)
	}

	var updated *store.User
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if actorID != targetID {
			if _, err := requireAdmin(ctx, tx, actorID); err != nil {
				return err
			}
		}
		target, err := tx.GetUser(ctx, targetID)
		if err != nil {
			return err // store.ErrNotFound for unknown ids
		}
		if target.Name == name {
			updated = target
			return nil // idempotent: no write, no audit noise
		}
		if err := tx.SetUserName(ctx, targetID, name); err != nil {
			return err
		}
		details, err := json.Marshal(nameDetails{From: target.Name, To: name})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &actorID, "user.name_change", "user", targetID, string(details)); err != nil {
			return err
		}
		updated, err = tx.GetUser(ctx, targetID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}
