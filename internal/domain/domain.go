// Package domain holds the pure reservation rules: date ranges, statuses and
// transitions, overlap. It imports no internal packages and never reads the
// wall clock; callers pass "today" in.
package domain

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// MaxRangeDays caps a single reservation request (build plan, Product Rule 1).
const MaxRangeDays = 30

// MaxNameLen caps a user's display name in characters (runes). Every write
// path enforces it: profile edit, admin override, and OAuth signup.
const MaxNameLen = 80

// FoldName is the single case- and space-insensitive identity of a display
// name. Collision detection and label lookup must both use it, so folding
// happens in Go rather than SQL (SQLite's LOWER/TRIM are ASCII-only).
func FoldName(name string) string { return strings.ToLower(strings.TrimSpace(name)) }

// dateLayout is the canonical whole-day format stored in SQLite.
const dateLayout = "2006-01-02"

// Validation sentinels. The HTTP layer maps these to status codes; wrap with
// %w so errors.Is works while the human-readable message is preserved.
var (
	ErrInvalidDate  = errors.New("invalid date")
	ErrEmptyRange   = errors.New("empty range")
	ErrRangeTooLong = errors.New("range too long")
	ErrDateInPast   = errors.New("date in past")

	// ErrBadTransition rejects illegal status changes (e.g. cancelling a
	// terminal row). ErrNotOwner marks an action only the reservation owner
	// may perform. ErrCancelTooLate blocks self-cancelling an approved stay
	// that has already started (start must be strictly in the future).
	ErrBadTransition = errors.New("illegal status transition")
	ErrNotOwner      = errors.New("not the reservation owner")
	ErrCancelTooLate = errors.New("cancel too late")
)

// Status is a reservation lifecycle state.
type Status string

const (
	StatusPending   Status = "pending"
	StatusApproved  Status = "approved"
	StatusRejected  Status = "rejected"
	StatusCancelled Status = "cancelled"
)

// Valid reports whether s is a known status.
func (s Status) Valid() bool {
	switch s {
	case StatusPending, StatusApproved, StatusRejected, StatusCancelled:
		return true
	}
	return false
}

// IsTerminal reports whether no transition out of s is allowed.
func (s Status) IsTerminal() bool { return s == StatusRejected || s == StatusCancelled }

// transitions is the allowed status transition table.
var transitions = map[Status]map[Status]bool{
	StatusPending:   {StatusApproved: true, StatusRejected: true, StatusCancelled: true},
	StatusApproved:  {StatusCancelled: true},
	StatusRejected:  {},
	StatusCancelled: {},
}

// CanTransition reports whether from -> to is a legal status change.
func CanTransition(from, to Status) bool { return transitions[from][to] }

// ParseDate parses a canonical YYYY-MM-DD date. It rejects non-canonical
// spellings and impossible calendar days.
func ParseDate(s string) (time.Time, error) {
	d, err := time.Parse(dateLayout, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%w %q (want YYYY-MM-DD)", ErrInvalidDate, s)
	}
	return d, nil
}

// DateRange is an inclusive whole-day range stored as canonical strings.
type DateRange struct {
	Start string `json:"start"`
	End   string `json:"end"`
}

// Validate checks format, ordering, and the 1 to MaxRangeDays day cap.
func (r DateRange) Validate() error {
	start, err := ParseDate(r.Start)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	end, err := ParseDate(r.End)
	if err != nil {
		return fmt.Errorf("end: %w", err)
	}
	if end.Before(start) {
		return fmt.Errorf("%w: end %s is before start %s", ErrEmptyRange, r.End, r.Start)
	}
	if days := daysBetween(start, end); days > MaxRangeDays {
		return fmt.Errorf("%w: range is %d days, maximum is %d", ErrRangeTooLong, days, MaxRangeDays)
	}
	return nil
}

// Days returns the inclusive day count. Invalid input yields 0; callers
// validate first.
func (r DateRange) Days() int {
	start, err := ParseDate(r.Start)
	if err != nil {
		return 0
	}
	end, err := ParseDate(r.End)
	if err != nil || end.Before(start) {
		return 0
	}
	return daysBetween(start, end)
}

// Overlaps reports inclusive range intersection: sharing a single boundary
// day counts as overlap.
func (r DateRange) Overlaps(o DateRange) bool { return r.Start <= o.End && o.Start <= r.End }

// ValidateNotPast rejects ranges starting before today (owner requests; admin
// direct create may backfill, see build plan Product Rule 2). today is
// compared as a calendar date; the time-of-day part is ignored.
func (r DateRange) ValidateNotPast(today time.Time) error {
	start, err := ParseDate(r.Start)
	if err != nil {
		return fmt.Errorf("start: %w", err)
	}
	t := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	if start.Before(t) {
		return fmt.Errorf("%w: start %s is in the past (today is %s)", ErrDateInPast, r.Start, today.Format(dateLayout))
	}
	return nil
}

// ValidateStartsFuture rejects ranges whose start is today or earlier. Owner
// self-cancel of an approved stay requires this (Product Rule 2); admins are
// exempt. today is compared as a calendar date in the property timezone.
func (r DateRange) ValidateStartsFuture(today time.Time) error {
	if _, err := ParseDate(r.Start); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if r.Start <= today.Format(dateLayout) {
		return fmt.Errorf("%w: stay starts %s and today is %s", ErrCancelTooLate, r.Start, today.Format(dateLayout))
	}
	return nil
}

func daysBetween(start, end time.Time) int {
	return int(end.Sub(start).Hours()/24) + 1
}
