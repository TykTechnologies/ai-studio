package openaiVendor

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// OpenAI's 12 hour cache writes (cache_write_tokens_details.ttl_12h_tokens)
// are the long part of the cache writes on every route that reports usage, at
// list price and at a service tier; the 30 minute ones are not.
func TestCacheWrites12h(t *testing.T) {
	const details = `{"cached_tokens":4000,"cache_write_tokens":7000,"cache_write_tokens_details":{"ttl_30m_tokens":3000,"ttl_12h_tokens":4000}}`
	input := `"usage":{"input_tokens":12000,"output_tokens":9,"input_tokens_details":` + details + `}`
	prompt := `"usage":{"prompt_tokens":12000,"completion_tokens":9,"prompt_tokens_details":` + details + `}`
	response := func(tier string) string {
		return `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6","service_tier":"` + tier + `","output":[],` + input + `}`
	}
	v, llm, app := &OpenAI{}, &models.LLM{Vendor: models.OPENAI}, &models.App{}
	buffered := func(path, body string) models.ITokenResponse {
		_, _, r, err := v.AnalyzeResponse(llm, app, 200, []byte(body), httptest.NewRequest("POST", path, nil))
		require.NoError(t, err)
		return r
	}
	streamed := func(path, event string) models.ITokenResponse {
		_, _, r, err := v.AnalyzeStreamingResponse(llm, app, 200, []byte("data: "+event+"\n\n"), httptest.NewRequest("POST", path, nil), nil)
		require.NoError(t, err)
		return r
	}
	batched := func(body string) models.ITokenResponse {
		view, err := viewBatchLine([]byte(`{"custom_id":"a","response":{"status_code":200,"body":` + body + `}}`))
		require.NoError(t, err)
		return view.Usage
	}
	background, billed, err := responseObjectUsage([]byte(response("default")))
	require.NoError(t, err)
	require.True(t, billed)

	const responsesPath, chatPath = "/v1/responses", "/v1/chat/completions"
	for name, r := range map[string]models.ITokenResponse{
		"responses":                 buffered(responsesPath, response("default")),
		"responses, flex":           buffered(responsesPath, response("flex")),
		"responses, streamed":       streamed(responsesPath, `{"type":"response.completed","response":`+response("default")+`}`),
		"responses, compact":        buffered(responsesPath+"/compact", response("default")),
		"responses, background":     background,
		"chat completions":          buffered(chatPath, `{"model":"gpt-6",`+prompt+`}`),
		"chat completions, flex":    buffered(chatPath, `{"model":"gpt-6","service_tier":"flex",`+prompt+`}`),
		"chat completions, stream":  streamed(chatPath, `{"model":"gpt-6","choices":[],`+prompt+`}`),
		"chat, streamed at a tier":  streamed(chatPath, `{"model":"gpt-6","service_tier":"flex","choices":[],`+prompt+`}`),
		"another endpoint":          buffered("/v1/completions", `{"model":"gpt-6",`+prompt+`}`),
		"batch of responses":        batched(response("default")),
		"batch of chat completions": batched(`{"model":"gpt-6",` + prompt + `}`),
	} {
		t.Run(name, func(t *testing.T) {
			require.NotNil(t, r)
			assert.Equal(t, 12000, r.GetPromptTokens())
			assert.Equal(t, 4000, r.GetCacheReadPromptTokens())
			assert.Equal(t, 7000, r.GetCacheWritePromptTokens())
			assert.Equal(t, 4000, models.CacheWrite1hPromptTokens(r))
		})
	}
	// Without a readable split, all writes are 30 minute writes.
	for _, split := range []string{``, `,"cache_write_tokens_details":null`, `,"cache_write_tokens_details":"none"`} {
		r := buffered(responsesPath, `{"model":"gpt-6","usage":{"input_tokens":9,"output_tokens":1,"input_tokens_details":{"cached_tokens":0,"cache_write_tokens":7`+split+`}}}`)
		assert.Equal(t, 7, r.GetCacheWritePromptTokens(), split)
		assert.Zero(t, models.CacheWrite1hPromptTokens(r), split)
	}
}
