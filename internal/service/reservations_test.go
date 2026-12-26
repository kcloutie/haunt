package service_test

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/domain"
	"github.com/kcloutier/haunt/internal/service"
	"github.com/kcloutier/haunt/internal/store"
)

func openStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func createUser(t *testing.T, s *store.Store, email, role string) int64 {
	t.Helper()
	u, err := s.CreateUser(t.Context(), email, "Test "+email, "", role)
	if err != nil {
		t.Fatalf("CreateUser(%s): %v", email, err)
	}
	return u.ID
}

// fixedClock pins "now" to 2027-01-05T02:00:00Z, which is 2027-01-04 21:00
// in utcMinus5, so the local calendar day is Jan 4.
func fixedClock() time.Time { return time.Date(2027, 1, 5, 2, 0, 0, 0, time.UTC) }

var utcMinus5 = time.FixedZone("UTC-5", -5*3600)

func newSvc(t *testing.T, s *store.Store, admins []string) *service.ReservationService {
	t.Helper()
	// Extra trailing slashes pin that the whole run is trimmed before email
	// links are built.
	svc := service.NewReservations(s, utcMinus5, admins, "https://haunt.example.com///")
	svc.SetClock(func() time.Time { return fixedClock() })
	return svc
}

// App links the service must build into notification emails.
const (
	svcGuestLink = "https://haunt.example.com/mine"
	svcAdminLink = "https://haunt.example.com/admin/queue"
)

