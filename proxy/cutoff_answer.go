package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/rs/zerolog/log"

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
	if resp == nil || len(resp.Choices) == 0 {
		return nil, noFinishReason(ctx, vendor)
	}
	for _, group := range groupContentChoices(resp.Choices, n) {
		reason := groupStopReason(group)
		if (reason == "" || reason == "FinishReasonUnspecified") && !mayLackFinishReason(vendor) {
			return nil, noFinishReason(ctx, vendor)
		}
		if _, known := knownFinishReason(reason); !known {
			log.Warn().Ctx(ctx).Str("vendor", string(vendor)).Str("finish_reason", reason).
				Msg("finish reason is not known, reported as stop")
		}
	}
	return resp, nil
}

// noFinishReason fails over as any other cut-off answer does.
func noFinishReason(ctx context.Context, vendor models.Vendor) error {
	return llms.StreamCutOffError(ctx, fmt.Errorf("%w (%s): %w", errNoFinishReason, vendor, io.ErrUnexpectedEOF))
}

// mayLackFinishReason reports whether a whole answer of vendor can come
// without one: older Ollama servers send no done_reason, and the driver needs
// their done marker; OpenAI-compatible servers may send [DONE] alone, which
// the driver needs then.
func mayLackFinishReason(vendor models.Vendor) bool {
	return vendor == models.OLLAMA || vendor == models.OPENAI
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
