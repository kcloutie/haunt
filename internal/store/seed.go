package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// ErrAlreadySeeded means the database already has reservations; seeding is a
// demo-data convenience and refuses to mix into real data without force.
var ErrAlreadySeeded = errors.New("database already has reservations (use --force)")

// SeedSummary reports what a seed run touched.
type SeedSummary struct {
	Admins       int
	Users        int
	Reservations int
}

// SeedDemo writes idempotent demo data: config admins (or two defaults),
// plain users, and reservations covering every status plus a deliberate
// overlapping pending pair and a pending-over-approved overlap so the admin
// queue annotations and force-approve dialog can be exercised. Users are
// upserted by email; reservations are only written when the table is empty
// unless force is set. now/loc anchor dates so tests are deterministic.
func (s *Store) SeedDemo(ctx context.Context, adminEmails []string, now time.Time, loc *time.Location, force bool) (SeedSummary, error) {
	var existing int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM reservations`).Scan(&existing); err != nil {
		return SeedSummary{}, err
	}
	if existing > 0 && !force {
		return SeedSummary{}, ErrAlreadySeeded
	}

	var sum SeedSummary
	ensure := func(email, name, role string) (*User, error) {
		email = strings.ToLower(strings.TrimSpace(email))
		u, err := s.GetUserByEmail(ctx, email)
		if errors.Is(err, ErrNotFound) {
			u, err = s.CreateUser(ctx, email, name, "", role)
		} else if err == nil && u.Role != role {
			if err := s.SetUserRole(ctx, u.ID, role); err != nil {
				return nil, err
			}
			u.Role = role
		}
		if err != nil {
			return nil, err
		}
		switch role {
		case "admin":
			sum.Admins++
		default:
			sum.Users++
		}
		return u, nil
	}

	admins := adminEmails
	if len(admins) == 0 {
		admins = []string{"ada@example.com", "amy@example.com"}
	}
	var firstAdmin *User
	for _, email := range admins {
		u, err := ensure(email, displayName(email), "admin")
		if err != nil {
			return sum, err
		}
		if firstAdmin == nil {
			firstAdmin = u
		}
	}
	rita, err := ensure("renter@example.com", "Rita Renter", "user")
	if err != nil {
		return sum, err
	}
	gus, err := ensure("guest@example.com", "Gus Guest", "user")
	if err != nil {
		return sum, err
	}

	today := now.In(loc)
	day := func(offset int) string {
		return today.AddDate(0, 0, offset).Format("2006-01-02")
	}
	ts := func(d time.Duration) string { return now.Add(d).UTC().Format(time.RFC3339Nano) }
	dayDur := func(n int) time.Duration { return time.Duration(n) * 24 * time.Hour }

	type seedRes struct {
		owner     *User
		start, en int
		status    string
		requested time.Duration
		decidedBy *int64
		decidedAt *time.Duration
		note      string
	}
	adminID := firstAdmin.ID
	ritaID := rita.ID
	rows := []seedRes{
		{rita, 10, 12, "approved", -dayDur(7), &adminID, ptr(-dayDur(6)), "weekend trip"},
		{gus, 5, 6, "rejected", -dayDur(4), &adminID, ptr(-dayDur(3)), "date already booked"},
		{rita, 30, 31, "cancelled", -dayDur(2), &ritaID, ptr(-dayDur(1)), "plans changed"},
		{gus, 15, 16, "pending", -3 * time.Hour, nil, nil, ""},
		{rita, 12, 14, "pending", -time.Hour, nil, nil, "overlaps an approved stay"},
		{gus, 20, 22, "pending", -5 * time.Hour, nil, nil, ""},
		{rita, 21, 23, "pending", -4 * time.Hour, nil, nil, "overlaps Gus"},
	}
	for _, r := range rows {
		var decidedBy any
		if r.decidedBy != nil {
			decidedBy = *r.decidedBy
		}
		var decidedAt any
		if r.decidedAt != nil {
			decidedAt = now.Add(*r.decidedAt).UTC().Format(time.RFC3339Nano)
		}
		res, err := s.db.ExecContext(ctx,
			`INSERT INTO reservations (owner_id, start_date, end_date, status, note, requested_at, decided_by, decided_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			r.owner.ID, day(r.start), day(r.en), r.status, r.note, ts(r.requested), decidedBy, decidedAt)
		if err != nil {
			return sum, fmt.Errorf("seed reservation %s..%s: %w", day(r.start), day(r.en), err)
		}
		id, _ := res.LastInsertId()
		if err := s.CreateAudit(ctx, nil, "system.seed", "reservation", id, `{"demo":true}`); err != nil {
			return sum, err
		}
		sum.Reservations++
	}

	if err := s.CreateAudit(ctx, nil, "system.seed", "system", 0,
		fmt.Sprintf(`{"admins":%d,"users":%d,"reservations":%d}`, sum.Admins, sum.Users, sum.Reservations)); err != nil {
		return sum, err
	}
	return sum, nil
}

// displayName derives "Ada Admin" from ada.admin@example.com style addresses.
func displayName(email string) string {
	local := email
	if i := strings.IndexByte(local, '@'); i >= 0 {
		local = local[:i]
	}
	parts := strings.FieldsFunc(local, func(r rune) bool { return r == '.' || r == '_' || r == '-' })
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	if len(parts) == 0 {
		return email
	}
	return strings.Join(parts, " ")
}

func ptr(d time.Duration) *time.Duration { return &d }
