package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every captured event kind carries who the call was for and the agent
// acting for them, whatever authenticated the request (a token or an auth
// plugin), not only the direct LLM call (midsommar-clean-ddge.61).
func TestAgentTraceAuthIdentity_EveryEventKind(t *testing.T) {
	withAgentTracing(t, true)
	app := &models.App{ID: 70, UserID: 3}
	llm := &models.LLM{Name: "primary", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	llm.ID = 5
	ds := &models.Datasource{Name: "docs"}
	ds.ID = 9
	chat := []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`)
	answer := []byte(`{"choices":[{"message":{"role":"assistant","content":"hello"}}]}`)

	for _, tc := range []struct {
		name    string
		path    string
		kind    agenttrace.Kind
		capture func(p *Proxy, r *http.Request)
	}{
		{"auth-time stamp (all a call refused before its capture has)", "/llm/rest/primary/v1/chat/completions", "",
			func(_ *Proxy, r *http.Request) { captureApp(r.Context(), app) }},
		{"llm_inference, direct", "/llm/rest/primary/v1/chat/completions", agenttrace.KindLLMInference,
			func(_ *Proxy, r *http.Request) { captureLLM(r, llm, app, http.StatusOK, nil, chat, answer, false, "") }},
		{"llm_inference, Bedrock", "/llm/rest/primary/v1/chat/completions", agenttrace.KindLLMInference,
			func(_ *Proxy, r *http.Request) {
				captureBedrock(r, llm, app, "anthropic.claude", chat, nil, nil, newBedrockTrace(r, requestFilterFormatOpenAI))
			}},
		{"llm_inference, router outer call", "/ai/primary/v1/chat/completions", agenttrace.KindLLMInference,
			func(p *Proxy, r *http.Request) {
				p.captureOuterCall(r, llmAttempt{conf: llm, model: "gpt-4o"}, 2, http.StatusOK, chat, answer)
			}},
		{"llm_inference, router outer failure", "/ai/primary/v1/chat/completions", agenttrace.KindLLMInference,
			func(p *Proxy, r *http.Request) {
				p.captureOuterFailure(r, requestFilterFormatOpenAI, llmAttempt{conf: llm, model: "gpt-4o"}, 2, http.StatusBadGateway, chat)
			}},
		{"tool_call, REST", "/tools/weather", agenttrace.KindToolCall,
			func(p *Proxy, r *http.Request) {
				p.captureTool(r.Context(), toolCapture{kind: agenttrace.KindToolCall, toolName: "getWeather", operation: "execute_tool", args: []byte(`{}`), status: http.StatusOK})
			}},
		{"tool_call, MCP", "/tools/weather/mcp", agenttrace.KindToolCall,
			func(p *Proxy, r *http.Request) {
				p.captureTool(r.Context(), toolCapture{kind: agenttrace.KindToolCall, toolName: "getWeather", operation: "tools/call", args: []byte(`{}`)})
			}},
		{"datasource_call", "/datasource/docs/embeddings", agenttrace.KindDatasourceCall,
			func(p *Proxy, r *http.Request) {
				p.captureTool(r.Context(), datasourceCapture(ds, "embeddings", []byte(`{"input":"hi"}`), nil, http.StatusOK))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, rec := agenttrace.Begin(context.Background())
			require.NotNil(t, rec)
			ctx = context.WithValue(ctx, "app", app)
			ctx = authidentity.With(ctx, &authidentity.Identity{
				IdentityContext: authidentity.IdentityContext{
					AppID:   app.ID,
					Subject: &authidentity.Principal{ID: "dana@example.test", Verification: authidentity.VerificationVerified},
					Actor:   &authidentity.Principal{ID: "agent-y", Verification: authidentity.VerificationVerified},
				},
				Method: authidentity.MethodToken,
				Claims: map[string]string{authidentity.ClaimActor: "agent-y"},
			})
			r := httptest.NewRequest(http.MethodPost, tc.path, nil).WithContext(ctx)
			p := &Proxy{}

			tc.capture(p, r)
			p.waitForAnalyzers()

			var got agenttrace.Event
			rec.Update(func(ev *agenttrace.Event) { got = *ev })
			assert.Equal(t, tc.kind, got.Kind)
			assert.Equal(t, app.ID, got.Identity.AppID)
			assert.Equal(t, "dana@example.test", got.Identity.OnBehalfOf)
			assert.Equal(t, "agent-y", got.Identity.ActingAgent)
			require.NotNil(t, got.Identity.Context, "the identity context rides on the event")
			assert.Equal(t, "dana@example.test", got.Identity.Context.Subject.ID)
			assert.Equal(t, app.ID, got.Identity.Context.AppID)
		})
	}
}

// End to end through an auth plugin: the /ai/ bridge's outer logical call
// and the inner hop that answered both carry the plugin's subject and actor.
func TestAgentTraceAuthIdentity_AuthPluginOnAIBridge(t *testing.T) {
	sink := withCapture(t)
	h := newFailoverHarness(t, serveOpenAIText("primary"), serveOpenAIText("never"), nil)
	plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
	plugins.accept["jwt-for-app"] = h.app.ID
	plugins.subject = "alice@example.com" // the fake also returns auth_actor=agent-1
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: plugins.hook})

	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody, "Authorization", "Bearer jwt-for-app")
	require.Equal(t, http.StatusOK, resp.StatusCode, "body: %s", body)

	var evs []*agenttrace.Event
	require.Eventually(t, func() bool { evs = sink.llmEvents(); return len(evs) == 2 }, 5*time.Second, 10*time.Millisecond)
	for _, ev := range evs {
		hop := "inner"
		if ev.AttemptOf.IsZero() {
			hop = "outer"
		}
		assert.Equal(t, "alice@example.com", ev.Identity.OnBehalfOf, hop)
		assert.Equal(t, "agent-1", ev.Identity.ActingAgent, hop)
	}
}
