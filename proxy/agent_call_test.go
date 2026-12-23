package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
)

func TestAgentCallValuesAreTheModels(t *testing.T) {
	assert.EqualValues(t, models.RequestClassMain, agentident.ClassMain)
	assert.EqualValues(t, models.RequestClassSubagent, agentident.ClassSubagent)
	assert.EqualValues(t, models.RequestClassCompaction, agentident.ClassCompaction)
	assert.EqualValues(t, models.RequestClassAuxiliary, agentident.ClassAuxiliary)
	assert.EqualValues(t, models.AutonomyInteractive, agentident.AutonomyInteractive)
	assert.EqualValues(t, models.AutonomyAutonomous, agentident.AutonomyAutonomous)
	assert.EqualValues(t, models.AutonomyUnknown, agentident.AutonomyUnknown)
}

const (
	callSession = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	callTurn    = "01a29c67-44bb-75b3-8c8a-bf8c0432992f"
)

// A malformed hint header is counted and ignored; the request is served with
// what the other headers say.
func TestAgentCall_OnTheRequest(t *testing.T) {
	metrics.Init()
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	serve := func(turn string) *agentident.Call {
		req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
		req.Header.Set("Authorization", "Bearer "+h.apiKey)
		req.Header.Set("User-Agent", "claude-cli/2.1.355 (external, cli)")
		req.Header.Set("X-Claude-Code-Session-Id", callSession)
		req.Header.Set("X-Claude-Code-Request-Class", "main")
		req.Header.Set("X-Claude-Code-Prompt-Id", turn)
		var got *agentident.Call
		rr := httptest.NewRecorder()
		h.proxy.credValidator.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = agentident.CallFrom(r.Context())
			w.WriteHeader(http.StatusTeapot)
		})).ServeHTTP(rr, req)
		require.Equal(t, http.StatusTeapot, rr.Code, rr.Body.String())
		require.NotNil(t, got)
		return got
	}
	invalid := func() float64 {
		return scrapeMetric(t, "aistudio_agent_headers_invalid_total", "agent_type", "claude_code", "header", "x-claude-code-prompt-id")
	}
	before := invalid()
	assert.Equal(t, callTurn, serve(callTurn).TurnID)
	assert.Equal(t, before, invalid())
	bad := serve("not-a-uuid")
	assert.Empty(t, bad.TurnID)
	assert.Equal(t, agentident.ClassMain, bad.RequestClass)
	assert.Equal(t, before+1, invalid())
}

// The /ai/ loopback's inner hop, which writes the analytics, sees the call of
// the request the agent sent. Its own headers are the SDK's.
func TestAgentCall_CrossesTheLoopback(t *testing.T) {
	want := &agentident.Call{Agent: agentident.Codex, SessionID: callTurn, TurnID: callTurn, SubagentID: callSession, RequestClass: agentident.ClassSubagent, Autonomy: agentident.AutonomyAutonomous}
	id := &AuthIdentity{IdentityContext: authidentity.IdentityContext{AppID: 9}}
	ctx := agentident.WithCall(WithAuthIdentity(context.Background(), id), want)
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil)
	require.True(t, authHandoffHeaders(ctx, r.Header))

	handed := withAgentCallHandoff(r)
	assert.Nil(t, agentident.CallFrom(handed.Context()), "not before authentication is over")
	inner := withAgentCall(handed, agentident.Agent{}, nil)
	assert.Equal(t, want, agentident.CallFrom(inner.Context()))

	stripAuthHandoffHeaders(r.Header)
	assert.Empty(t, r.Header.Get(hdrAuthHandoffAgentCall))
}

// The same over a real /ai/ request, for a Codex sub-agent: both hops have
// the call once authentication is over, and neither's post-auth hook sees it.
func TestAgentCall_AIRoute(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	calls := make(chan *agentident.Call, 4)
	var postAuth atomic.Int32
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{
		PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
			postAuth.Add(1)
			assert.Nil(t, agentident.CallFrom(r.Context()), r.URL.Path)
			return false
		},
		ResolveAgent: func(r *http.Request, _ *AuthIdentity) error {
			calls <- agentident.CallFrom(r.Context())
			return nil
		},
	})
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody,
		"User-Agent", "codex_exec/0.179.0", "Originator", "codex_exec", "Session-Id", callSession, "Thread-Id", callTurn,
		"X-Codex-Turn-Metadata", `{"turn_id":"`+callTurn+`","request_kind":"turn","workspaces":{"/secret":{}}}`)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	assert.EqualValues(t, 2, postAuth.Load())
	require.Len(t, calls, 4, "the agent is resolved before and after post-auth")
	want := &agentident.Call{Agent: agentident.Codex, SessionID: callSession, TurnID: callTurn, SubagentID: callTurn,
		RequestClass: agentident.ClassSubagent, Autonomy: agentident.AutonomyAutonomous}
	for _, hop := range []string{"outer hop", "inner hop"} {
		assert.Nil(t, <-calls, hop+", before post-auth")
		assert.Equal(t, want, <-calls, hop)
	}
}

// Without the loopback's trust, a client cannot hand in a call.
func TestAgentCall_UntrustedHandoffIsIgnored(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	req := httptest.NewRequest(http.MethodPost, "/llm/call/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set(hdrAuthHandoffApp, "1")
	req.Header.Set(hdrAuthHandoffAgentCall, `{"agent":"codex","turn_id":"x"}`)
	served := false
	rr := httptest.NewRecorder()
	h.proxy.credValidator.Middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		assert.Nil(t, agentident.CallFrom(r.Context()))
	})).ServeHTTP(rr, req)
	assert.True(t, served, rr.Body.String())
}
