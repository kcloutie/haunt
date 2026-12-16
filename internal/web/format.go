package web

import (
	"fmt"
	"time"
)

// humanRange formats a whole-day range the way booking apps show dates:
// "Sat, Jan 3 → Mon, Jan 5, 2027". The year prints once (on the end date)
// unless the range crosses a year boundary. A single day prints as
// "Sat, Jan 2, 2027". Unparseable input falls back to the raw strings so a
// bad row never blanks a table cell.
func humanRange(start, end string) string {
	s, err := time.Parse(dateLayout, start)
	if err != nil {
		return start + " → " + end
	}
	e, err := time.Parse(dateLayout, end)
	if err != nil {
		return start + " → " + end
	}
	if s.Equal(e) {
		return s.Format("Mon, Jan 2, 2006")
	}
	if s.Year() == e.Year() {
		return s.Format("Mon, Jan 2") + " → " + e.Format("Mon, Jan 2, 2006")
	}
	return s.Format("Mon, Jan 2, 2006") + " → " + e.Format("Mon, Jan 2, 2006")
}

// dayCount is the inclusive whole-day length of a range; 0 for bad input.
func dayCount(start, end string) int {
	s, err := time.Parse(dateLayout, start)
	if err != nil {
		return 0
	}
	e, err := time.Parse(dateLayout, end)
	if err != nil {
		return 0
	}
	n := int(e.Sub(s).Hours()/24) + 1
	if n < 0 {
		return 0
	}
	return n
}

// relDay words a date relative to today for list rows: "today", "tomorrow",
// "in 4 days", "3 days ago". Beyond two weeks the human calendar date already
// says enough, so it returns "" and the template drops the hint.
func relDay(date, today string) string {
	d, err := time.Parse(dateLayout, date)
	if err != nil {
		return ""
	}
	t, err := time.Parse(dateLayout, today)
	if err != nil {
		return ""
	}
	switch n := int(d.Sub(t).Hours() / 24); {
	case n == 0:
		return "today"
	case n == 1:
		return "tomorrow"
	case n == -1:
		return "yesterday"
	case n > 1 && n <= 14:
		return fmt.Sprintf("in %d days", n)
	case n < -1 && n >= -14:
		return fmt.Sprintf("%d days ago", -n)
	}
	return ""
}
