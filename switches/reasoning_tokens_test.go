package switches

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Every vendor that reports how much of the completion was reasoning has it
// read, from a whole reply and from a stream; the response tokens stay as
// they were. A vendor that does not say is not reported as 0.
func TestReasoningTokens(t *testing.T) {
	sse := func(events ...string) string { return "data: " + strings.Join(events, "\n\ndata: ") + "\n\n" }
	const (
		none     = -1
		chat     = "/v1/chat/completions"
		resps    = "/v1/responses"
		messages = "/v1/messages"
		gemini   = "/v1beta/models/gemini-3-pro:generateContent"
		vertex   = "/v1/projects/p/locations/l/publishers/google/models/gemini-3-pro:generateContent"

		chatUsage   = `"usage":{"prompt_tokens":10,"completion_tokens":50,"total_tokens":60,"completion_tokens_details":{"reasoning_tokens":30}}`
		chatPlain   = `"usage":{"prompt_tokens":10,"completion_tokens":50,"total_tokens":60}`
		respObject  = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-6","output":[],"usage":{"input_tokens":10,"output_tokens":50,"output_tokens_details":{"reasoning_tokens":30}}}`
		geminiUsage = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":20,"thoughtsTokenCount":30},"modelVersion":"gemini-3-pro"}`
		geminiPlain = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":50},"modelVersion":"gemini-3-pro"}`
	)
	// A breakdown of another shape costs the detail, never the usage.
	oddChat := func(details string) string {
		return `{"model":"o5","choices":[],"usage":{"prompt_tokens":10,"completion_tokens":50,"total_tokens":60,"completion_tokens_details":` + details + `}}`
	}
	start := `{"type":"message_start","message":{"model":"claude-opus-5-6","usage":{"input_tokens":10,"output_tokens":1}}}`
	for name, tc := range map[string]struct {
		vendor models.Vendor
		path   string
		body   string
		stream bool
		want   int
	}{
		"openai chat":              {models.OPENAI, chat, `{"model":"o5","choices":[],` + chatUsage + `}`, false, 30},
		"openai chat, tier":        {models.OPENAI, chat, `{"model":"o5","choices":[],"service_tier":"flex",` + chatUsage + `}`, false, 30},
		"openai chat, none":        {models.OPENAI, chat, `{"model":"gpt-4o","choices":[],` + chatPlain + `}`, false, none},
		"openai chat stream":       {models.OPENAI, chat, sse(`{"model":"o5","choices":[],`+chatUsage+`}`, `[DONE]`), true, 30},
		"openai chat stream, tier": {models.OPENAI, chat, sse(`{"model":"o5","choices":[],"service_tier":"priority",`+chatUsage+`}`, `[DONE]`), true, 30},
		"openai chat stream, none": {models.OPENAI, chat, sse(`{"model":"gpt-4o","choices":[],`+chatPlain+`}`, `[DONE]`), true, none},
		"openai responses":         {models.OPENAI, resps, respObject, false, 30},
		"openai responses stream":  {models.OPENAI, resps, sse(`{"type":"response.completed","response":` + respObject + `}`), true, 30},
		"anthropic": {models.ANTHROPIC, messages,
			`{"model":"claude-opus-5-6","content":[],"usage":{"input_tokens":10,"output_tokens":50,"output_tokens_details":{"thinking_tokens":30}}}`, false, 30},
		"anthropic, none": {models.ANTHROPIC, messages,
			`{"model":"claude-opus-5-6","content":[],"usage":{"input_tokens":10,"output_tokens":50}}`, false, none},
		"anthropic stream": {models.ANTHROPIC, messages, sse(start,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":50,"output_tokens_details":{"thinking_tokens":30}}}`), true, 30},
		"anthropic stream, none": {models.ANTHROPIC, messages, sse(start,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":50}}`), true, none},
		"openai chat, odd details":        {models.OPENAI, chat, oddChat(`[]`), false, none},
		"openai chat, odd count":          {models.OPENAI, chat, oddChat(`{"reasoning_tokens":"30"}`), false, none},
		"openai chat, null details":       {models.OPENAI, chat, oddChat(`null`), false, none},
		"openai chat stream, odd details": {models.OPENAI, chat, sse(oddChat(`"x"`), `[DONE]`), true, none},
		"openai responses, odd details": {models.OPENAI, resps,
			`{"id":"resp_1","object":"response","status":"completed","model":"gpt-6","output":[],"usage":{"input_tokens":10,"output_tokens":50,"output_tokens_details":[]}}`, false, none},
		"anthropic, odd details": {models.ANTHROPIC, messages,
			`{"model":"claude-opus-5-6","content":[],"usage":{"input_tokens":10,"output_tokens":50,"output_tokens_details":[]}}`, false, none},
		"anthropic stream, odd details": {models.ANTHROPIC, messages, sse(start,
			`{"type":"message_delta","delta":{},"usage":{"output_tokens":50,"output_tokens_details":"x"}}`), true, none},
		"gemini":              {models.GOOGLEAI, gemini, geminiUsage, false, 30},
		"gemini, none":        {models.GOOGLEAI, gemini, geminiPlain, false, none},
		"gemini stream":       {models.GOOGLEAI, gemini, sse(geminiUsage), true, 30},
		"gemini stream, none": {models.GOOGLEAI, gemini, sse(geminiPlain), true, none},
		"vertex":              {models.VERTEX, vertex, geminiUsage, false, 30},
		"vertex stream":       {models.VERTEX, vertex, sse(geminiUsage), true, 30},
	} {
		t.Run(name, func(t *testing.T) {
			llm, app, r := &models.LLM{Vendor: tc.vendor}, &models.App{}, httptest.NewRequest("POST", tc.path, nil)
			analyze := func() (*models.LLM, *models.App, models.ITokenResponse, error) {
				if tc.stream {
					return AnalyzeStreamingResponse(llm, app, 200, []byte(tc.body), r, nil)
				}
				return AnalyzeResponse(llm, app, 200, []byte(tc.body), r)
			}
			_, _, resp, err := analyze()
			require.NoError(t, err)
			require.NotNil(t, resp)
			assert.Equal(t, 50, resp.GetResponseTokens())
			got := models.ReasoningTokens(resp)
			if tc.want == none {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, tc.want, *got)
		})
	}
}
