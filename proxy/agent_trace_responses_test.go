package proxy

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const responsesAnswer = `{"id":"resp_1","object":"response","status":"completed","model":"gpt-4o",` +
	`"output":[{"type":"function_call","id":"fc_1","call_id":"call_1","name":"exec","arguments":"{}"}],` +
	`"usage":{"input_tokens":11,"output_tokens":7,"total_tokens":18}}`

// A Responses call is captured in its own format whether or not it is
// streamed: Codex and other clients of a streamed one send each tool result as
// an input item, which the chat format does not know.
func TestAgentTraceLLM_ResponsesToolResults(t *testing.T) {
	for _, mode := range []string{"rest", "stream", "call"} {
		for _, typ := range []string{"custom_tool_call", "function_call"} {
			t.Run(mode+"/"+typ, func(t *testing.T) {
				sink := withCapture(t)
				h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
					if mode == "rest" {
						w.Header().Set("Content-Type", "application/json")
						fmt.Fprint(w, responsesAnswer)
						return
					}
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprintf(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":%s}\n\n", responsesAnswer)
				}, serveOpenAIText("never"), nil)
				resp, body := h.post("/llm/"+mode+"/primary/v1/responses", fmt.Sprintf(
					`{"model":"gpt-4o","stream":%t,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"x"}]},`+
						`{"type":"%[2]s","call_id":"call_0","name":"exec","input":"ls","arguments":"{}"},`+
						`{"type":"%[2]s_output","call_id":"call_0","output":"ok"}]}`, mode != "rest", typ))
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))

				ev := waitLLMEvent(t, sink)
				require.Len(t, ev.Extracts.ToolResults, 1, "the request's trailing tool result")
				assert.Equal(t, "call_0", ev.Extracts.ToolResults[0].ID)
				// The gateway signs the ID it hands out, hence the prefix.
				assert.True(t, strings.HasPrefix(ev.Extracts.ResponseID, "resp_1"), ev.Extracts.ResponseID)

				var rec models.LLMChatRecord
				require.Eventually(t, func() bool { return h.db.Where("app_id = ?", h.app.ID).First(&rec).Error == nil }, 5*time.Second, 20*time.Millisecond)
				assert.Equal(t, 11, rec.PromptTokens)
				assert.Equal(t, 7, rec.ResponseTokens)
			})
		}
	}
}

// The dialect usage is read in is openai_responses for a streamed Responses
// call: a background one without usage is left to the native reconciler, not
// estimated here as a call in any other dialect is.
func TestStreamedResponsesUsageDialect(t *testing.T) {
	for path, estimated := range map[string]bool{"responses": false, "chat/completions": true} {
		for _, mode := range []string{"stream", "call"} {
			t.Run(mode+"/"+path, func(t *testing.T) {
				h := newFailoverHarness(t, func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					if path == "responses" {
						fmt.Fprint(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"object\":\"response\",\"status\":\"completed\",\"model\":\"gpt-4o\",\"output\":[]}}\n\n")
						return
					}
					fmt.Fprint(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"model\":\"gpt-4o\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hello\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
				}, serveOpenAIText("never"), nil)
				resp, body := h.post("/llm/"+mode+"/primary/v1/"+path,
					`{"model":"gpt-4o","stream":true,"background":true,"input":"hello there","messages":[{"role":"user","content":"hello there"}]}`)
				require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
				records, logs := h.usage()
				require.Len(t, logs, 1)
				tokens := 0
				for _, r := range records {
					tokens += r.PromptTokens + r.ResponseTokens
				}
				if estimated {
					assert.Positive(t, tokens)
				} else {
					assert.Zero(t, tokens, "left to the reconciler")
				}
			})
		}
	}
}

// A stream whose caller names no dialect is still read as a stream.
func TestCaptureLLM_StreamWithoutDialect(t *testing.T) {
	withCapture(t)
	ctx, rec := agenttrace.Begin(context.Background())
	r := httptest.NewRequest(http.MethodPost, "/llm/stream/primary/v1/responses", nil).WithContext(ctx)
	captureLLM(r, &models.LLM{Vendor: models.OPENAI}, &models.App{ID: 1}, http.StatusOK, nil,
		[]byte(`{"input":[{"type":"function_call_output","call_id":"call_0","output":"ok"}]}`),
		[]byte("data: {\"type\":\"response.completed\",\"response\":"+responsesAnswer+"}\n\n"), true, "")
	rec.Update(func(ev *agenttrace.Event) {
		assert.Equal(t, "resp_1", ev.Extracts.ResponseID)
		assert.Len(t, ev.Extracts.ToolResults, 1)
	})
}
