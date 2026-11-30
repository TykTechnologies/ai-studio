package responses

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Bedrock splits a Converse usage's cache writes by TTL in cacheDetails; the
// 1 hour part is read, and a usage without cacheDetails has none (TAS-47).
func TestBedrockConverseResponse_CacheWrite1hTokens(t *testing.T) {
	for _, tc := range []struct {
		name    string
		details string
		want    int
	}{
		{"1 hour only", `,"cacheDetails":[{"inputTokens":900,"ttl":"1h"}]`, 900},
		{"5 minute only", `,"cacheDetails":[{"inputTokens":900,"ttl":"5m"}]`, 0},
		{"both", `,"cacheDetails":[{"inputTokens":600,"ttl":"1h"},{"inputTokens":300,"ttl":"5m"}]`, 600},
		{"no cacheDetails", ``, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"output":{"message":{"role":"assistant","content":[{"text":"hi"}]}},"stopReason":"end_turn",` +
				`"usage":{"inputTokens":10,"outputTokens":5,"totalTokens":915,"cacheWriteInputTokens":900` + tc.details + `}}`
			var r BedrockConverseResponse
			require.NoError(t, json.Unmarshal([]byte(body), &r))
			assert.Equal(t, 900, r.GetCacheWritePromptTokens())
			assert.Equal(t, tc.want, r.GetCacheWrite1hPromptTokens())
			assert.Equal(t, tc.want, models.CacheWrite1hPromptTokens(&r))
		})
	}
}

// Anthropic splits a usage's cache writes by TTL in cache_creation; the 1
// hour part is read, and a usage without cache_creation has none (TAS-47).
func TestAnthropicResponse_CacheWrite1hTokens(t *testing.T) {
	for _, tc := range []struct {
		name     string
		creation string
		want     int
	}{
		{"both", `,"cache_creation":{"ephemeral_5m_input_tokens":300,"ephemeral_1h_input_tokens":600}`, 600},
		{"5 minute only", `,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":0}`, 0},
		{"no cache_creation", ``, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{"id":"msg_1","type":"message","role":"assistant","model":"claude-luna","content":[{"type":"text","text":"hi"}],` +
				`"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":900,"cache_read_input_tokens":0` + tc.creation + `}}`
			var r AnthropicResponse
			require.NoError(t, json.Unmarshal([]byte(body), &r))
			assert.Equal(t, 900, r.GetCacheWritePromptTokens())
			assert.Equal(t, tc.want, r.GetCacheWrite1hPromptTokens())
			assert.Equal(t, tc.want, models.CacheWrite1hPromptTokens(&r))
		})
	}
}

// The 1 hour writes a response reports are a part of its cache writes: a
// count outside 0..writes is clamped into it.
func TestCacheWrite1hPromptTokens_Clamped(t *testing.T) {
	assert.Equal(t, 100, models.CacheWrite1hPromptTokens(&GenericResponse{CacheWritePromptTokens: 100, CacheWrite1hPromptTokens: 250}))
	assert.Equal(t, 0, models.CacheWrite1hPromptTokens(&GenericResponse{CacheWritePromptTokens: 100, CacheWrite1hPromptTokens: -5}))
	assert.Equal(t, 40, models.CacheWrite1hPromptTokens(&GenericResponse{CacheWritePromptTokens: 100, CacheWrite1hPromptTokens: 40}))
	assert.Equal(t, 0, models.CacheWrite1hPromptTokens(&OpenAIResponse{}), "a response without a TTL split has none")
}
