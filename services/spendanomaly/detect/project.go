package detect

import (
	"fmt"
	"math"
)

// HourProfile returns the expected spend of each hour of a day: the median of
// that hour's same-hour-of-week samples (hours[h] holds hour h's samples).
func HourProfile(hours [24][]float64) [24]float64 {
	var p [24]float64
	for h, s := range hours {
		p[h] = Median(s)
	}
	return p
}

// ExpectedShare is the share of the day's expected spend that should have
// happened after elapsedHours (0–24, fractional for the current hour): the
// profile up to now divided by the whole day. An empty profile falls back to
// a linear share.
func ExpectedShare(profile [24]float64, elapsedHours float64) float64 {
	elapsed := math.Min(math.Max(elapsedHours, 0), 24)
	var total, sofar float64
	for h, v := range profile {
		total += v
		if part := elapsed - float64(h); part > 0 {
			sofar += v * math.Min(part, 1)
		}
	}
	if total <= 0 {
		return elapsed / 24
	}
	return sofar / total
}

// EarlyInput is a day in progress for the early signal.
type EarlyInput struct {
	// SoFar is the day's spend up to now.
	SoFar float64
	// Profile is the day's expected hourly spend (HourProfile).
	Profile      [24]float64
	ElapsedHours float64
	// DailySamples is the daily baseline (SelectBaseline, GranularityDay).
	DailySamples []float64
	Floors       Floors
	Sensitivity  Sensitivity
	Confidence   Confidence
}

// EvaluateEarly projects the day total as so_far / expected_share and judges
// it against the daily band. It is a candidate when projected ≥ daily
// band_upper and so_far ≥ the hourly floor. It returns false (no verdict)
// while expected_share < 0.15 (AC4). The verdict's Actual is so_far and
// Projected the projection; Expected, BandUpper, Excess, DeviationPct and
// Severity refer to the projected day total.
func EvaluateEarly(d Detector, in EarlyInput) (Verdict, bool, error) {
	if d == nil {
		return Verdict{}, false, fmt.Errorf("%w: nil Detector", ErrInvalidInput)
	}
	if !finite(in.SoFar) || in.SoFar < 0 {
		return Verdict{}, false, fmt.Errorf("%w: so_far must be a finite number ≥ 0", ErrInvalidInput)
	}
	if !finite(in.ElapsedHours) || in.ElapsedHours < 0 || in.ElapsedHours > 24 {
		return Verdict{}, false, fmt.Errorf("%w: elapsed hours %v must be in [0, 24]", ErrInvalidInput, in.ElapsedHours)
	}
	if !finite(in.Floors.Hourly) || in.Floors.Hourly <= 0 {
		return Verdict{}, false, fmt.Errorf("%w: hourly floor %v must be a positive number", ErrInvalidInput, in.Floors.Hourly)
	}
	share := ExpectedShare(in.Profile, in.ElapsedHours)
	if share < minExpectedShare {
		return Verdict{}, false, nil
	}
	projected := in.SoFar / share
	v, err := d.Evaluate(Input{
		Actual:      projected,
		Samples:     in.DailySamples,
		Floor:       in.Floors.Daily,
		Sensitivity: in.Sensitivity,
		Confidence:  in.Confidence,
	})
	if err != nil {
		return Verdict{}, false, err
	}
	v.Actual, v.Projected = in.SoFar, projected
	if in.SoFar < in.Floors.Hourly {
		v.Candidate, v.Severity = false, ""
	}
	return v, true, nil
}
