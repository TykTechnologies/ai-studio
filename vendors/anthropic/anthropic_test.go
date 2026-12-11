package anthropicVendor

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAnalyzeStreamingResponse(t *testing.T) {
	v := &Anthropic{}

	// Simulate a streaming response with message_start containing cache tokens
	streamResponse := `event: message_start
data: {"type":"message_start","message":{"id":"msg_01WJ8k1rmgryTgbA2JWKWQfb","type":"message","role":"assistant","model":"claude-3-sonnet-20240229","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":20,"output_tokens":1,"cache_creation_input_tokens":5,"cache_read_input_tokens":15}}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":null,"stop_sequence":null},"usage":{"output_tokens":10}}
`

	// Create a mock request
	req, _ := http.NewRequest("POST", "/v1/messages", nil)

	// Test the streaming response analysis
	llm := &models.LLM{}
	app := &models.App{}
	llmResult, appResult, tokenResp, err := v.AnalyzeStreamingResponse(llm, app, 200, []byte(streamResponse), req, nil)
	assert.NoError(t, err)
	assert.Equal(t, llm, llmResult)
	assert.Equal(t, app, appResult)

	// Verify that cache tokens are properly tracked
	assert.Equal(t, 20, tokenResp.GetPromptTokens())
	// message_delta's output_tokens is cumulative (it already includes the
	// token message_start reported), so the start value must not be added.
	assert.Equal(t, 10, tokenResp.GetResponseTokens())
	assert.Equal(t, 5, tokenResp.GetCacheWritePromptTokens())
	assert.Equal(t, 15, tokenResp.GetCacheReadPromptTokens())
	assert.Equal(t, "claude-3-sonnet-20240229", tokenResp.GetModel())
}

// message_start's usage.cache_creation splits the cache writes by TTL; the
// 1 hour part is read, and a stream without it has none (TAS-47).
func TestAnalyzeStreamingResponse_CacheWrite1hTokens(t *testing.T) {
	v := &Anthropic{}
	req, _ := http.NewRequest("POST", "/v1/messages", nil)
	for _, tc := range []struct {
		name, creation string
		want           int
	}{
		{"with cache_creation", `,"cache_creation":{"ephemeral_5m_input_tokens":200,"ephemeral_1h_input_tokens":700}`, 700},
		{"without cache_creation", ``, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":1,"cache_creation_input_tokens":900,"cache_read_input_tokens":0` + tc.creation + `}}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":4}}
`
			_, _, tokenResp, err := v.AnalyzeStreamingResponse(&models.LLM{}, &models.App{}, 200, []byte(stream), req, nil)
			require.NoError(t, err)
			assert.Equal(t, 900, tokenResp.GetCacheWritePromptTokens())
			assert.Equal(t, tc.want, models.CacheWrite1hPromptTokens(tokenResp))
		})
	}
}

func TestAnalyzeStreamingResponse_OutputTokens(t *testing.T) {
	v := &Anthropic{}
	req, _ := http.NewRequest("POST", "/v1/messages", nil)
	start := `event: message_start
data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-5","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":8,"output_tokens":3}}}
`

	tests := []struct {
		name   string
		stream string
		want   int
	}{
		{
			name: "several cumulative deltas: the last one is the total",
			stream: start + `
event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":null,"stop_sequence":null},"usage":{"output_tokens":7}}

event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":12}}
`,
			want: 12,
		},
		{
			// message_start's output_tokens is a placeholder: a stream cut
			// before any delta reports no completion, which the proxy then
			// estimates from the streamed text (TAS-93).
			name:   "stream cut before any delta reports no completion",
			stream: start,
			want:   0,
		},
		{
			name: "empty turn at max_tokens",
			stream: start + `
event: message_delta
data: {"type":"message_delta","delta":{"stop_reason":"max_tokens","stop_sequence":null},"usage":{"output_tokens":1}}
`,
			want: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, _, tokenResp, err := v.AnalyzeStreamingResponse(&models.LLM{}, &models.App{}, 200, []byte(tc.stream), req, nil)
			assert.NoError(t, err)
			assert.Equal(t, 8, tokenResp.GetPromptTokens())
			assert.Equal(t, tc.want, tokenResp.GetResponseTokens())
		})
	}
}

func TestAnalyzeResponse(t *testing.T) {
	v := &Anthropic{}

	// Simulate a REST response with cache tokens
	restResponse := `{
		"id": "msg_01WJ8k1rmgryTgbA2JWKWQfb",
		"type": "message",
		"role": "assistant",
		"model": "claude-3-sonnet-20240229",
		"content": [],
		"stop_reason": null,
		"stop_sequence": null,
		"usage": {
			"input_tokens": 4,
			"output_tokens": 356,
			"cache_creation_input_tokens": 0,
			"cache_read_input_tokens": 17476
		}
	}`

	// Create a mock request
	req, _ := http.NewRequest("POST", "/v1/messages", nil)

	// Test the REST response analysis
	llm := &models.LLM{}
	app := &models.App{}
	llmResult, appResult, tokenResp, err := v.AnalyzeResponse(llm, app, 200, []byte(restResponse), req)
	assert.NoError(t, err)
	assert.Equal(t, llm, llmResult)
	assert.Equal(t, app, appResult)

	// Verify that cache tokens are properly tracked
	assert.Equal(t, 4, tokenResp.GetPromptTokens())
	assert.Equal(t, 356, tokenResp.GetResponseTokens())
	assert.Equal(t, 0, tokenResp.GetCacheWritePromptTokens())
	assert.Equal(t, 17476, tokenResp.GetCacheReadPromptTokens())
	assert.Equal(t, "claude-3-sonnet-20240229", tokenResp.GetModel())
}

// AnalyzeResponse parses only Messages calls; batch and count_tokens paths
// share the /v1/messages prefix but carry no message usage, so they return no
// response and no error (the proxy logs them without a chat record). Paths
// outside the Messages API stay an error.
func TestAnalyzeResponse_MessagesPathsOnly(t *testing.T) {
	v := &Anthropic{}
	body := []byte(`{"id":"msg_1","type":"message","model":"claude-x","usage":{"input_tokens":1,"output_tokens":2}}`)
	const (
		usage   = "usage"
		noUsage = "no usage"
		unknown = "unknown"
	)
	for path, want := range map[string]string{
		"/v1/messages":                            usage,
		"/V1/Messages/":                           usage,
		"/llm/rest/slug/v1/messages":              usage,
		"/ai/slug/messages":                       usage,
		"/v1/messages/batches":                    noUsage,
		"/v1/messages/batches/msgbatch_1":         noUsage,
		"/v1/messages/batches/msgbatch_1/results": noUsage,
		"/v1/messages/count_tokens":               noUsage,
		"/llm/call/slug/v1/messages/count_tokens": noUsage,
		"/v1/models":                              unknown,
	} {
		req, _ := http.NewRequest("POST", path, nil)
		_, _, resp, err := v.AnalyzeResponse(&models.LLM{}, &models.App{}, 200, body, req)
		switch want {
		case usage:
			assert.NoError(t, err, path)
			assert.NotNil(t, resp, path)
		case noUsage:
			assert.NoError(t, err, path)
			assert.Nil(t, resp, path)
		default:
			assert.Error(t, err, path)
			assert.Nil(t, resp, path)
		}
	}
}
