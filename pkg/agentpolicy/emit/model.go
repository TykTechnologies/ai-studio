package emit

import (
	"fmt"
	"regexp"
	"strings"
)

// Vendors of models, as ModelVendor names them.
const (
	VendorAnthropic = "Anthropic"
	VendorOpenAI    = "OpenAI"
)

var (
	// The short names are Claude Code's own.
	anthropicModel = regexp.MustCompile(`^((ft:)?claude([-.@]|$)|(opus|sonnet|haiku|fable|opusplan)(\[1m\])?$)`)
	// gpt-oss is an open model, which any vendor can serve.
	openAIModel = regexp.MustCompile(`^(ft:)?(gpt-|chatgpt-|codex-|o[1-9](-|$))`)
	openModel   = regexp.MustCompile(`^gpt-oss`)
	// Amazon Bedrock's names start with a region, if any, and the vendor.
	bedrockAnthropic = regexp.MustCompile(`^([a-z-]+\.)?anthropic\.`)
)

// ModelVendor says by its name whose model it is, "" if the name does not
// tell: a custom name, or a model of another vendor.
func ModelVendor(model string) string {
	m := strings.ToLower(model)
	m = m[strings.LastIndex(m, "/")+1:] // openai/gpt-…, or a Bedrock ARN
	switch m = bedrockAnthropic.ReplaceAllString(m, ""); {
	case anthropicModel.MatchString(m):
		return VendorAnthropic
	case openAIModel.MatchString(m) && !openModel.MatchString(m):
		return VendorOpenAI
	}
	return ""
}

const defaultModel Field = "models.default"

// DefaultModel says whether to write the policy's default model for agent,
// whose wire format is for the models of vendor. It is left out if it is the
// other vendor's. If the name does not tell, there is a warning.
func (o *Output) DefaultModel(model, agent, vendor string) bool {
	switch ModelVendor(model) {
	case vendor:
		return true
	case "":
		o.Warn(WarnRequires, defaultModel, fmt.Sprintf("%s can only use %q if the gateway offers a model of this name in the %s format. AI Studio cannot tell that from the name.", agent, model, vendor))
		return true
	}
	o.Partial(defaultModel, fmt.Sprintf("It is left out, because %q is not a model for %s, which starts with its own default instead. To set one for each agent, use a separate policy for each.", model, agent))
	return false
}