func outboxRecipients(t *testing.T, s *store.Store, event string) []string {
	t.Helper()
	rows, err := s.DB().QueryContext(t.Context(),
		`SELECT recipient FROM email_outbox WHERE event = ? ORDER BY recipient`, event)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var r string
		if err := rows.Scan(&r); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// outboxCount returns the total queued mail, used to assert an action sends none.
func outboxCount(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM email_outbox`).Scan(&n); err != nil {
		t.Fatalf("count outbox: %v", err)
	}
	return n
}

func TestCreateRequestHappyPath(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	createUser(t, s, "ada@example.com", "admin") // role-based admin recipient

	svc := newSvc(t, s, []string{"ops@example.com", "OPS2@Example.com"})

	res, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-12"}, "family visit", curAck(t, svc))
	if err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	if res.Status != domain.StatusPending {
		t.Errorf("status = %s, want pending", res.Status)
	}
	if !res.RequestedAt.Equal(fixedClock()) {
		t.Errorf("requested_at = %v, want %v", res.RequestedAt, fixedClock())
	}

	// Audit row committed with the reservation.
	var actorID int64
	var action, entity string
	var entityID int64
	err = s.DB().QueryRowContext(ctx,
		`SELECT actor_id, action, entity, entity_id FROM audit_log WHERE entity = 'reservation' AND entity_id = ?`,
		res.ID).Scan(&actorID, &action, &entity, &entityID)
	if err != nil {
		t.Fatalf("audit row missing: %v", err)
	}
	if actorID != ownerID || action != "reservation.requested" {
		t.Errorf("audit = (%d, %s), want (%d, reservation.requested)", actorID, action, ownerID)
	}

	// Admin recipients: role-based admin plus config-only emails (normalized,
	// deduped). Queried with ORDER BY recipient, so "ops2@" sorts before
	// "ops@" ('2' < '@').
	got := outboxRecipients(t, s, "reservation.requested")
	want := []string{"ada@example.com", "ops2@example.com", "ops@example.com"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("recipients = %v, want %v", got, want)
	}

	// Rendered at enqueue time: subject and body mention the dates.
	var subject, body string
	if err := s.DB().QueryRowContext(ctx,
		`SELECT subject, body_text FROM email_outbox WHERE recipient = 'ada@example.com'`).Scan(&subject, &body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(subject, "2027-01-10") || !strings.Contains(body, "2027-01-12") {
		t.Errorf("email content missing dates: subject=%q body=%q", subject, body)
	}
	if !strings.Contains(body, "renter@example.com") {
		t.Errorf("email body missing requester: %q", body)
	}
	if !strings.Contains(body, "family visit") {
		t.Errorf("email body missing note: %q", body)
	}

	// The admin notice links to the admin queue, not the guest page.
	if !strings.Contains(body, svcAdminLink) {
		t.Errorf("email body missing admin queue link: %q", body)
	}
	if strings.Contains(body, svcGuestLink) {
		t.Errorf("email body should not link to the guest page: %q", body)
	}
}

func TestCreateRequestDedupesAdminRecipients(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	createUser(t, s, "ada@example.com", "admin")

	// Config lists an admin who already exists in the db: one row only.
	svc := newSvc(t, s, []string{"Ada@Example.com"})

	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", curAck(t, svc)); err != nil {
		t.Fatalf("CreateRequest: %v", err)
	}
	got := outboxRecipients(t, s, "reservation.requested")
	if len(got) != 1 || got[0] != "ada@example.com" {
		t.Errorf("recipients = %v, want exactly [ada@example.com]", got)
	}
}

func TestCreateRequestPastDateRejection(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	// Local today is 2027-01-04 (clock is Jan 5 02:00Z = Jan 4 21:00 local).
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-03", End: "2027-01-04"}, "", curAck(t, svc)); err == nil {
		t.Fatal("expected past-date rejection")
	} else if !errors.Is(err, domain.ErrDateInPast) {
		t.Errorf("error = %v, want ErrDateInPast", err)
	}

	// Starting today (local calendar day) is allowed.
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-04", End: "2027-01-05"}, "", curAck(t, svc)); err != nil {
		t.Fatalf("today start should be allowed: %v", err)
	}
}

func TestCreateRequestValidation(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	cases := []struct {
		name string
		rng  domain.DateRange
		want error
	}{
		{"bad format", domain.DateRange{Start: "2027-1-10", End: "2027-01-12"}, domain.ErrInvalidDate},
		{"end before start", domain.DateRange{Start: "2027-01-12", End: "2027-01-10"}, domain.ErrEmptyRange},
		{"too long", domain.DateRange{Start: "2027-01-05", End: "2027-02-05"}, domain.ErrRangeTooLong},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := svc.CreateRequest(ctx, ownerID, tc.rng, "", curAck(t, svc)); !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
		})
	}

	// Nothing persisted on validation failure.
	var n int
	s.DB().QueryRow(`SELECT COUNT(*) FROM reservations`).Scan(&n)
	if n != 0 {
		t.Errorf("reservations after failed requests = %d, want 0", n)
	}

	// Unknown actor.
	if _, err := svc.CreateRequest(ctx, 999, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, "", curAck(t, svc)); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("unknown actor error = %v, want ErrNotFound", err)
	}
}

func TestCreateRequestAllowsOverlappingPending(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-15"}, "", curAck(t, svc)); err != nil {
		t.Fatalf("first request: %v", err)
	}
	// Manual conflict resolution: overlapping pending requests are allowed.
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-15", End: "2027-01-20"}, "", curAck(t, svc)); err != nil {
		t.Fatalf("overlapping request: %v", err)
	}
	var n int
	s.DB().QueryRow(`SELECT COUNT(*) FROM reservations WHERE status = 'pending'`).Scan(&n)
	if n != 2 {
		t.Errorf("pending count = %d, want 2", n)
	}
}

func TestCreateRequestNoteCap(t *testing.T) {
	s := openStore(t)
	ctx := t.Context()
	ownerID := createUser(t, s, "renter@example.com", "user")
	svc := newSvc(t, s, nil)

	long := strings.Repeat("x", 501)
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, long, curAck(t, svc)); !errors.Is(err, service.ErrNoteTooLong) {
		t.Fatalf("error = %v, want ErrNoteTooLong", err)
	}
	if _, err := svc.CreateRequest(ctx, ownerID, domain.DateRange{Start: "2027-01-10", End: "2027-01-11"}, long[:500], curAck(t, svc)); err != nil {
		t.Fatalf("500-char note should be accepted: %v", err)
	}
}
