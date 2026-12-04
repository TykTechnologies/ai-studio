package proxy

import (
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms/anthropic"
)

// samplingFor returns temperature and top_p as the gateway sends them to
// model: both nil when model is a Claude model that rejects sampling
// parameters (any value is a vendor 400), else unchanged. It covers the paths
// that build the vendor request themselves (the Bedrock Converse
// translations); requests the langchaingo Anthropic driver sends are covered
// there, and native passthrough bodies are sent as written. Bedrock IDs such
// as "us.anthropic.claude-sonnet-5-5-v1:0" are recognized (TAS-76).
func samplingFor(model string, temperature, topP *float64) (*float64, *float64) {
	if anthropic.ModelCapabilities(model).NoSampling {
		return nil, nil
	}
	return temperature, topP
}
