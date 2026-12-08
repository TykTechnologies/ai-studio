package detect

import (
	"fmt"
	"time"
)

// BaselineInput describes the window whose baseline is selected. All times
// are on the window clock: the run time plays no part.
type BaselineInput struct {
	Granularity Granularity
	// Window is the start of the evaluated window (UTC hour or day).
	Window time.Time
	// FirstSeen is the start of the scope's first rollup hour. The history
	// is Window − FirstSeen, and no sample starts before FirstSeen, so a
	// window from before the scope existed never reads as 0 (a partial first
	// day is skipped too).
	FirstSeen time.Time
	// Value returns the scope's value for the window starting at start
	// (0 when there is no rollup).
	Value func(start time.Time) float64
	// Excluded reports whether the window starting at start is excluded
	// (anomalous, expected or muted). Exclusions apply only while start is
	// at most ExclusionWindow before Window (EC-13). Nil means none.
	Excluded func(start time.Time) bool
}

// BaselineStatus says whether a window can be judged.
type BaselineStatus string

const (
	// BaselineReady: Samples holds at least one usable sample.
	BaselineReady BaselineStatus = "ready"
	// BaselineWarmingUp: under 24 hours of history; only the new-spender
	// rule runs (EC-9).
	BaselineWarmingUp BaselineStatus = "warming_up"
	// BaselineNoSamples: every candidate sample was excluded. The window is
	// not judged: an empty baseline is not an idle scope.
	BaselineNoSamples BaselineStatus = "no_samples"
)

// Baseline is the selected sample set.
type Baseline struct {
	Status BaselineStatus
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
// The status is BaselineWarmingUp under 24 hours of history and
// BaselineNoSamples when the fallback has no usable sample; only
// BaselineReady windows are judged.
func SelectBaseline(in BaselineInput) (Baseline, error) {
	if in.Granularity != GranularityHour && in.Granularity != GranularityDay {
		return Baseline{}, fmt.Errorf("%w: unknown granularity %q", ErrInvalidInput, in.Granularity)
	}
	if in.Value == nil {
		return Baseline{}, fmt.Errorf("%w: nil Value", ErrInvalidInput)
	}
	if in.FirstSeen.IsZero() {
		return Baseline{}, fmt.Errorf("%w: zero FirstSeen", ErrInvalidInput)
	}
	if in.Window.IsZero() {
		return Baseline{}, fmt.Errorf("%w: zero Window", ErrInvalidInput)
	}
	history := in.Window.Sub(in.FirstSeen)
	if history < MinHistory {
		return Baseline{Status: BaselineWarmingUp}, nil
	}
	if history >= FullHistory {
		if b := in.collect(baselineWeeks, week, ConfidenceNormal); len(b.Samples) >= minPrimarySamples {
			return b, nil
		}
	}
	b := in.collect(fallbackDays, day, ConfidenceLow)
	if len(b.Samples) == 0 {
		b.Status = BaselineNoSamples
	}
	return b, nil
}

// collect gathers up to n samples spaced step apart before the window,
// stopping at the first window that starts before FirstSeen and skipping
// recent exclusions.
func (in BaselineInput) collect(n int, step time.Duration, conf Confidence) Baseline {
	b := Baseline{Status: BaselineReady, Confidence: conf}
	for k := 1; k <= n; k++ {
		age := time.Duration(k) * step
		start := in.Window.Add(-age)
		if start.Before(in.FirstSeen) {
			break
		}
		if age <= ExclusionWindow && in.Excluded != nil && in.Excluded(start) {
			continue
		}
		b.Starts = append(b.Starts, start)
		b.Samples = append(b.Samples, in.Value(start))
	}
	return b
}
