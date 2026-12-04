package llmclient

import (
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/anthropic"
)

// reasoningFamilies are the model families that reason by default, with
// reasoning tokens counted against the output limit, per vendor: OpenAI's
// o-series and GPT-5 family, Google's Gemini 2.5 and 3 families, and
// Anthropic's thinking-by-default families (Sonnet 5 and 5.5, Opus 5 and
// 5.5, Haiku 5.5, Fable, Mythos; older Claude models think only when a
// request asks for it, and the judges never do). A family matches a model
// that is its name or continues it with "-" or "." (OpenAI, Anthropic), or
// that starts with it (Gemini). Anthropic IDs are normalized first, so
// Bedrock and Vertex spellings and dated snapshots match. Add a family here
// when a vendor ships one; an unlisted reasoning model gets a judge's small
// limit and may give no answer, which is fail-closed.
var reasoningFamilies = map[models.Vendor]struct {
	families []string
	// prefix: a model matches when it starts with the family name.
	prefix bool
}{
	models.OPENAI:   {families: []string{"o1", "o3", "o4", "gpt-5"}},
	models.GOOGLEAI: {families: []string{"gemini-2.5", "gemini-3"}, prefix: true},
	models.VERTEX:   {families: []string{"gemini-2.5", "gemini-3"}, prefix: true},
	models.ANTHROPIC: {families: []string{
		"claude-sonnet-5", "claude-opus-5", "claude-haiku-5-5", "claude-fable", "claude-mythos",
	}},
}

// ReasoningModel reports whether model, of vendor, reasons by default with
// its reasoning counted against the output limit (reasoningFamilies). The
// guardrail judge and the Semantic Router's LLM judge give such a model a
// larger output limit, or it can spend it all before answering.
func ReasoningModel(vendor models.Vendor, model string) bool {
	m := strings.ToLower(strings.TrimSpace(model))
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:] // "models/gemini-2.5-flash"
	}
	if vendor == models.ANTHROPIC {
		m = anthropic.NormalizeModelID(m) // "us.anthropic.claude-sonnet-5-5-v1:0"
	}
	entry := reasoningFamilies[vendor]
	for _, family := range entry.families {
		switch {
		case entry.prefix && strings.HasPrefix(m, family):
			return true
		case m == family || strings.HasPrefix(m, family+"-") || strings.HasPrefix(m, family+"."):
			return true
		}
	}
	return false
}
