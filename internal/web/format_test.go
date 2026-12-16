package web

import "testing"

func TestHumanRange(t *testing.T) {
	tests := []struct {
		name       string
		start, end string
		want       string
	}{
		{"single day", "2027-01-02", "2027-01-02", "Sat, Jan 2, 2027"},
		{"same year", "2027-01-02", "2027-01-04", "Sat, Jan 2 → Mon, Jan 4, 2027"},
		{"crosses year", "2026-12-30", "2027-01-02", "Wed, Dec 30, 2026 → Sat, Jan 2, 2027"},
		{"bad start falls back", "nope", "2027-01-04", "nope → 2027-01-04"},
		{"bad end falls back", "2027-01-02", "nope", "2027-01-02 → nope"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := humanRange(tc.start, tc.end); got != tc.want {
				t.Errorf("humanRange(%q, %q) = %q, want %q", tc.start, tc.end, got, tc.want)
			}
		})
	}
}

func TestDayCount(t *testing.T) {
	tests := []struct {
		name       string
		start, end string
		want       int
	}{
		{"single day", "2027-01-02", "2027-01-02", 1},
		{"three days", "2027-01-02", "2027-01-04", 3},
		{"crosses year", "2026-12-30", "2027-01-02", 4},
		{"reversed range", "2027-01-04", "2027-01-02", 0},
		{"bad input", "nope", "2027-01-04", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := dayCount(tc.start, tc.end); got != tc.want {
				t.Errorf("dayCount(%q, %q) = %d, want %d", tc.start, tc.end, got, tc.want)
			}
		})
	}
}

func TestRelDay(t *testing.T) {
	tests := []struct {
		name        string
		date, today string
		want        string
	}{
		{"today", "2027-01-05", "2027-01-05", "today"},
		{"tomorrow", "2027-01-06", "2027-01-05", "tomorrow"},
		{"yesterday", "2027-01-04", "2027-01-05", "yesterday"},
		{"soon ahead", "2027-01-09", "2027-01-05", "in 4 days"},
		{"recent behind", "2027-01-02", "2027-01-05", "3 days ago"},
		{"far ahead blanks", "2027-03-01", "2027-01-05", ""},
		{"far behind blanks", "2026-11-01", "2027-01-05", ""},
		{"bad input blanks", "nope", "2027-01-05", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := relDay(tc.date, tc.today); got != tc.want {
				t.Errorf("relDay(%q, %q) = %q, want %q", tc.date, tc.today, got, tc.want)
			}
		})
	}
}
