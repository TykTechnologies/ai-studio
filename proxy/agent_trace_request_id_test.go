package proxy

import (
	"net/http"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-138: every model call span carries the gateway's request id, the one
// its client was answered with and its proxy logs and usage record have, also
// when no guardrail or filter acted.
func TestAgentTraceRequestID_OnEveryModelCall(t *testing.T) {
	cases := []struct {
		name             string
		primary          http.HandlerFunc
		filter           *models.Filter
		path, body       string
		status, wantLogs int
		noUsage          bool
	}{
		{name: "REST", primary: serveToolCall, path: "/llm/rest/primary/v1/chat/completions", body: toolResultRequest, status: 200, wantLogs: 1},
		{name: "stream", primary: serveStreamedToolCall, path: "/llm/stream/primary/v1/chat/completions", body: `{"stream":true,` + toolResultRequest[1:], status: 200, wantLogs: 1},
		{name: "ai bridge with failover", primary: serveStatus(503), path: "/ai/primary/v1/chat/completions", body: failoverChatBody, status: 200, wantLogs: 2},
		{name: "vendor error", primary: serveStatus(400), path: "/llm/rest/primary/v1/chat/completions", body: toolResultRequest, status: 400, wantLogs: 1, noUsage: true},
		{name: "a filter that acted", primary: serveToolCall, filter: blockingGuardrail("no secrets"), path: "/llm/rest/primary/v1/chat/completions",
			body: `{"model":"gpt-4o","messages":[{"role":"user","content":"my key is SECRET"}]}`, status: 400, wantLogs: 1, noUsage: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := withCapture(t)
			h := newFailoverHarness(t, tc.primary, serveOpenAIText("from the fallback"), func(primary, _ *models.LLM) {
				if tc.filter != nil {
					primary.Filters = []*models.Filter{tc.filter}
				}
			})
			resp, body := h.post(tc.path, tc.body)
			require.Equal(t, tc.status, resp.StatusCode, string(body))
			id := resp.Header.Get(requestid.Header)
			require.True(t, requestid.Valid(id))

			logs := waitForLogs(t, h, tc.wantLogs)
			for _, l := range logs {
				assert.Equal(t, id, l.RequestID, "the proxy log")
			}
			if !tc.noUsage {
				var rec models.LLMChatRecord
				require.Eventually(t, func() bool { return h.db.Where("app_id = ?", h.app.ID).First(&rec).Error == nil }, 5*time.Second, 20*time.Millisecond)
				assert.Equal(t, id, rec.RequestID, "the usage record")
			}
			var evs []*agenttrace.Event
			require.Eventually(t, func() bool { evs = sink.llmEvents(); return len(evs) >= tc.wantLogs }, 5*time.Second, 10*time.Millisecond)
			for _, ev := range evs {
				assert.Equal(t, id, ev.Attributes[agenttrace.AttrRequestID])
			}
		})
	}
}
