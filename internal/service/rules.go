package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kcloutier/haunt/internal/store"
)

// MaxRulesLen caps the editable house-rules body.
const MaxRulesLen = 4096

// rulesEntityID is the audit entity_id for the single house-rules row.
const rulesEntityID = 1

// ErrRulesNotAccepted rejects a request submitted without acknowledging the
// current house rules.
var ErrRulesNotAccepted = errors.New("house rules must be accepted")

// ErrRulesStale rejects an acknowledgment of a superseded house-rules
// version: the guest must re-read and accept the current text.
var ErrRulesStale = errors.New("house rules changed since you accepted them")

// ErrRulesEmpty rejects saving blank house rules.
var ErrRulesEmpty = errors.New("rules text cannot be empty")

// ErrRulesTooLong rejects house rules over MaxRulesLen characters.
var ErrRulesTooLong = errors.New("rules text too long")

// Rules returns the current house rules for display and acknowledgment.
func (s *ReservationService) Rules(ctx context.Context) (*store.Rules, error) {
	return s.st.GetRules(ctx)
}

// UpdateRules replaces the house-rules body (admins only) and bumps its
// version, which makes every earlier acknowledgment stale: pending requests
// must be re-acknowledged before they can be approved. Audited as
// rules.update with the new version and text so history is reconstructable.
func (s *ReservationService) UpdateRules(ctx context.Context, actorID int64, body string) (*store.Rules, error) {
	body = strings.TrimSpace(body)
	if body == "" {
		return nil, ErrRulesEmpty
	}
	if len(body) > MaxRulesLen {
		return nil, fmt.Errorf("%w: maximum is %d characters", ErrRulesTooLong, MaxRulesLen)
	}

	var updated *store.Rules
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, actorID); err != nil {
			return err
		}
		rules, err := tx.UpdateRules(ctx, body)
		if err != nil {
			return err
		}
		details, err := json.Marshal(map[string]any{"version": rules.Version, "body": body})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &actorID, "rules.update", "rules", rulesEntityID, string(details)); err != nil {
			return err
		}
		updated = rules
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// checkRulesAck compares a submitted acknowledgment against the current rules:
// 0 means nothing was accepted, any other mismatch means the text changed
// after the guest read it.
func checkRulesAck(rules *store.Rules, ack int64) error {
	if ack == 0 {
		return ErrRulesNotAccepted
	}
	if ack != rules.Version {
		return fmt.Errorf("%w: you accepted version %d, current is %d", ErrRulesStale, ack, rules.Version)
	}
	return nil
}
