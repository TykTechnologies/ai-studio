package detect

import (
	"fmt"
	"time"
)

// BaselineInput describes the window whose baseline is selected.
type BaselineInput struct {
	Granularity Granularity
	// Window is the start of the evaluated window (UTC hour or day).
	Window time.Time
	// History is the age of the scope's first rollup; it is capped at
	// MaxHistory. Windows older than the history are not samples.
	History time.Duration
	// Value returns the scope's value for the window starting at start
	// (0 when there is no rollup).
	Value func(start time.Time) float64
	// Excluded reports whether the window starting at start is excluded
	// (anomalous, expected or muted). Exclusions apply only while the window
	// is less than ExclusionMaxAge older than Window (EC-13). Nil means none.
	Excluded func(start time.Time) bool
}

// Baseline is the selected sample set.
type Baseline struct {
	// Starts are the sample window starts, newest first; Samples holds their
	// values in the same order. Contributors and the driver reuse Starts.
	Starts     []time.Time
	Samples    []float64
	Confidence Confidence
}

// SelectBaseline picks the baseline samples for a window:
//
//   - primary: the same hour of week (hourly) or the same weekday (daily) in
//     the previous 4 weeks, confidence normal;
//   - fallback, with under 14 days of history or fewer than 3 usable primary
//     samples: the same hour of day (hourly) or each day (daily) over the
//     last 7 days, confidence low (EC-10, EC-32).
//
// It returns false while the history is under 24 hours: only the new-spender
// rule runs then (EC-9).
func SelectBaseline(in BaselineInput) (Baseline, bool, error) {
	if in.Granularity != GranularityHour && in.Granularity != GranularityDay {
		return Baseline{}, false, fmt.Errorf("%w: unknown granularity %q", ErrInvalidInput, in.Granularity)
	}
	if in.Value == nil {
		return Baseline{}, false, fmt.Errorf("%w: nil Value", ErrInvalidInput)
	}
	history := min(in.History, MaxHistory)
	if history < MinHistory {
		return Baseline{}, false, nil
	}
	if history >= FullHistory {
		if b := in.collect(baselineWeeks, week, history, ConfidenceNormal); len(b.Samples) >= minPrimarySamples {
			return b, true, nil
		}
	}
	return in.collect(fallbackDays, day, history, ConfidenceLow), true, nil
}

// collect gathers up to n samples spaced step apart before the window,
// skipping windows older than the history and recent exclusions.
func (in BaselineInput) collect(n int, step, history time.Duration, conf Confidence) Baseline {
	b := Baseline{Confidence: conf}
	for k := 1; k <= n; k++ {
		age := time.Duration(k) * step
		if age > history {
			break
		}
		start := in.Window.Add(-age)
		if age < ExclusionMaxAge && in.Excluded != nil && in.Excluded(start) {
			continue
		}
		b.Starts = append(b.Starts, start)
		b.Samples = append(b.Samples, in.Value(start))
	}
	return b
}
