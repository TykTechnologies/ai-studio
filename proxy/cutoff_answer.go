package proxy

import (
	"context"
	"errors"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// errNoFinishReason: the vendor always says why an answer ended, and this one
// does not.
var errNoFinishReason = errors.New("the answer has no finish reason")

// wholeAnswer passes on what a driver returned for an attempt, turning an
// answer that is not whole into an error: the attempt's context is done, the
// loopback stream broke off, or the finish reason is missing. The drivers
// report a cut-off stream themselves; this holds when one does not. Call it
// once relay has been asked for a block (streamBlocked), which reads the
// stream to its end, and before ctx is cancelled.
func wholeAnswer(ctx context.Context, relay *loopbackRelay, vendor models.Vendor, n int, resp *llms.ContentResponse, err error) (*llms.ContentResponse, error) {
	if err != nil {
		return nil, err
	}
	if ctx.Err() != nil || relay.streamBroke() {
		return nil, llms.StreamCutOffError(ctx, nil)
	}
	if !hasFinishReason(vendor, n, resp) {
		return nil, llms.StreamCutOffError(ctx, fmt.Errorf("%w (%s)", errNoFinishReason, vendor))
	}
	return resp, nil
}

// hasFinishReason reports whether each of the n completions asked for says why
// it ended.
func hasFinishReason(vendor models.Vendor, n int, resp *llms.ContentResponse) bool {
	if resp == nil || len(resp.Choices) == 0 {
		return false
	}
	switch vendor {
	case models.OLLAMA:
		return true // its driver reports none, and needs the vendor's done marker
	case models.OPENAI:
		return true // compatible servers may send [DONE] alone, which the driver needs then
	}
	for _, group := range groupContentChoices(resp.Choices, n) {
		if reason := groupStopReason(group); reason == "" || reason == "FinishReasonUnspecified" {
			return false
		}
	}
	return true
}

// groupStopReason is the first stop reason a turn's content blocks carry.
func groupStopReason(group []*llms.ContentChoice) string {
	for _, c := range group {
		if c.StopReason != "" {
			return c.StopReason
		}
	}
	return ""
}
