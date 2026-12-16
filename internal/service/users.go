package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kcloutier/haunt/internal/store"
)

// ErrInvalidRole rejects role values outside the user/admin pair.
var ErrInvalidRole = errors.New("role must be user or admin")

// ErrLastAdmin blocks demoting the final active admin: with none left, no
// account could manage roles again and the instance would be locked out.
var ErrLastAdmin = errors.New("cannot demote the last active admin")

// ErrConfigManaged refuses to demote a config-listed admin: the config
// allowlist only grants on login, so it stays the single source of truth for
// those emails and a DB demotion would silently fight it (build plan,
// Product Rule 6). Promotions are unaffected.
var ErrConfigManaged = errors.New("role managed by config admins list")

// IsConfigAdmin reports whether email is on the config admin allowlist. The
// admin UI uses it to hide role controls for accounts whose role the config
// owns (ErrConfigManaged guard).
func (s *ReservationService) IsConfigAdmin(email string) bool {
	return s.isConfigAdmin(email)
}

// isConfigAdmin reports whether the email is on the config admin allowlist
// (case-insensitive; both sides are normalized).
func (s *ReservationService) isConfigAdmin(email string) bool {
	for _, e := range s.adminEmails {
		if strings.EqualFold(e, email) {
			return true
		}
	}
	return false
}

// roleDetails is the audit_log details JSON for user.role_change.
type roleDetails struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// disabledDetails is the audit_log details JSON for user.disabled/enabled.
type disabledDetails struct {
	Disabled bool `json:"disabled"`
}

// SetRole changes a user's role (user or admin). The actor must be an active
// admin. Demoting the last remaining active admin is refused (ErrLastAdmin)
// so an instance can never lose every admin, and demoting a config-listed
// admin is refused (ErrConfigManaged): the config allowlist only grants on
// login, so it stays the single source of truth for those emails (build plan,
// Product Rule 6). The change is audited as user.role_change with the prior
// and new role.
func (s *ReservationService) SetRole(ctx context.Context, actorID, targetID int64, role string) (*store.User, error) {
	if role != "user" && role != "admin" {
		return nil, fmt.Errorf("%w (got %q)", ErrInvalidRole, role)
	}
	var updated *store.User
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, actorID); err != nil {
			return err
		}
		var err error
		updated, err = s.applyRole(ctx, tx, &actorID, targetID, role)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// PromoteByEmail grants admin to an email for the CLI (audit actor NULL). The
// user is created if absent (build plan, CLI section); an existing admin is a
// no-op.
func (s *ReservationService) PromoteByEmail(ctx context.Context, email string) (*store.User, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	if !strings.Contains(email, "@") {
		return nil, fmt.Errorf("invalid email %q", email)
	}
	user, err := s.st.GetUserByEmail(ctx, email)
	if errors.Is(err, store.ErrNotFound) {
		user, err = s.st.CreateUser(ctx, email, email, "", "user")
	}
	if err != nil {
		return nil, err
	}
	return s.setRoleBySystem(ctx, user.ID, "admin")
}

// DemoteByEmail revokes admin from an email for the CLI (audit actor NULL).
// Unknown emails are ErrNotFound; config-listed and last-admin demotions are
// refused like the UI path.
func (s *ReservationService) DemoteByEmail(ctx context.Context, email string) (*store.User, error) {
	user, err := s.st.GetUserByEmail(ctx, email) // normalizes case and spaces
	if err != nil {
		return nil, err
	}
	return s.setRoleBySystem(ctx, user.ID, "user")
}

// setRoleBySystem applies a role change with no session actor; the audit row
// records a NULL actor_id (build plan, audit_log schema).
func (s *ReservationService) setRoleBySystem(ctx context.Context, targetID int64, role string) (*store.User, error) {
	var updated *store.User
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		var err error
		updated, err = s.applyRole(ctx, tx, nil, targetID, role)
		return err
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// applyRole runs the guards, write, and audit for a role change inside tx.
// actorID is nil for CLI/system actions. The caller validates the role value.
func (s *ReservationService) applyRole(ctx context.Context, tx *store.Tx, actorID *int64, targetID int64, role string) (*store.User, error) {
	target, err := tx.GetUser(ctx, targetID)
	if err != nil {
		return nil, err // store.ErrNotFound for unknown ids
	}
	if target.Role == role {
		return target, nil // idempotent: no write, no audit noise
	}
	if role == "user" {
		if s.isConfigAdmin(target.Email) {
			return nil, ErrConfigManaged
		}
		if target.Role == "admin" {
			n, err := tx.CountAdmins(ctx)
			if err != nil {
				return nil, err
			}
			if n <= 1 {
				return nil, ErrLastAdmin
			}
		}
	}
	if err := tx.SetUserRole(ctx, targetID, role); err != nil {
		return nil, err
	}
	details, err := json.Marshal(roleDetails{From: target.Role, To: role})
	if err != nil {
		return nil, fmt.Errorf("marshal role details: %w", err)
	}
	if err := tx.CreateAudit(ctx, actorID, "user.role_change", "user", targetID, string(details)); err != nil {
		return nil, err
	}
	return tx.GetUser(ctx, targetID)
}

// SetDisabled disables or enables an account. Disabling revokes every active
// session in the same transaction (build plan, Product Rule 5); re-enabling
// does not restore them. The actor must be an active admin. Audited as
// user.disabled or user.enabled.
func (s *ReservationService) SetDisabled(ctx context.Context, actorID, targetID int64, disabled bool) (*store.User, error) {
	var updated *store.User
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		if _, err := requireAdmin(ctx, tx, actorID); err != nil {
			return err
		}
		target, err := tx.GetUser(ctx, targetID)
		if err != nil {
			return err // store.ErrNotFound for unknown ids
		}
		if target.Disabled == disabled {
			updated = target // idempotent: no write, no audit noise
			return nil
		}
		if err := tx.SetUserDisabled(ctx, targetID, disabled); err != nil {
			return err
		}
		if disabled {
			if _, err := tx.DeleteSessionsByUser(ctx, targetID); err != nil {
				return err
			}
		}
		action := "user.enabled"
		if disabled {
			action = "user.disabled"
		}
		details, err := json.Marshal(disabledDetails{Disabled: disabled})
		if err != nil {
			return fmt.Errorf("marshal disabled details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &actorID, action, "user", targetID, string(details)); err != nil {
			return err
		}
		if updated, err = tx.GetUser(ctx, targetID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}
