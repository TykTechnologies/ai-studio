package emit_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

func TestModelVendor(t *testing.T) {
	for vendor, names := range map[string][]string{
		emit.VendorAnthropic: {
			"claude-haiku-5-5", "Claude-Opus-5-6", "claude-opus-5-6[1m]", "claude-opus-4@20250514", "opus", "sonnet[1m]", "haiku", "opusplan",
			"anthropic.claude-opus-5-6-v1:0", "us.anthropic.claude-haiku-5-5-v1:0", "anthropic/claude-opus-5-6",
			"arn:aws:bedrock:us-east-1::foundation-model/anthropic.claude-opus-5-6-v1:0",
		},
		emit.VendorOpenAI: {"gpt-5.6-luna", "GPT-4o", "openai/gpt-6-sol", "chatgpt-4o-latest", "codex-mini-latest", "o3", "o4-mini", "ft:gpt-4o:acme::1"},
		"": {
			"", "company-default", "our-claude", "claudette", "opus-magnum", "gpt", "gpt-oss-120b", "openai.gpt-oss-120b-1:0", "olmo-2", "o365",
			"gemini-3-pro", "amazon.nova-pro-v1:0", "arn:aws:bedrock:us-east-1:1:application-inference-profile/abc",
		},
	} {
		for _, name := range names {
			assert.Equal(t, vendor, emit.ModelVendor(name), name)
		}
	}
}
