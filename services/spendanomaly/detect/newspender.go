package detect

import (
	"fmt"
	"math"
	"time"
)

// NewSpender applies the new-spender rule: a scope with under 24 hours of
// history whose spend since first seen reaches the daily floor opens a
// new_spender anomaly with low confidence, at most once per scope (EC-39;
// alreadyOpened is the caller's record of that). Unlike SelectBaseline,
// which works on the window clock, history and spend here are on the run
// clock: history = now − FirstSeen and spend is everything since FirstSeen.
func NewSpender(history time.Duration, spend, dailyFloor float64, alreadyOpened bool) (Verdict, error) {
	if !finite(dailyFloor) || dailyFloor <= 0 {
		return Verdict{}, fmt.Errorf("%w: floor %v must be a positive number", ErrInvalidInput, dailyFloor)
	}
	if !finite(spend) {
		return Verdict{}, fmt.Errorf("%w: spend must be finite", ErrInvalidInput)
	}
	v := Verdict{
		NewActivity: true,
		BandUpper:   dailyFloor,
		Floor:       dailyFloor,
		Actual:      spend,
		Excess:      math.Max(0, spend),
		Confidence:  ConfidenceLow,
	}
	if history < MinHistory && !alreadyOpened && spend >= dailyFloor {
		v.Candidate = true
		v.Severity = SeverityOf(v.Excess, dailyFloor, 0)
	}
	return v, nil
}
