package proxy

import (
	"context"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// A response whose text cannot be extracted cannot be screened, so each
// response guardrail's fail mode applies (E-M3): closed (the default) blocks
// and open passes, both with a guardrail.error event. A body that parsed but
// carries no text, and an upstream error answer, are not unreadable.
func TestResponseFilters_UnreadableResponseAppliesFailMode(t *testing.T) {
	guardrail := func(extra map[string]any) *models.Filter {
		f := exfilResponseGuardrail(false)
		for k, v := range extra {
			f.Config[k] = v
		}
		return f
	}
	const unreadable = `{"choices": "not a list"}`
	cases := []struct {
		name      string
		vendor    models.Vendor
		body      string
		status    int
		extra     map[string]any
		wantBlock bool
		wantEvent string // "" for no event
	}{
		{"default closed blocks", models.OPENAI, unreadable, 200, nil, true, "critical"},
		{"closed blocks", models.OPENAI, unreadable, 200, map[string]any{"fail_mode": "closed"}, true, "critical"},
		{"open passes", models.OPENAI, unreadable, 200, map[string]any{"fail_mode": "open"}, false, "warning"},
		{"shadow passes", models.OPENAI, unreadable, 200, map[string]any{"shadow": true}, false, "warning"},
		{"no choices blocks", models.OPENAI, `{"id":"x"}`, 200, nil, true, "critical"},
		{"upstream error is not screened", models.OPENAI, `{"error":{"message":"overloaded"}}`, 529, nil, false, ""},
		{"tool-only Anthropic reply is not unreadable", models.ANTHROPIC,
			`{"content":[{"type":"tool_use","id":"t1","name":"send","input":{}}],"stop_reason":"tool_use"}`, 200, nil, false, ""},
		{"tool-only Google reply is not unreadable", models.GOOGLEAI,
			`{"candidates":[{"content":{"parts":[{"functionCall":{"name":"send","args":{}}}]}}]}`, 200, nil, false, ""},
	}
	for _, tc := range cases {
		for _, buffered := range []bool{false, true} {
			name := tc.name + map[bool]string{false: "/full", true: "/buffered"}[buffered]
			t.Run(name, func(t *testing.T) {
				sink := captureComplianceEvents(t)
				llm := &models.LLM{Vendor: tc.vendor, Filters: []*models.Filter{guardrail(tc.extra)}}
				r := httptest.NewRequest("POST", "/llm/rest/x/v1/chat/completions", nil)
				var blocked bool
				var msg string
				var err error
				if buffered {
					blocked, msg, err = ExecuteBufferedResponseFilters(llm, nil, BufferedResponse{Body: []byte(tc.body)}, tc.status, r)
				} else {
					blocked, msg, err = ExecuteResponseFilters(llm, nil, []byte(tc.body), tc.status, false, false, 0, "", r)
				}
				require.NoError(t, err)
				assert.Equal(t, tc.wantBlock, blocked, "blocked (msg %q)", msg)
				if tc.wantBlock {
					assert.True(t, strings.HasPrefix(msg, guardrails.DefaultResponseBlockMsg), msg)
				}
				var errs []*models.ComplianceEvent
				for _, e := range sink.take() {
					if e.EventType == "guardrail.error" {
						errs = append(errs, e)
					}
				}
				if tc.wantEvent == "" {
					assert.Empty(t, errs)
					return
				}
				require.Len(t, errs, 1)
				assert.Equal(t, tc.wantEvent, errs[0].Severity)
				assert.Contains(t, errs[0].Metadata, `"error_class":"unreadable_response"`)
			})
		}
	}
}

// A response guardrail that returns an error (here its call budget is
// spent) is decided by its fail mode, not passed as a script filter error is.
func TestResponseFilters_GuardrailErrorAppliesFailMode(t *testing.T) {
	for _, tc := range []struct {
		failMode  string
		wantBlock bool
	}{{"", true}, {"closed", true}, {"open", false}} {
		t.Run("fail_mode="+tc.failMode, func(t *testing.T) {
			sink := captureComplianceEvents(t)
			f := exfilResponseGuardrail(false)
			if tc.failMode != "" {
				f.Config["fail_mode"] = tc.failMode
			}
			f.Config["cache"] = false
			ctx := guardrails.WithCallBudget(context.Background(), 1)
			require.NoError(t, guardrails.TakeCall(ctx))
			r := httptest.NewRequest("POST", "/llm/rest/x/v1/chat/completions", nil).WithContext(ctx)
			body := []byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`)
			blocked, msg, err := ExecuteResponseFilters(&models.LLM{Vendor: models.OPENAI, Filters: []*models.Filter{f}}, nil, body, 200, false, false, 0, "", r)
			require.NoError(t, err)
			assert.Equal(t, tc.wantBlock, blocked, "blocked (msg %q)", msg)
			var classes []string
			for _, e := range sink.take() {
				if e.EventType == "guardrail.error" {
					classes = append(classes, e.Metadata)
				}
			}
			require.Len(t, classes, 1)
			assert.Contains(t, classes[0], `"error_class":"evaluation"`)
		})
	}
}

// eventSink collects compliance events for the duration of a test.
type eventSink struct {
	mu     sync.Mutex
	events []*models.ComplianceEvent
}

func (h *eventSink) RecordProxyLog(context.Context, *models.ProxyLog)                {}
func (h *eventSink) RecordChatLogEntry(context.Context, *models.LLMChatLogEntry)     {}
func (h *eventSink) RecordChatRecord(context.Context, *models.LLMChatRecord)         {}
func (h *eventSink) RecordToolCall(context.Context, string, time.Time, int, uint)    {}
func (h *eventSink) RecordChatRecordsBatch(context.Context, []*models.LLMChatRecord) {}
func (h *eventSink) RecordProxyLogsBatch(context.Context, []*models.ProxyLog)        {}
func (h *eventSink) SetAsGlobalHandler()                                             { analytics.SetHandler(h) }
func (h *eventSink) RecordComplianceEvents(_ context.Context, e []*models.ComplianceEvent) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e...)
}

func (h *eventSink) take() []*models.ComplianceEvent {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.events
	h.events = nil
	return out
}

func captureComplianceEvents(t *testing.T) *eventSink {
	t.Helper()
	old := analytics.GetHandler()
	h := &eventSink{}
	analytics.SetHandler(h)
	t.Cleanup(func() { analytics.SetHandler(old) })
	return h
}
