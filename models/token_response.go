package models

type ITokenResponse interface {
	GetPromptTokens() int
	GetResponseTokens() int
	GetChoiceCount() int
	GetToolCount() int
	GetModel() string
	GetCacheWritePromptTokens() int
	GetCacheReadPromptTokens() int
}

// IDecisionResponse is the token response of a decision-model call. Besides
// token usage it reports how many questions the request asked and how many
// the model refused, for analytics.
type IDecisionResponse interface {
	ITokenResponse
	GetDecisionQuestions() int
	GetDecisionRefusals() int
}

// IPriceAdjustedResponse is a token response billed at other than the model's
// list price, such as a Message Batches result billed at half price. The
// gateway multiplies the record's cost by PriceMultiplier (1 means list price).
// ServiceTier names the vendor tier that set it ("batch", "priority"...); it
// is stored on the chat record and proxy log (ServiceTier), picks the LLM's
// price multiplier override (LLM.PriceMultipliers), and reaches the hub with
// edge usage.
type IPriceAdjustedResponse interface {
	ITokenResponse
	ServiceTier() string
	PriceMultiplier() float64
}

// ICacheTTLResponse is a token response that splits its cache writes by TTL
// (Anthropic usage.cache_creation, Bedrock usage.cacheDetails, OpenAI
// cache_write_tokens_details). A vendor has one short and one long TTL.
// GetCacheWrite1hPromptTokens is how many of GetCacheWritePromptTokens were
// written with the long one, billed at ModelPrice.CacheWrite1hPT: 1 hour for
// Anthropic and Bedrock, 12 hours for OpenAI. The rest have the short one: 5
// and 30 minutes.
type ICacheTTLResponse interface {
	ITokenResponse
	GetCacheWrite1hPromptTokens() int
}

// CacheWrite1hPromptTokens returns a response's long cache write tokens:
// 0 when it does not split its writes by TTL, and never more than its cache
// write tokens or less than 0.
func CacheWrite1hPromptTokens(r ITokenResponse) int {
	tr, ok := r.(ICacheTTLResponse)
	if !ok {
		return 0
	}
	return min(max(tr.GetCacheWrite1hPromptTokens(), 0), max(r.GetCacheWritePromptTokens(), 0))
}

// IReasoningResponse is a token response whose vendor says how much of the
// completion was reasoning. GetReasoningTokens is part of GetResponseTokens,
// never on top of it; nil when the vendor did not say.
type IReasoningResponse interface {
	ITokenResponse
	GetReasoningTokens() *int
}

// ReasoningTokens returns a response's reasoning tokens, between 0 and its
// response tokens, or nil when the vendor did not report them.
func ReasoningTokens(r ITokenResponse) *int {
	rr, ok := r.(IReasoningResponse)
	if !ok {
		return nil
	}
	n := rr.GetReasoningTokens()
	if n == nil {
		return nil
	}
	v := min(max(*n, 0), max(r.GetResponseTokens(), 0))
	return &v
}

// IPartialUsageResponse is a token response that knows which of its counts
// the vendor's answer did not hold in a readable form.
type IPartialUsageResponse interface {
	ITokenResponse
	MissingUsage() (prompt, completion bool)
}

// MissingUsage returns which counts of a response could not be read; none for
// a response that does not say.
func MissingUsage(r ITokenResponse) (prompt, completion bool) {
	if pr, ok := r.(IPartialUsageResponse); ok {
		return pr.MissingUsage()
	}
	return false, false
}
