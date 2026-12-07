package detect

import (
	"math"
	"time"
)

// NewSpender applies the new-spender rule: a scope with under 24 hours of
// history whose spend since first seen reaches the daily floor opens a
// new_spender anomaly with low confidence, at most once per scope (EC-39;
// alreadyOpened is the caller's record of that).
func NewSpender(history time.Duration, spend, dailyFloor float64, alreadyOpened bool) Verdict {
	v := Verdict{
		NewActivity: true,
		BandUpper:   dailyFloor,
		Floor:       dailyFloor,
		Actual:      spend,
		Excess:      math.Max(0, spend),
		Confidence:  ConfidenceLow,
	}
	if history < MinHistory && !alreadyOpened && dailyFloor > 0 && spend >= dailyFloor {
		v.Candidate = true
		v.Severity = SeverityOf(v.Excess, dailyFloor, 0)
	}
	return v
}
