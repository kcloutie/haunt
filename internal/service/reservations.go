// Package service holds the use cases that combine domain rules with store
// transactions: creating requests, decisions, and visibility-scoped reads.
// HTTP handlers stay thin and call these; the service owns atomicity, audit
// rows, and outbox enqueues.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/notify"
	"github.com/kcloutier/haunt/internal/store"
)

// MaxNoteLen caps the free-text note on a reservation request.
const MaxNoteLen = 500

// ErrNoteTooLong rejects notes over MaxNoteLen characters.
var ErrNoteTooLong = errors.New("note too long")

// App pages linked from reservation notification emails.
const (
	guestReservationsPath = "/mine"
	adminQueuePath        = "/admin/queue"
)

// ReservationService runs reservation use cases against the store.
type ReservationService struct {
	st          *store.Store
	loc         *time.Location
	adminEmails []string // normalized config admins, deduped, in config order
	publicURL   string   // trimmed base URL for email app links; empty renders none
	clock       func() time.Time
}

// NewReservations builds the service. loc is the property timezone used for
// the past-date rule; adminEmails are config bootstrap admins who must be
// notified even before they have logged in. publicURL is the app's base URL
// linked from notification emails; trailing slashes are trimmed so links never
// carry duplicate separators.
func NewReservations(st *store.Store, loc *time.Location, adminEmails []string, publicURL string) *ReservationService {
	seen := make(map[string]bool, len(adminEmails))
	var admins []string
	for _, e := range adminEmails {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" || seen[e] {
			continue
		}
		seen[e] = true
		admins = append(admins, e)
	}
	return &ReservationService{
		st:          st,
		loc:         loc,
		adminEmails: admins,
		publicURL:   strings.TrimRight(publicURL, "/"),
		clock:       time.Now,
	}
}

// appLink builds an absolute link to an app page for notification emails. An
// unconfigured public URL yields "", which templates render as no link.
func (s *ReservationService) appLink(path string) string {
	if s.publicURL == "" {
		return ""
	}
	return s.publicURL + path
}

// SetClock overrides the wall clock (tests).
func (s *ReservationService) SetClock(f func() time.Time) { s.clock = f }

// CreateRequest records a pending reservation, audits it, and queues admin
// notifications in one transaction. rulesAck must equal the current house-rules
// version: a guest who never accepted (0) or accepted superseded text is
// rejected before anything persists. Overlapping requests are allowed by
// design: conflicts are resolved manually by admins (build plan, Product
// Rule 1), so no overlap check blocks creation.
func (s *ReservationService) CreateRequest(ctx context.Context, actorID int64, rng domain.DateRange, note string, rulesAck int64) (*store.Reservation, error) {
	if len(note) > MaxNoteLen {
		return nil, fmt.Errorf("%w: maximum is %d characters", ErrNoteTooLong, MaxNoteLen)
	}
	if err := rng.Validate(); err != nil {
		return nil, err
	}
	now := s.clock()
	if err := rng.ValidateNotPast(now.In(s.loc)); err != nil {
		return nil, err
	}

	var created *store.Reservation
	err := s.st.WithTx(ctx, func(tx *store.Tx) error {
		actor, err := tx.GetUser(ctx, actorID)
		if err != nil {
			return err
		}
		rules, err := tx.GetRules(ctx)
		if err != nil {
			return err
		}
		if err := checkRulesAck(rules, rulesAck); err != nil {
			return err
		}
		res, err := tx.CreateReservation(ctx, &store.Reservation{
			OwnerID:      actorID,
			Range:        rng,
			Status:       domain.StatusPending,
			Note:         note,
			RequestedAt:  now.UTC(),
			RulesVersion: rules.Version,
		})
		if err != nil {
			return err
		}
		details, err := json.Marshal(map[string]string{
			"start": rng.Start, "end": rng.End, "note": note,
		})
		if err != nil {
			return fmt.Errorf("marshal audit details: %w", err)
		}
		if err := tx.CreateAudit(ctx, &actorID, "reservation.requested", "reservation", res.ID, string(details)); err != nil {
			return err
		}

		recipients, err := s.adminRecipients(ctx, tx, actor.Email)
		if err != nil {
			return err
		}
		subject, bodyText, bodyHTML, err := notify.Render(notify.EventRequested, notify.Data{
			ActorName: actor.Name, ActorEmail: actor.Email,
			Range: rng, Note: note,
			AppURL: s.appLink(adminQueuePath),
		})
		if err != nil {
			return err
		}
		for _, rcpt := range recipients {
			if _, err := tx.EnqueueEmail(ctx, store.OutboxMessage{
				Event:     string(notify.EventRequested),
				Recipient: rcpt,
				Subject:   subject,
				BodyText:  bodyText,
				BodyHTML:  bodyHTML,
			}); err != nil {
				return err
			}
		}
		created = res
		return nil
	})
	if err != nil {
		return nil, err
	}
	return created, nil
}

// adminRecipients is the deduped union of active role=admin users and config
// admin emails (who may never have logged in), minus the requester's own
// address. Database admins come first (email order), config-only ones after.
func (s *ReservationService) adminRecipients(ctx context.Context, tx *store.Tx, requesterEmail string) ([]string, error) {
	dbAdmins, err := tx.ListAdminEmails(ctx)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(dbAdmins)+len(s.adminEmails))
	var out []string
	add := func(email string) {
		if email == "" || seen[email] {
			return
		}
		seen[email] = true
		out = append(out, email)
	}
	for _, e := range dbAdmins {
		add(e)
	}
	for _, e := range s.adminEmails {
		add(e)
	}
	// Filter after building the list so a config admin who is also the
	// requester does not shadow another recipient's slot.
	filtered := out[:0]
	for _, e := range out {
		if e != requesterEmail {
			filtered = append(filtered, e)
		}
	}
	return filtered, nil
}
