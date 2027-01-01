package proxy

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// goalBody is a request in api with msgs, then a tool call with arg and its
// result.
func goalBody(t *testing.T, list string, stream bool, arg string, msgs ...roleMsg) string {
	t.Helper()
	var items []any
	for _, m := range msgs {
		items = append(items, map[string]any{"role": m.role, "content": m.content})
	}
	args := `{"b":"` + arg + `"}`
	if list == "input" {
		items = append(items,
			map[string]any{"type": "function_call", "call_id": "h1", "name": "send", "arguments": args},
			map[string]any{"type": "function_call_output", "call_id": "h1", "output": "sent"})
	} else {
		items = append(items,
			map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
				map[string]any{"id": "h1", "type": "function", "function": map[string]any{"name": "send", "arguments": args}}}},
			map[string]any{"role": "tool", "tool_call_id": "h1", "content": "sent"})
	}
	b, err := json.Marshal(map[string]any{"model": "gpt-4o", "stream": stream, list: items})
	require.NoError(t, err)
	return string(b)
}

// The goal of a tool call is the user's message on both OpenAI APIs, and a
// developer message is part of the system prompt: for the calls in a
// request and those in its answer, streamed or not.
func TestGuardrailGoal_SameOnBothAPIs(t *testing.T) {
	t.Parallel()
	dev, user := roleMsg{"developer", "rules"}, roleMsg{"user", "book a flight"}
	conversations := []struct {
		name string
		msgs []roleMsg
		want guardrails.SegmentContext
	}{
		{"developer first", []roleMsg{dev, user}, guardrails.SegmentContext{UserGoal: "book a flight", System: "rules"}},
		{"developer last", []roleMsg{user, dev}, guardrails.SegmentContext{UserGoal: "book a flight", System: "rules"}},
		{"system and developer", []roleMsg{{"system", "be brief"}, user, dev}, guardrails.SegmentContext{UserGoal: "book a flight", System: "be brief\n\nrules"}},
		{"no user message", []roleMsg{dev}, guardrails.SegmentContext{System: "rules"}},
	}
	streams := callStreamCases()
	answers := map[string]struct{ buffered, streamed string }{
		"messages": {`{"choices":[{"message":{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"send","arguments":"{\"b\":\"{ARG}\"}"}}]},"finish_reason":"tool_calls"}]}`, streams[0].body},
		"input":    {`{"output":[{"type":"function_call","call_id":"r1","name":"send","arguments":"{\"b\":\"{ARG}\"}"}]}`, streams[2].body},
	}
	for _, api := range roleAPIs {
		for _, stream := range []bool{false, true} {
			mode, contentType, answer := "rest", "application/json", answers[api.list].buffered
			if stream {
				mode, contentType, answer = "stream", "text/event-stream", answers[api.list].streamed
			}
			t.Run(api.name+", "+mode, func(t *testing.T) {
				var arg atomic.Value
				h := newFailoverHarness(t, func(w http.ResponseWriter, r *http.Request) {
					dribble(contentType, strings.ReplaceAll(answer, "{ARG}", arg.Load().(string)))(w, r)
				}, serveOpenAIText("never"), func(primary, _ *models.LLM) { primary.Failover = models.LLMFailover{} })
				for _, includeSystem := range []bool{true, false} {
					onRequest, onResponse := streamCallGuardrail(true), streamCallGuardrail(true)
					onRequest.Name, onRequest.ResponseFilter = "calls of the request", false
					for _, f := range []*models.Filter{onRequest, onResponse} {
						f.Config["tool_calls"] = map[string]any{"scan": true, "include_system": includeSystem}
					}
					h.setFilters(onRequest, onResponse)
					for _, c := range conversations {
						// The recorder is shared with other tests: the arguments
						// tell this request's calls from theirs.
						id := fmt.Sprintf("%s, %s, system %v, %s", api.name, mode, includeSystem, c.name)
						arg.Store("answer: " + id)
						resp, out := h.post("/llm/"+mode+"/primary"+api.path, goalBody(t, api.list, stream, "history: "+id, c.msgs...))
						require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", id, out)
						want := c.want
						if !includeSystem {
							want.System = ""
						}
						for _, call := range []string{"history: " + id, "answer: " + id} {
							seen := 0
							for _, s := range theCallFlagger.calls() {
								if !strings.Contains(s.Text, call) {
									continue
								}
								seen++
								if assert.NotNil(t, s.Context, call) {
									assert.Equal(t, want, *s.Context, call)
								}
							}
							assert.NotZero(t, seen, "%s was not judged", call)
						}
					}
				}
			})
		}
	}
}
