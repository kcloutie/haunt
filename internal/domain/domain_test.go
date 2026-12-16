package domain

import (
	"strings"
	"testing"
	"time"
)

func TestParseDate(t *testing.T) {
	tests := []struct {
		in    string
		valid bool
	}{
		{"2026-07-04", true},
		{"2024-02-29", true}, // leap year
		{"2026-02-30", false},
		{"2025-02-29", false}, // non-leap
		{"2026-2-1", false},   // not canonical
		{"2026-02-01T00:00", false},
		{"2026-02-01 ", false},
		{"", false},
	}
	for _, tc := range tests {
		d, err := ParseDate(tc.in)
		if tc.valid && err != nil {
			t.Errorf("ParseDate(%q): unexpected error %v", tc.in, err)
		}
		if !tc.valid && err == nil {
			t.Errorf("ParseDate(%q) = %v, want error", tc.in, d)
		}
	}
}

func TestDateRangeValidate(t *testing.T) {
	tests := []struct {
		name    string
		r       DateRange
		wantErr string // empty means valid
	}{
		{"single day", DateRange{Start: "2026-07-01", End: "2026-07-01"}, ""},
		{"30 days exactly", DateRange{Start: "2026-07-01", End: "2026-07-30"}, ""},
		{"31 days", DateRange{Start: "2026-07-01", End: "2026-07-31"}, "30"},
		{"reversed", DateRange{Start: "2026-07-05", End: "2026-07-01"}, "before"},
		{"bad start", DateRange{Start: "2026-13-01", End: "2026-13-05"}, "start"},
		{"bad end", DateRange{Start: "2026-07-01", End: "x"}, "end"},
		{"empty", DateRange{}, "start"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.r.Validate()
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Validate() = %v, want nil", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("Validate() = %v, want error containing %q", err, tc.wantErr)
			}
		})
	}
}

func TestDateRangeDays(t *testing.T) {
	tests := []struct {
		r    DateRange
		want int
	}{
		{DateRange{Start: "2026-07-01", End: "2026-07-01"}, 1},
		{DateRange{Start: "2026-07-01", End: "2026-07-31"}, 31},
		{DateRange{Start: "2026-12-30", End: "2027-01-02"}, 4}, // across year
	}
	for _, tc := range tests {
		if got := tc.r.Days(); got != tc.want {
			t.Errorf("%v.Days() = %d, want %d", tc.r, got, tc.want)
		}
	}
}

func TestOverlaps(t *testing.T) {
	tests := []struct {
		name string
		a, b DateRange
		want bool
	}{
		{"same day", DateRange{"2026-07-10", "2026-07-10"}, DateRange{"2026-07-10", "2026-07-10"}, true},
		{"shared boundary day", DateRange{"2026-07-01", "2026-07-10"}, DateRange{"2026-07-10", "2026-07-15"}, true},
		{"adjacent no overlap", DateRange{"2026-07-01", "2026-07-09"}, DateRange{"2026-07-10", "2026-07-15"}, false},
		{"contained", DateRange{"2026-07-01", "2026-07-31"}, DateRange{"2026-07-10", "2026-07-12"}, true},
		{"disjoint", DateRange{"2026-07-01", "2026-07-05"}, DateRange{"2026-08-01", "2026-08-05"}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.a.Overlaps(tc.b); got != tc.want {
				t.Errorf("Overlaps = %v, want %v", got, tc.want)
			}
			if got := tc.b.Overlaps(tc.a); got != tc.want {
				t.Errorf("reverse Overlaps = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestValidateNotPast(t *testing.T) {
	today := time.Date(2026, 7, 15, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		r       DateRange
		wantErr bool
	}{
		{"starts today", DateRange{Start: "2026-07-15", End: "2026-07-20"}, false},
		{"starts tomorrow", DateRange{Start: "2026-07-16", End: "2026-07-20"}, false},
		{"starts yesterday", DateRange{Start: "2026-07-14", End: "2026-08-01"}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.r.ValidateNotPast(today)
			if tc.wantErr && err == nil {
				t.Fatal("want error, got nil")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
		})
	}
}

func TestStatusTransitions(t *testing.T) {
	tests := []struct {
		from, to Status
		want     bool
	}{
		{StatusPending, StatusApproved, true},
		{StatusPending, StatusRejected, true},
		{StatusPending, StatusCancelled, true}, // owner withdraws
		{StatusApproved, StatusCancelled, true},
		{StatusRejected, StatusPending, false},
		{StatusCancelled, StatusApproved, false},
		{StatusApproved, StatusApproved, false},
		{StatusPending, StatusPending, false},
		{"bogus", StatusApproved, false},
	}
	for _, tc := range tests {
		if got := CanTransition(tc.from, tc.to); got != tc.want {
			t.Errorf("CanTransition(%q, %q) = %v, want %v", tc.from, tc.to, got, tc.want)
		}
	}
}

func TestStatusIsTerminal(t *testing.T) {
	if StatusRejected.IsTerminal() != true || StatusCancelled.IsTerminal() != true {
		t.Error("rejected and cancelled must be terminal")
	}
	if StatusPending.IsTerminal() || StatusApproved.IsTerminal() {
		t.Error("pending and approved must not be terminal")
	}
}
