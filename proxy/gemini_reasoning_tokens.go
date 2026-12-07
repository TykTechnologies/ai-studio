package proxy

import (
	"bytes"
	"context"
	"encoding/json"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

// geminiThoughts holds a Gemini response's thinking tokens
// (usageMetadata.thoughtsTokenCount) on the /ai and /v1 loopback hop. The
// Google AI client's usage has no such field (generative-ai-go v0.19.0), so
// the loopback transport reads it from the response as it passes (see
// signatureCarrier) and the translator reports it as reasoning tokens.
type geminiThoughts struct{ n atomic.Int64 }

type geminiThoughtsKey struct{}

// withGeminiThoughts gives ctx a fresh holder, one per driver attempt, so a
// failed rung's count never reaches the answer of the next.
func withGeminiThoughts(ctx context.Context) (context.Context, *geminiThoughts) {
	g := &geminiThoughts{}
	return context.WithValue(ctx, geminiThoughtsKey{}, g), g
}

func geminiThoughtsFrom(ctx context.Context) *geminiThoughts {
	g, _ := ctx.Value(geminiThoughtsKey{}).(*geminiThoughts)
	return g
}

var thoughtsTokenCountField = []byte(`"thoughtsTokenCount"`)

// observe reads one generateContent response object. Usage comes on the last
// object of a stream, and a later object's count replaces an earlier one's.
func (g *geminiThoughts) observe(obj []byte) {
	if g == nil || !bytes.Contains(obj, thoughtsTokenCountField) {
		return
	}
	var resp struct {
		UsageMetadata *struct {
			ThoughtsTokenCount *int64 `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if json.Unmarshal(obj, &resp) != nil || resp.UsageMetadata == nil || resp.UsageMetadata.ThoughtsTokenCount == nil {
		return
	}
	g.n.Store(*resp.UsageMetadata.ThoughtsTokenCount)
}

// reasoningTokensKey is the GenerationInfo key that carries the observed
// thinking tokens from the driver attempt to extractTokenUsageFromContentResponse.
const reasoningTokensKey = "tyk_reasoning_tokens"

// recordOn puts the observed count on every choice of resp.
func (g *geminiThoughts) recordOn(resp *llms.ContentResponse) {
	n := int(g.n.Load())
	if resp == nil || n <= 0 {
		return
	}
	for _, c := range resp.Choices {
		if c == nil {
			continue
		}
		if c.GenerationInfo == nil {
			c.GenerationInfo = map[string]any{}
		}
		c.GenerationInfo[reasoningTokensKey] = n
	}
}

// reasoningTokensOf is the count recordOn put on c, or 0.
func reasoningTokensOf(c *llms.ContentChoice) int {
	if c == nil {
		return 0
	}
	n, _ := c.GenerationInfo[reasoningTokensKey].(int)
	return n
}
