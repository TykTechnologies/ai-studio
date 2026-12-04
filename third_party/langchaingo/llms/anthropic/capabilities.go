package anthropic

// Tyk: not in upstream. One table of the request options each Claude model
// rejects, used by this driver and by the gateway's translators (proxy/).

import (
	"errors"
	"regexp"
	"strings"
)

// Capabilities says which request options a Claude model rejects. The zero
// value (an unknown or older model) rejects none: the request goes out as
// configured.
type Capabilities struct {
	// NoSampling: the model rejects temperature, top_p and top_k (any
	// non-default value is a 400), so they are never sent.
	NoSampling bool
	// AdaptiveThinkingOnly: the model rejects thinking {type: "enabled",
	// budget_tokens}; a thinking budget is sent as {type: "adaptive"}.
	// {type: "disabled"} is never sent to these models.
	AdaptiveThinkingOnly bool
	// NoForcedToolChoice: the model rejects tool_choice "any" and "tool".
	NoForcedToolChoice bool
	// ThinksByDefault: with no thinking option the model runs adaptive
	// thinking, which counts toward max_tokens, and a response can begin
	// with thinking blocks.
	ThinksByDefault bool
}

// ErrForcedToolChoiceUnsupported is wrapped by the error returned, before
// anything is sent, when tool_choice is "required" or a named function and
// the model is NoForcedToolChoice.
var ErrForcedToolChoiceUnsupported = errors.New("tool_choice any/tool is not supported")

// noSamplingModels reject temperature/top_p/top_k. Matched against
// NormalizeModelID; every Mythos model is in the family.
var noSamplingModels = map[string]bool{
	"claude-opus-4-7":   true,
	"claude-opus-4-8":   true,
	"claude-opus-5":     true,
	"claude-opus-5-5":   true,
	"claude-sonnet-5":   true,
	"claude-sonnet-5-5": true,
	"claude-haiku-5-5":  true,
	"claude-fable-5":    true,
	"claude-fable-5-1":  true,
	"claude-fable-5-2":  true,
}

// adaptiveOnlyModels take adaptive thinking only, in addition to every
// noSamplingModels entry.
var adaptiveOnlyModels = map[string]bool{
	"claude-opus-4-6":   true,
	"claude-sonnet-4-6": true,
}

// noForcedToolChoiceModels reject tool_choice "any" and "tool".
var noForcedToolChoiceModels = map[string]bool{
	"claude-sonnet-5-5": true,
	"claude-opus-5-5":   true,
	"claude-fable-5-1":  true,
	"claude-fable-5-2":  true,
	"claude-mythos-5-1": true,
	"claude-mythos-5-2": true,
}

// thinksByDefaultModels run adaptive thinking when the request has no
// thinking option. Every Fable and Mythos model is in the family.
var thinksByDefaultModels = map[string]bool{
	"claude-opus-5":     true,
	"claude-opus-5-5":   true,
	"claude-sonnet-5":   true,
	"claude-sonnet-5-5": true,
	"claude-haiku-5-5":  true,
}

var (
	// "-v1:0", "-v2:0" (Bedrock), "@20250929" or "@default" (Vertex).
	bedrockVersionSuffix = regexp.MustCompile(`-v\d+(:\d+)?$`)
	// "-20250929": a dated snapshot of a model.
	dateSuffix = regexp.MustCompile(`-\d{8}$`)
)

// NormalizeModelID reduces a Claude model ID to its first-party family ID:
// lower case, without a Bedrock prefix ("anthropic.", "us.anthropic.",
// "global.anthropic." and other region prefixes), a Bedrock version suffix
// ("-v1:0"), a Vertex "@date" suffix or a dated snapshot suffix. So
// "us.anthropic.claude-sonnet-4-5-20250929-v1:0", "claude-sonnet-4-5@20250929"
// and "claude-sonnet-4-5-20250929" are all "claude-sonnet-4-5".
func NormalizeModelID(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:] // an ARN or "models/..." path
	}
	if i := strings.Index(m, "anthropic."); i >= 0 {
		m = m[i+len("anthropic."):]
	}
	if i := strings.Index(m, "@"); i >= 0 {
		m = m[:i]
	}
	m = bedrockVersionSuffix.ReplaceAllString(m, "")
	m = dateSuffix.ReplaceAllString(m, "")
	return m
}

// ModelCapabilities returns what model rejects. Any ID form NormalizeModelID
// accepts works; an unknown model gets the zero value.
func ModelCapabilities(model string) Capabilities {
	id := NormalizeModelID(model)
	noSampling := noSamplingModels[id] || strings.HasPrefix(id, "claude-mythos")
	return Capabilities{
		NoSampling:           noSampling,
		AdaptiveThinkingOnly: noSampling || adaptiveOnlyModels[id],
		NoForcedToolChoice:   noForcedToolChoiceModels[id],
		ThinksByDefault: thinksByDefaultModels[id] ||
			strings.HasPrefix(id, "claude-fable") || strings.HasPrefix(id, "claude-mythos"),
	}
}
