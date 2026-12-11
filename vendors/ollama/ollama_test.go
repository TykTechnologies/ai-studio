package ollamaVendor

import (
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-93 QA round 2: native Ollama answers report their usage as
// prompt_eval_count and eval_count, which are charged as sent.
func TestAnalyze_NativeUsage(t *testing.T) {
	v := &Ollama{}
	req, _ := http.NewRequest("POST", "/api/chat", nil)

	t.Run("non-stream chat", func(t *testing.T) {
		body := `{"model":"llama3","created_at":"2026-12-11T10:00:00Z","message":{"role":"assistant","content":"Hi"},"done":true,"prompt_eval_count":26,"eval_count":9}`
		_, _, resp, err := v.AnalyzeResponse(&models.LLM{}, &models.App{}, 200, []byte(body), req)
		require.NoError(t, err)
		assert.Equal(t, 26, resp.GetPromptTokens())
		assert.Equal(t, 9, resp.GetResponseTokens())
		assert.Equal(t, "llama3", resp.GetModel())
	})
	t.Run("non-stream generate, indented", func(t *testing.T) {
		body := "{\n  \"model\": \"llama3\",\n  \"response\": \"Hi\",\n  \"done\": true,\n  \"prompt_eval_count\": 12,\n  \"eval_count\": 4\n}"
		_, _, resp, err := v.AnalyzeResponse(&models.LLM{}, &models.App{}, 200, []byte(body), req)
		require.NoError(t, err)
		assert.Equal(t, 12, resp.GetPromptTokens())
		assert.Equal(t, 4, resp.GetResponseTokens())
	})
	t.Run("stream: the done chunk carries the usage", func(t *testing.T) {
		stream := `{"model":"llama3","message":{"role":"assistant","content":"Once"},"done":false}
{"model":"llama3","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"f","arguments":{}}}]},"done":false}
{"model":"llama3","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":31,"eval_count":17}
`
		_, _, resp, err := v.AnalyzeStreamingResponse(&models.LLM{}, &models.App{}, 200, []byte(stream), req, nil)
		require.NoError(t, err)
		assert.Equal(t, 31, resp.GetPromptTokens())
		assert.Equal(t, 17, resp.GetResponseTokens())
		assert.Equal(t, 1, resp.GetToolCount())
	})
	t.Run("stream cut before done reports no counts", func(t *testing.T) {
		stream := "{\"model\":\"llama3\",\"message\":{\"content\":\"Once\"},\"done\":false}\n"
		_, _, resp, err := v.AnalyzeStreamingResponse(&models.LLM{}, &models.App{}, 200, []byte(stream), req, nil)
		require.NoError(t, err)
		assert.Zero(t, resp.GetPromptTokens())
		assert.Zero(t, resp.GetResponseTokens())
	})
	t.Run("OpenAI-compatible answers still go to the OpenAI parser", func(t *testing.T) {
		req, _ := http.NewRequest("POST", "/v1/chat/completions", nil)
		body := `{"id":"c1","object":"chat.completion","model":"llama3","choices":[{"index":0,"message":{"role":"assistant","content":"Hi"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":2,"total_tokens":9}}`
		_, _, resp, err := v.AnalyzeResponse(&models.LLM{}, &models.App{}, 200, []byte(body), req)
		require.NoError(t, err)
		assert.Equal(t, 7, resp.GetPromptTokens())
		assert.Equal(t, 2, resp.GetResponseTokens())
		stream := "data: {\"model\":\"llama3\",\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2,\"total_tokens\":9}}\n\ndata: [DONE]\n\n"
		_, _, resp, err = v.AnalyzeStreamingResponse(&models.LLM{}, &models.App{}, 200, []byte(stream), req, nil)
		require.NoError(t, err)
		assert.Equal(t, 7, resp.GetPromptTokens())
		assert.Equal(t, 2, resp.GetResponseTokens())
	})
}
