package partition

import "time"

// Granularity is the span of one partition. Periods start at midnight UTC.
type Granularity int

const (
	Day Granularity = iota + 1
	Month
)

// period is the half-open span [from, to) of one partition.
type period struct{ from, to time.Time }

// periodAt is the period of g that holds t.
func (g Granularity) periodAt(t time.Time) period {
	y, m, d := t.UTC().Date()
	if g == Month {
		d = 1
	}
	return g.startingAt(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}

func (g Granularity) startingAt(from time.Time) period {
	if g == Month {
		return period{from, from.AddDate(0, 1, 0)}
	}
	return period{from, from.AddDate(0, 0, 1)}
}

func (g Granularity) next(p period) period { return g.startingAt(p.to) }

func (g Granularity) previous(p period) period { return g.periodAt(p.from.Add(-time.Nanosecond)) }

func (g Granularity) layout() string {
	if g == Month {
		return "200601"
	}
	return "20060102"
}

// partitionName is the name of table's partition for p: llm_calls_p20260131
// or, by month, llm_calls_p202601.
func (g Granularity) partitionName(table string, p period) string {
	return table + "_p" + p.from.Format(g.layout())
}

// bound is p as Postgres prints a partition's bound in a session with
// TimeZone UTC and DateStyle ISO; it is also what CREATE and ATTACH take.
func (p period) bound() string {
	const layout = "2006-01-02 15:04:05+00"
	return "FOR VALUES FROM ('" + p.from.Format(layout) + "') TO ('" + p.to.Format(layout) + "')"
}

// managedPeriod returns the period of the partition of table called name
// with the given bound, if the maintainer could have created it: the name
// is exactly the one it gives that period, and the bound exactly the
// period's.
func (g Granularity) managedPeriod(table, name, bound string) (period, bool) {
	prefix := table + "_p"
	if len(name) != len(prefix)+len(g.layout()) || name[:len(prefix)] != prefix {
		return period{}, false
	}
	from, err := time.Parse(g.layout(), name[len(prefix):])
	if err != nil {
		return period{}, false
	}
	p := g.startingAt(from)
	return p, p.bound() == bound
}

// dropGrace is how much longer than its retention a partition is kept: a
// writer that checked a row's age just before the row left the retention
// window, or whose clock is a little behind, still finds the partition.
const dropGrace = time.Hour

// expired reports whether every row of p is older than days days at now
// (and dropGrace more). days 0 keeps everything.
func (p period) expired(now time.Time, days int) bool {
	return days > 0 && !p.to.After(now.UTC().AddDate(0, 0, -days).Add(-dropGrace))
}
