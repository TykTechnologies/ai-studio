package budget

import (
	"fmt"
	"time"
)

// PeriodKind is how long a budget period runs before the budget renews.
type PeriodKind string

const (
	PeriodMonthly PeriodKind = "monthly"
	PeriodWeekly  PeriodKind = "weekly"
	PeriodDaily   PeriodKind = "daily"
)

// ParsePeriodKind accepts "" (unset), "monthly", "weekly" and "daily",
// exactly as written, and rejects anything else.
func ParsePeriodKind(s string) (PeriodKind, error) {
	k := PeriodKind(s)
	if !k.Valid() {
		return "", fmt.Errorf("invalid budget period %q: must be monthly, weekly, daily or empty", s)
	}
	return k, nil
}

// Valid reports whether k is unset ("") or one of the known kinds.
func (k PeriodKind) Valid() bool {
	switch k {
	case "", PeriodMonthly, PeriodWeekly, PeriodDaily:
		return true
	}
	return false
}

// Effective is the kind the period maths uses: weekly and daily as they are,
// anything else (unset or unknown) monthly, as in Period.
func (k PeriodKind) Effective() PeriodKind {
	switch k {
	case PeriodWeekly, PeriodDaily:
		return k
	}
	return PeriodMonthly
}

// isoWeekAnchor is a Monday, so weekly periods with no start date are ISO
// weeks (Monday 00:00 UTC to the next Monday).
var isoWeekAnchor = time.Date(1970, 1, 5, 0, 0, 0, 0, time.UTC)

// Period returns the budget period of kind containing now. start is
// inclusive and next, the start of the following period, exclusive. Unset or
// unknown kinds are monthly.
//
// Monthly periods are anchored on the day of month of ref (the 1st when ref
// is nil), in now's location. Anchor days past the end of a short month fall
// on its last day: an anchor on the 31st starts periods on Feb 28 (or 29),
// Mar 31, Apr 30.
//
// Weekly periods run in seven-day steps from 00:00 UTC on ref's UTC date, or
// from a Monday when ref is nil (ISO weeks); ref may lie after now. Daily
// periods run from 00:00 UTC. Weekly and daily instants are in UTC whatever
// now's location is, so hub, edges and UI agree.
func Period(kind PeriodKind, ref *time.Time, now time.Time) (start, next time.Time) {
	switch kind.Effective() {
	case PeriodWeekly:
		anchor := isoWeekAnchor
		if ref != nil {
			anchor = utcMidnight(*ref)
		}
		weeks := floorDiv(now.Unix()-anchor.Unix(), 7*86400)
		start = anchor.AddDate(0, 0, int(7*weeks))
		return start, start.AddDate(0, 0, 7)
	case PeriodDaily:
		start = utcMidnight(now)
		return start, start.AddDate(0, 0, 1)
	}
	return monthlyPeriod(ref, now)
}

// PeriodStart returns the start of the budget period containing now (see
// Period).
func PeriodStart(kind PeriodKind, ref *time.Time, now time.Time) time.Time {
	start, _ := Period(kind, ref, now)
	return start
}

// SyncPeriod is the budget period the hub's budget sync and the edges key
// spend by: Period, with end the last second of the period (inclusive) rather
// than the next start. When ref falls inside the period (a budget reset part
// way through it), the period starts at ref itself, truncated to the second,
// so usage from before the reset is not counted. This holds for every kind.
func SyncPeriod(kind PeriodKind, ref *time.Time, now time.Time) (start, end time.Time) {
	start, next := Period(kind, ref, now)
	end = next.Add(-time.Second)
	if ref != nil && ref.After(start) && ref.Before(end) {
		start = ref.Truncate(time.Second)
	}
	return start, end
}

// monthlyPeriod is the monthly rule (see Period).
func monthlyPeriod(ref *time.Time, now time.Time) (start, next time.Time) {
	day := 1
	if ref != nil {
		day = ref.Day()
	}
	start = anchorIn(now.Year(), now.Month(), day, now.Location())
	if now.Before(start) {
		prev := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -1, 0)
		start = anchorIn(prev.Year(), prev.Month(), day, now.Location())
	}
	following := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, 1, 0)
	return start, anchorIn(following.Year(), following.Month(), day, now.Location())
}

// anchorIn is midnight on day of the month, or on the month's last day when
// it has fewer days.
func anchorIn(year int, month time.Month, day int, loc *time.Location) time.Time {
	if last := time.Date(year, month+1, 0, 0, 0, 0, 0, loc).Day(); day > last {
		day = last
	}
	return time.Date(year, month, day, 0, 0, 0, 0, loc)
}

// utcMidnight is 00:00 UTC on t's UTC date.
func utcMidnight(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// floorDiv divides rounding toward negative infinity.
func floorDiv(a, b int64) int64 {
	q := a / b
	if (a%b != 0) && ((a < 0) != (b < 0)) {
		q--
	}
	return q
}
