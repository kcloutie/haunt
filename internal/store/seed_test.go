package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/kcloutier/haunt/internal/store"
)

func countRows(t *testing.T, st *store.Store, table string) int {
	t.Helper()
	var n int
	if err := st.DB().QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSeedDemoCreatesUsersAndAllStatuses(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	summary, err := st.SeedDemo(ctx, []string{"Ada@Example.com", "amy@example.com"}, now, time.UTC, false)
	if err != nil {
		t.Fatal(err)
	}
	if summary.Admins != 2 || summary.Users < 2 {
		t.Errorf("summary = %+v, want 2 admins and >=2 users", summary)
	}

	// Emails are normalized to lowercase; roles applied.
	u, err := st.GetUserByEmail(ctx, "ada@example.com")
	if err != nil {
		t.Fatal(err)
	}
	if u.Role != "admin" {
		t.Errorf("ada role = %q, want admin", u.Role)
	}

	var statuses []string
	rows, err := st.DB().Query("SELECT DISTINCT status FROM reservations ORDER BY status")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		statuses = append(statuses, s)
	}
	rows.Close()
	want := []string{"approved", "cancelled", "pending", "rejected"}
	if len(statuses) != len(want) {
		t.Fatalf("statuses = %v, want %v", statuses, want)
	}
	for i := range want {
		if statuses[i] != want[i] {
			t.Fatalf("statuses = %v, want %v", statuses, want)
		}
	}

	// At least one overlapping pair must exist among pending rows.
	var overlaps int
	row := st.DB().QueryRow(`SELECT COUNT(*) FROM reservations a JOIN reservations b
		ON a.id < b.id AND a.status = 'pending' AND b.status = 'pending'
		AND a.start_date <= b.end_date AND b.start_date <= a.end_date`)
	if err := row.Scan(&overlaps); err != nil {
		t.Fatal(err)
	}
	if overlaps == 0 {
		t.Error("seed produced no overlapping pending pair")
	}

	// A pending row must overlap an approved one (force-approve scenario).
	var force int
	row = st.DB().QueryRow(`SELECT COUNT(*) FROM reservations p JOIN reservations a
		ON p.status = 'pending' AND a.status = 'approved'
		AND p.start_date <= a.end_date AND a.start_date <= p.end_date`)
	if err := row.Scan(&force); err != nil {
		t.Fatal(err)
	}
	if force == 0 {
		t.Error("seed produced no pending-over-approved overlap")
	}

	if n := countRows(t, st, "audit_log"); n == 0 {
		t.Error("seed wrote no audit rows")
	}
	if summary.Reservations < 5 {
		t.Errorf("summary.Reservations = %d, want >= 5", summary.Reservations)
	}
}

func TestSeedDemoRefusesExistingReservations(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	if _, err := st.SeedDemo(ctx, nil, now, time.UTC, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SeedDemo(ctx, nil, now, time.UTC, false); err == nil {
		t.Fatal("second seed without force should fail")
	}
	if _, err := st.SeedDemo(ctx, nil, now, time.UTC, true); err != nil {
		t.Fatalf("seed with force should succeed: %v", err)
	}
}

func TestSeedDemoIdempotentUsers(t *testing.T) {
	st := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	if _, err := st.SeedDemo(ctx, []string{"ada@example.com"}, now, time.UTC, false); err != nil {
		t.Fatal(err)
	}
	before := countRows(t, st, "users")
	if _, err := st.SeedDemo(ctx, []string{"ada@example.com"}, now, time.UTC, true); err != nil {
		t.Fatal(err)
	}
	if after := countRows(t, st, "users"); after != before {
		t.Errorf("force re-seed duplicated users: %d -> %d", before, after)
	}
}
