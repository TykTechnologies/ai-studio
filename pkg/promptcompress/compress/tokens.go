package compress

import (
	"strings"
	"unicode/utf8"

	"github.com/TykTechnologies/midsommar/v2/pkg/costmodel"
)

// Token counts are costmodel's estimates, calibrated per request.

// Estimator counts tokens for one model.
type Estimator struct {
	*costmodel.Estimator
	// bytesPerToken, when set, is the ratio measured on the request
	// (calibrated), and is used instead of the tokenizer.
	bytesPerToken float64
}

// Count returns the estimated tokens of s.
func (e *Estimator) Count(s string) int {
	if e.bytesPerToken == 0 || s == "" {
		return e.Estimator.Count(s)
	}
	return max(int(float64(len(s))/e.bytesPerToken+0.5), 1)
}

// tokenizes reports whether Count runs a tokenizer.
func (e *Estimator) tokenizes() bool {
	return e.bytesPerToken == 0 && e.Name() != costmodel.EstimatorChars
}

// EstimatorFor picks the estimator for a request in format to model.
func EstimatorFor(format, model string) *Estimator {
	return &Estimator{Estimator: costmodel.EstimatorFor(format, model)}
}

// Calibration: a request's counts use bytes per token measured with the
// tokenizer on at most calibrationBytes of its own text, at most
// calibrationLeafBytes from each leaf. tiktoken allocates hundreds of times
// the text it encodes, so encoding every leaf made a multi-megabyte request
// allocate more than a gigabyte (eac.78). Counts are reported, never used
// to decide anything, so an estimate cannot change the output (R1).
const (
	calibrationBytes     = 8 << 10
	calibrationLeafBytes = 2 << 10
)

// calibrated returns an estimator that counts bytes at the ratio e's
// tokenizer gives on texts; e itself for a ratio estimator or no text.
func (e *Estimator) calibrated(count func(string) int, texts []string) *Estimator {
	if !e.tokenizes() {
		return e
	}
	var b strings.Builder
	for _, t := range texts {
		if b.Len() >= calibrationBytes {
			break
		}
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(runePrefixString(t, min(calibrationLeafBytes, calibrationBytes-b.Len())))
	}
	sample := b.String()
	tokens := count(sample)
	if tokens <= 0 || len(sample) == 0 {
		return e
	}
	return &Estimator{Estimator: e.Estimator, bytesPerToken: float64(len(sample)) / float64(tokens)}
}

// runePrefixString is at most n bytes of s, ending on a rune boundary.
func runePrefixString(s string, n int) string {
	if n >= len(s) {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// selectionTokens is the size min_unit_tokens is compared with: UTF-8 bytes
// over four, whatever the model. Selection must depend only on the unit text
// and the policy (R1), so it cannot use the model's tokenizer.
func selectionTokens(s string) int {
	return (len(s) + 3) / 4
}
