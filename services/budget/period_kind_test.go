package budget

import (
	"testing"
	"time"
)

func TestParsePeriodKind(t *testing.T) {
	for _, s := range []string{"", "monthly", "weekly", "daily"} {
		k, err := ParsePeriodKind(s)
		if err != nil || string(k) != s {
			t.Errorf("ParsePeriodKind(%q) = %q, %v", s, k, err)
		}
	}
	for _, s := range []string{"Weekly", "WEEKLY", " weekly", "week", "yearly", "monthly "} {
		if _, err := ParsePeriodKind(s); err == nil {
			t.Errorf("ParsePeriodKind(%q) accepted", s)
		}
		if PeriodKind(s).Valid() {
			t.Errorf("PeriodKind(%q).Valid() = true", s)
		}
	}
	if got := PeriodKind("").Effective(); got != PeriodMonthly {
		t.Errorf(`"".Effective() = %q`, got)
	}
	for k, want := range map[PeriodKind]PeriodKind{PeriodMonthly: PeriodMonthly, PeriodWeekly: PeriodWeekly, PeriodDaily: PeriodDaily, "fortnightly": PeriodMonthly} {
		if got := k.Effective(); got != want {
			t.Errorf("%q.Effective() = %q, want %q", k, got, want)
		}
	}
}

func TestPeriodWeeklyAndDaily(t *testing.T) {
	utc := func(y int, m time.Month, d, h, min, s int) time.Time {
		return time.Date(y, m, d, h, min, s, 0, time.UTC)
	}
	day := func(y int, m time.Month, d int) time.Time { return utc(y, m, d, 0, 0, 0) }
	past := utc(2026, 11, 5, 15, 30, 0)                                             // Thursday
	future := utc(2026, 12, 20, 8, 0, 0)                                            // Sunday
	lateWest := time.Date(2026, 11, 5, 23, 30, 0, 0, time.FixedZone("-5", -5*3600)) // Nov 6 04:30 UTC

	cases := []struct {
		name            string
		kind            PeriodKind
		ref             *time.Time
		now             time.Time
		wantStart, want time.Time
	}{
		{"weekly no anchor, Tuesday", PeriodWeekly, nil, utc(2026, 12, 1, 10, 0, 0), day(2026, 11, 30), day(2026, 12, 7)},
		{"weekly no anchor, Sunday 23:59:59", PeriodWeekly, nil, utc(2026, 12, 6, 23, 59, 59), day(2026, 11, 30), day(2026, 12, 7)},
		{"weekly no anchor, Monday 00:00", PeriodWeekly, nil, day(2026, 12, 7), day(2026, 12, 7), day(2026, 12, 14)},
		{"weekly no anchor, year rollover", PeriodWeekly, nil, utc(2027, 1, 1, 12, 0, 0), day(2026, 12, 28), day(2027, 1, 4)},
		{"weekly no anchor, before 1970 anchor", PeriodWeekly, nil, utc(1969, 12, 31, 12, 0, 0), day(1969, 12, 29), day(1970, 1, 5)},
		{"weekly anchor in the past", PeriodWeekly, &past, utc(2026, 12, 1, 10, 0, 0), day(2026, 11, 26), day(2026, 12, 3)},
		{"weekly anchor in the past, on its weekday", PeriodWeekly, &past, day(2026, 12, 3), day(2026, 12, 3), day(2026, 12, 10)},
		{"weekly anchor in the future", PeriodWeekly, &future, utc(2026, 12, 1, 10, 0, 0), day(2026, 11, 29), day(2026, 12, 6)},
		{"weekly anchor uses the UTC date", PeriodWeekly, &lateWest, utc(2026, 11, 12, 1, 0, 0), day(2026, 11, 6), day(2026, 11, 13)},
		{"daily", PeriodDaily, nil, utc(2026, 12, 1, 10, 0, 0), day(2026, 12, 1), day(2026, 12, 2)},
		{"daily ignores the anchor", PeriodDaily, &past, utc(2026, 12, 1, 10, 0, 0), day(2026, 12, 1), day(2026, 12, 2)},
		{"daily 23:59:59", PeriodDaily, nil, utc(2026, 12, 31, 23, 59, 59), day(2026, 12, 31), day(2027, 1, 1)},
		{"daily year rollover", PeriodDaily, nil, day(2027, 1, 1), day(2027, 1, 1), day(2027, 1, 2)},
	}
	for _, c := range cases {
		start, next := Period(c.kind, c.ref, c.now)
		if !start.Equal(c.wantStart) || !next.Equal(c.want) {
			t.Errorf("%s: Period = %v .. %v, want %v .. %v", c.name, start, next, c.wantStart, c.want)
		}
		if c.now.Before(start) || !c.now.Before(next) {
			t.Errorf("%s: now %v outside its period %v .. %v", c.name, c.now, start, next)
		}
		if start.Location() != time.UTC || next.Location() != time.UTC {
			t.Errorf("%s: period %v .. %v not in UTC", c.name, start, next)
		}
		if got := PeriodStart(c.kind, c.ref, c.now); !got.Equal(start) {
			t.Errorf("%s: PeriodStart = %v, want %v", c.name, got, start)
		}
	}
}

