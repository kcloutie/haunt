package web

import (
	"context"
	"strings"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

// displayLabel renders one user's name for shared views. A name shared
// (case- and space-insensitively, see domain.FoldName) with another account
// renders as "Name <email>" so guests and admins can tell people apart; an
// unnamed user falls back to the email, which is already unique. Collision
// is computed at render time from the users table, so a rename
// disambiguates everywhere at once and nothing stale is denormalized into
// reservations.
func displayLabel(u store.User, colliding map[string]bool) string {
	name := strings.TrimSpace(u.Name)
	if name == "" {
		return u.Email
	}
	if colliding[domain.FoldName(name)] {
		return name + " <" + u.Email + ">"
	}
	return name
}

// collidingNames fetches the set of lowercase display names shared by two or
// more users. A lookup failure degrades to bare names rather than failing the
// page: disambiguation is cosmetic.
func (h *Handler) collidingNames(ctx context.Context) map[string]bool {
	m, err := h.deps.Store.CollidingNames(ctx)
	if err != nil {
		return map[string]bool{}
	}
	return m
}
