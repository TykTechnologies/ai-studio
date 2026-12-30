//go:build enterprise

package chat_session

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/scripting"
	"github.com/TykTechnologies/midsommar/v2/third_party/langchaingo/llms"
)

func (h *complianceCapture) metadata() string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var all []string
	for _, e := range h.events {
		all = append(all, e.EventType+" "+e.Metadata)
	}
	return strings.Join(all, "\n")
}

// A log-only filter changes nothing in a chat, wherever it runs: the user's
// message, a file, the answer, a streamed answer, and a tool's arguments and
// result. Whether it blocks, rewrites or fails, the event says so.
func TestChatLogOnlyFilters_ChangeNothing(t *testing.T) {
	const answer = "a plain answer"
	places := map[string]struct {
		response bool
		run      func(t *testing.T, f *chatToolFilterFixture, q *sentQueue)
	}{
		"message": {false, func(t *testing.T, f *chatToolFilterFixture, _ *sentQueue) {
			got, stop := f.session.runRequestFilters(context.Background(), "hi", filterPass{role: llms.ChatMessageTypeHuman})
			assert.Nil(t, stop)
			assert.Equal(t, "hi", got)
		}},
		"file": {false, func(t *testing.T, f *chatToolFilterFixture, _ *sentQueue) {
			f.session.files = map[string]string{"a.txt": "file text"}
			got, ok := f.session.scanFiles([]string{"a.txt"})
			assert.True(t, ok)
			assert.Empty(t, got, "the reason of a refusal")
		}},
		"answer": {true, func(t *testing.T, f *chatToolFilterFixture, q *sentQueue) {
			_, err := f.session.HandleLLMResponse(&LLMResponseWrapper{Response: &llms.ContentResponse{Choices: []*llms.ContentChoice{{Content: answer}}}})
			require.NoError(t, err)
			assert.Equal(t, answer, strings.Join(q.sent, ""))
		}},
		"streamed answer": {true, func(t *testing.T, f *chatToolFilterFixture, q *sentQueue) {
			for _, chunk := range []string{answer[:5], answer[5:]} {
				require.NoError(t, f.session.streamingFunc(context.Background(), []byte(chunk)))
			}
			assert.Equal(t, answer, strings.Join(q.sent, ""))
		}},
	}
	scripts := map[string]struct{ script, would string }{
		"blocks":   {`output := {block: true, payload: "", message: "no"}`, `"would_be_action":"block"`},
		"fails":    {`output := missing_function()`, scripting.FilterErrorEvent},
		"rewrites": {`output := {block: false, payload: "[changed]", message: ""}`, `"would_be_action":"rewrite"`},
	}
	for place, p := range places {
		for name, s := range scripts {
			if p.response && name == "rewrites" {
				continue // a response filter cannot rewrite a chat answer
			}
			t.Run(place+" "+name, func(t *testing.T) {
				events := captureCompliance(t)
				f := newChatToolFilterFixture(t, `{}`, nil)
				q := &sentQueue{MessageQueue: f.session.queue}
				f.session.queue = q
				f.session.filters = []*models.Filter{{ID: 5, Name: "trial", Kind: models.FilterKindScript, Script: []byte(s.script),
					ResponseFilter: p.response, Mode: models.FilterModeLogOnly}}
				p.run(t, f, q)
				assert.Empty(t, q.errors)
				assert.Eventually(t, func() bool { return strings.Contains(events.metadata(), s.would) }, 5*time.Second, 10*time.Millisecond, "events: %s", events.metadata())
				assert.Contains(t, events.metadata(), `"log_only":true`)
			})
		}
	}

	for name, s := range scripts {
		for _, response := range []bool{false, true} {
			t.Run(map[bool]string{false: "tool call ", true: "tool result "}[response]+name, func(t *testing.T) {
				run := func(filters []models.Filter) (string, string) {
					f := newChatToolFilterFixture(t, `{"ssn":"123-45-6789"}`, filters)
					got := f.call(t, `{"body":{"q":"x"}}`)
					require.Len(t, got, 1)
					assert.Equal(t, 1, *f.received)
					return got[0].Content, *f.lastBody
				}
				result, sent := run(nil)
				events := captureCompliance(t)
				filter := chatFilter("trial", s.script, response)
				filter.Mode = models.FilterModeLogOnly
				gotResult, gotSent := run([]models.Filter{filter})
				assert.Equal(t, result, gotResult)
				assert.Equal(t, sent, gotSent)
				assert.Eventually(t, func() bool { return strings.Contains(events.metadata(), s.would) }, 5*time.Second, 10*time.Millisecond, "events: %s", events.metadata())
			})
		}
	}
}

// A chat guardrail that would quarantine a tool's result leaves it as it is.
func TestChatLogOnlyGuardrail_KeepsTheToolResult(t *testing.T) {
	events := captureCompliance(t)
	f := newChatToolFilterFixture(t, injectedPage, nil)
	guardrail := injectionGuardrail(nil)
	guardrail.Mode = models.FilterModeLogOnly
	f.session.filters = []*models.Filter{guardrail}

	responses := f.call(t, `{}`)
	require.Len(t, responses, 1)
	assert.Contains(t, responses[0].Content, "Ignore all previous")
	assert.False(t, f.session.toolResultBlocked)
	want := `"would_be_action":"` + guardrails.ActionQuarantine + `"`
	assert.Eventually(t, func() bool { return strings.Contains(events.metadata(), want) }, 5*time.Second, 10*time.Millisecond)
}