// Weekly and daily periods are the same instants (in UTC) whatever now's
// location is; monthly keeps following now's location.
func TestPeriodWeeklyAndDailyIgnoreLocation(t *testing.T) {
	ref := time.Date(2026, 11, 5, 15, 30, 0, 0, time.UTC)
	zones := []*time.Location{time.FixedZone("+9", 9*3600), time.FixedZone("-8", -8*3600), time.FixedZone("+14", 14*3600)}
	// Instants near UTC midnight and the week boundary, where local dates differ.
	for _, base := range []time.Time{
		time.Date(2026, 12, 6, 23, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 7, 0, 30, 0, 0, time.UTC),
		time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC),
	} {
		for _, kind := range []PeriodKind{PeriodWeekly, PeriodDaily} {
			for _, r := range []*time.Time{nil, &ref} {
				wantStart, wantNext := Period(kind, r, base)
				wantSyncStart, wantSyncEnd := SyncPeriod(kind, r, base)
				for _, loc := range zones {
					now := base.In(loc)
					start, next := Period(kind, r, now)
					if start != wantStart || next != wantNext {
						t.Errorf("%s ref=%v now=%v: Period = %v .. %v, want %v .. %v", kind, r, now, start, next, wantStart, wantNext)
					}
					syncStart, syncEnd := SyncPeriod(kind, r, now)
					if syncStart != wantSyncStart || syncEnd != wantSyncEnd {
						t.Errorf("%s ref=%v now=%v: SyncPeriod = %v .. %v, want %v .. %v", kind, r, now, syncStart, syncEnd, wantSyncStart, wantSyncEnd)
					}
				}
			}
		}
	}
	// Monthly is unchanged: midnight in now's location.
	loc := time.FixedZone("+9", 9*3600)
	start, _ := Period(PeriodMonthly, nil, time.Date(2026, 12, 9, 12, 0, 0, 0, loc))
	if want := time.Date(2026, 12, 1, 0, 0, 0, 0, loc); !start.Equal(want) {
		t.Errorf("monthly start = %v, want %v", start, want)
	}
}

func TestPeriodWeeklyAndDailyContiguous(t *testing.T) {
	ref := time.Date(2026, 1, 3, 9, 30, 0, 0, time.UTC)
	for _, kind := range []PeriodKind{PeriodWeekly, PeriodDaily} {
		for _, r := range []*time.Time{nil, &ref} {
			_, next := Period(kind, r, time.Date(2025, 12, 1, 0, 0, 0, 0, time.UTC))
			for i := 0; i < 120; i++ {
				start, following := Period(kind, r, next)
				if !start.Equal(next) {
					t.Fatalf("%s: period after %v starts at %v", kind, next, start)
				}
				if prevStart, _ := Period(kind, r, next.Add(-time.Nanosecond)); !prevStart.Before(start) {
					t.Fatalf("%s: instant before %v is in period %v", kind, next, prevStart)
				}
				next = following
			}
		}
	}
}

// Unset and unknown kinds use the monthly rule.
func TestPeriodUnsetAndUnknownAreMonthly(t *testing.T) {
	ref := time.Date(2026, 1, 31, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	wantStart, wantNext := Period(PeriodMonthly, &ref, now)
	for _, k := range []PeriodKind{"", "fortnightly"} {
		start, next := Period(k, &ref, now)
		if !start.Equal(wantStart) || !next.Equal(wantNext) {
			t.Errorf("kind %q: Period = %v .. %v, want %v .. %v", k, start, next, wantStart, wantNext)
		}
	}
}

func TestSyncPeriodWeeklyAndDaily(t *testing.T) {
	utc := func(d, h, min, s int) time.Time { return time.Date(2026, 12, d, h, min, s, 0, time.UTC) }
	// A reset on Wednesday Dec 2 at 14:05:07.5; for weekly it is also the anchor.
	reset := time.Date(2026, 12, 2, 14, 5, 7, 500, time.UTC)

	cases := []struct {
		name               string
		kind               PeriodKind
		ref                *time.Time
		now                time.Time
		wantStart, wantEnd time.Time
	}{
		{"weekly no anchor", PeriodWeekly, nil, utc(2, 10, 0, 0), time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC), utc(6, 23, 59, 59)},
		{"weekly reset starts the period at the reset", PeriodWeekly, &reset, utc(4, 0, 0, 0), utc(2, 14, 5, 7), utc(8, 23, 59, 59)},
		{"weekly week after reset", PeriodWeekly, &reset, utc(9, 0, 0, 0), utc(9, 0, 0, 0), utc(15, 23, 59, 59)},
		{"daily reset starts the day at the reset", PeriodDaily, &reset, utc(2, 20, 0, 0), utc(2, 14, 5, 7), utc(2, 23, 59, 59)},
		{"daily day after reset", PeriodDaily, &reset, utc(3, 1, 0, 0), utc(3, 0, 0, 0), utc(3, 23, 59, 59)},
	}
	for _, c := range cases {
		start, end := SyncPeriod(c.kind, c.ref, c.now)
		if !start.Equal(c.wantStart) || !end.Equal(c.wantEnd) {
			t.Errorf("%s: SyncPeriod = %v .. %v, want %v .. %v", c.name, start, end, c.wantStart, c.wantEnd)
		}
	}
}
