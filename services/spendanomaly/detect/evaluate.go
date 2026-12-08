package detect

import (
	"errors"
	"fmt"
	"math"
	"slices"
)

// Input is one window to judge against its baseline.
type Input struct {
	// Actual is the window's value (or the projected day total for the early
	// signal).
	Actual float64
	// Samples are the baseline values of a BaselineReady baseline (see
	// SelectBaseline); at least one is required. All zeros is an idle scope.
	Samples []float64
	// Floor is the absolute floor for the window's granularity; it must be > 0.
	Floor       float64
	Sensitivity Sensitivity
	// Confidence is copied to the verdict; empty means normal.
	Confidence Confidence
}

// Detector judges one window. Robust is the default; another statistical
// model can replace it behind this interface.
type Detector interface {
	Evaluate(in Input) (Verdict, error)
}

// Robust is the median/MAD detector of the DESIGN:
//
//	expected   = median(samples)
//	MAD_eff    = max(MAD, 0.1·median, ε)
//	band_upper = expected + max(z·1.4826·MAD_eff, expected, floor)
//
// A window is a candidate when actual ≥ band_upper, so it must clear the
// robust score, a ≥100% deviation and the floor at once. A scope whose
// samples are all 0 (expected 0) is idle and needs actual ≥ 2·floor ("new activity"). Only
// upward moves are candidates.
type Robust struct{}

var _ Detector = Robust{}

// ErrInvalidInput is returned for inputs the rules cannot judge.
var ErrInvalidInput = errors.New("detect: invalid input")

// Evaluate implements Detector.
func (Robust) Evaluate(in Input) (Verdict, error) {
	z, ok := in.Sensitivity.Z()
	if !ok {
		return Verdict{}, fmt.Errorf("%w: unknown sensitivity %q", ErrInvalidInput, in.Sensitivity)
	}
	if !finite(in.Floor) || in.Floor <= 0 {
		return Verdict{}, fmt.Errorf("%w: floor %v must be a positive number", ErrInvalidInput, in.Floor)
	}
	if len(in.Samples) == 0 {
		return Verdict{}, fmt.Errorf("%w: no baseline samples", ErrInvalidInput)
	}
	if !finite(in.Actual) || !finite(in.Samples...) {
		return Verdict{}, fmt.Errorf("%w: actual and samples must be finite", ErrInvalidInput)
	}
	// Spend, tokens and requests are never negative; a negative amount
	// would read as an idle scope with new activity.
	if in.Actual < 0 || slices.ContainsFunc(in.Samples, func(x float64) bool { return x < 0 }) {
		return Verdict{}, fmt.Errorf("%w: actual and samples must be ≥ 0", ErrInvalidInput)
	}
	conf := in.Confidence
	if conf == "" {
		conf = ConfidenceNormal
	}

	expected := Median(in.Samples)
	madEff := math.Max(MAD(in.Samples), math.Max(madMedianFraction*expected, madEpsilon))
	band := expected + math.Max(z*madToSigma*madEff, math.Max(expected, in.Floor))
	newActivity := expected <= 0
	if newActivity {
		band = math.Max(band, idleFloorMultiple*in.Floor)
	}

	v := Verdict{
		NewActivity: newActivity,
		Expected:    expected,
		BandUpper:   band,
		Floor:       in.Floor,
		Actual:      in.Actual,
		Excess:      math.Max(0, in.Actual-expected),
		Confidence:  conf,
	}
	if !newActivity {
		v.DeviationPct = v.Excess / expected * 100
	}
	if in.Actual >= band {
		v.Candidate = true
		v.Severity = SeverityOf(v.Excess, in.Floor, v.DeviationPct)
	}
	return v, nil
}

// SeverityOf grades a candidate: critical if the excess is ≥ 10× the floor or
// the deviation ≥ 1000%, high if ≥ 4× or ≥ 400%, otherwise medium. Pass a
// deviation of 0 for new activity (no baseline to deviate from).
func SeverityOf(excess, floor, deviationPct float64) Severity {
	switch {
	case excess >= criticalFloorMultiple*floor || deviationPct >= criticalDeviationPct:
		return SeverityCritical
	case excess >= highFloorMultiple*floor || deviationPct >= highDeviationPct:
		return SeverityHigh
	}
	return SeverityMedium
}
