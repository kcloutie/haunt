package store_test

import (
	"fmt"
	"testing"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/store"
)

func TestAnonymizeUser(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	u, err := s.CreateUser(ctx, "Guest@Example.com", "Greta Guest", "https://cdn/avatar.png", "admin")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	if err := s.AnonymizeUser(ctx, u.ID); err != nil {
		t.Fatalf("AnonymizeUser: %v", err)
	}
	got, err := s.GetUser(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUser: %v", err)
	}
	if got.Name != store.DeletedName {
		t.Errorf("Name = %q, want %q", got.Name, store.DeletedName)
	}
	if want := fmt.Sprintf("deleted-user-%d@invalid.invalid", u.ID); got.Email != want {
		t.Errorf("Email = %q, want %q", got.Email, want)
	}
	if got.AvatarURL != "" {
		t.Errorf("AvatarURL = %q, want empty", got.AvatarURL)
	}
	if got.Role != "user" {
		t.Errorf("Role = %q, want user", got.Role)
	}
	if !got.Disabled {
		t.Error("Disabled = false, want true")
	}

	// A second tombstone must not collide with the first placeholder email.
	v, err := s.CreateUser(ctx, "other@example.com", "Other", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := s.AnonymizeUser(ctx, v.ID); err != nil {
		t.Fatalf("AnonymizeUser(second): %v", err)
	}
	if _, err := s.GetUserByEmail(ctx, fmt.Sprintf("deleted-user-%d@invalid.invalid", v.ID)); err != nil {
		t.Errorf("second placeholder not unique: %v", err)
	}

	// Re-anonymizing the same row is a no-op rewrite, not an error.
	if err := s.AnonymizeUser(ctx, u.ID); err != nil {
		t.Errorf("AnonymizeUser(repeat) = %v, want nil", err)
	}
}

func TestDeleteIdentities(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	target := mustUser(t, s, "target@example.com", "user")
	other := mustUser(t, s, "other@example.com", "user")

	if err := s.LinkIdentity(ctx, "google", "g-1", target); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}
	if err := s.LinkIdentity(ctx, "github", "gh-1", target); err != nil {
		t.Fatalf("LinkIdentity: %v", err)
	}
	if err := s.LinkIdentity(ctx, "google", "g-2", other); err != nil {
		t.Fatalf("LinkIdentity(other): %v", err)
	}

	n, err := s.DeleteIdentities(ctx, target)
	if err != nil {
		t.Fatalf("DeleteIdentities: %v", err)
	}
	if n != 2 {
		t.Errorf("deleted %d identities, want 2", n)
	}
	var left int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM oauth_identities WHERE user_id = ?`, other).Scan(&left); err != nil {
		t.Fatalf("count: %v", err)
	}
	if left != 1 {
		t.Errorf("other user kept %d identities, want 1", left)
	}

	// The same provider subject can link to a fresh account afterwards.
	fresh, err := s.CreateUser(ctx, "fresh@example.com", "Fresh", "", "user")
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if err := s.LinkIdentity(ctx, "google", "g-1", fresh.ID); err != nil {
		t.Errorf("re-link after delete = %v, want nil", err)
	}
}

func TestCountUpcomingByOwner(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	owner := mustUser(t, s, "owner@example.com", "user")
	stranger := mustUser(t, s, "stranger@example.com", "user")
	const today = "2027-01-15"

	add := func(ownerID int64, status domain.Status, start, end string) {
		t.Helper()
		if _, err := s.CreateReservation(ctx, &store.Reservation{
			OwnerID: ownerID, Range: domain.DateRange{Start: start, End: end}, Status: status,
		}); err != nil {
			t.Fatalf("CreateReservation(%s %s..%s): %v", status, start, end, err)
		}
	}

	add(owner, domain.StatusPending, "2027-01-20", "2027-01-22")    // future pending: counts
	add(owner, domain.StatusApproved, "2027-01-15", "2027-01-15")   // ends today: counts
	add(owner, domain.StatusPending, "2027-01-10", "2027-01-14")    // ended yesterday: no
	add(owner, domain.StatusCancelled, "2027-02-01", "2027-02-03")  // cancelled: no
	add(owner, domain.StatusRejected, "2027-03-01", "2027-03-02")   // rejected: no
	add(stranger, domain.StatusPending, "2027-04-01", "2027-04-02") // other owner: no

	n, err := s.CountUpcomingByOwner(ctx, owner, today)
	if err != nil {
		t.Fatalf("CountUpcomingByOwner: %v", err)
	}
	if n != 2 {
		t.Errorf("count = %d, want 2", n)
	}
}

func TestRedactNameAudit(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	a := mustUser(t, s, "a@example.com", "user")
	b := mustUser(t, s, "b@example.com", "user")

	mustAudit := func(actor int64, action, entity string, entityID int64, details string) {
		t.Helper()
		if err := s.CreateAudit(ctx, &actor, action, entity, entityID, details); err != nil {
			t.Fatalf("CreateAudit(%s): %v", action, err)
		}
	}
	mustAudit(a, "user.name_change", "user", a, `{"from":"Old","to":"New"}`)
	mustAudit(a, "user.name_change", "user", a, `{"from":"New","to":"Newer"}`)
	mustAudit(b, "user.name_change", "user", b, `{"from":"Bee","to":"B"}`)
	mustAudit(a, "user.role_change", "user", a, `{"from":"user","to":"admin"}`)

	n, err := s.RedactNameAudit(ctx, a)
	if err != nil {
		t.Fatalf("RedactNameAudit: %v", err)
	}
	if n != 2 {
		t.Errorf("redacted %d rows, want 2", n)
	}

	const redacted = `{"from":"[redacted]","to":"[redacted]"}`
	entries, err := s.ListAudit(ctx, 100, 0)
	if err != nil {
		t.Fatalf("ListAudit: %v", err)
	}
	for _, e := range entries {
		switch {
		case e.Action == "user.name_change" && e.EntityID == a && e.Details != redacted:
			t.Errorf("name_change for %d not redacted: %s", a, e.Details)
		case e.Action == "user.name_change" && e.EntityID == b && e.Details != `{"from":"Bee","to":"B"}`:
			t.Errorf("other target's row changed: %s", e.Details)
		case e.Action == "user.role_change" && e.EntityID == a && e.Details != `{"from":"user","to":"admin"}`:
			t.Errorf("role_change row changed: %s", e.Details)
		}
	}

	if n, err := s.RedactNameAudit(ctx, 999); err != nil || n != 0 {
		t.Errorf("RedactNameAudit(missing) = %d, %v; want 0, nil", n, err)
	}
}

func TestRedactOutboxForEmail(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()

	guestID, err := s.EnqueueEmail(ctx, store.OutboxMessage{
		Event: "reservation.requested", Recipient: "guest@example.com",
		Subject: "Request received", BodyText: "Hi guest@example.com", BodyHTML: "<p>guest@example.com</p>",
	})
	if err != nil {
		t.Fatalf("EnqueueEmail(guest): %v", err)
	}
	adminID, err := s.EnqueueEmail(ctx, store.OutboxMessage{
		Event: "reservation.requested", Recipient: "admin@example.com",
		Subject: "New request from Greta", BodyText: "Greta Guest wants dates", BodyHTML: "<p>Greta</p>",
	})
	if err != nil {
		t.Fatalf("EnqueueEmail(admin): %v", err)
	}

	n, err := s.RedactOutboxForEmail(ctx, "guest@example.com")
	if err != nil {
		t.Fatalf("RedactOutboxForEmail: %v", err)
	}
	if n != 1 {
		t.Errorf("scrubbed %d rows, want 1", n)
	}

	type row struct{ recipient, subject, text, html string }
	fetch := func(id int64) row {
		t.Helper()
		var r row
		err := s.DB().QueryRow(`SELECT recipient, subject, body_text, body_html FROM email_outbox WHERE id = ?`, id).
			Scan(&r.recipient, &r.subject, &r.text, &r.html)
		if err != nil {
			t.Fatalf("fetch %d: %v", id, err)
		}
		return r
	}

	g := fetch(guestID)
	if g.recipient != "[redacted]" || g.subject != "[redacted]" || g.text != "" || g.html != "" {
		t.Errorf("guest row not scrubbed: %+v", g)
	}
	if a := fetch(adminID); a.recipient != "admin@example.com" || a.subject != "New request from Greta" {
		t.Errorf("admin row changed: %+v", a)
	}

	if n, err := s.RedactOutboxForEmail(ctx, "nobody@example.com"); err != nil || n != 0 {
		t.Errorf("RedactOutboxForEmail(nobody) = %d, %v; want 0, nil", n, err)
	}
}
