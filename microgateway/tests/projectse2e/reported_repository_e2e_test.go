package projectse2e

import (
	"context"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/microgateway/tests/spancollector"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// TAS-114: the repository that tyk-ai reported to Studio for a session is on the
// spans that the Microgateway exports for the session's calls.
func TestE2E_ReportedRepositoryOnSpans(t *testing.T) {
	const url, revision = "vcs.repository.url.full", "vcs.ref.head.revision"
	collector := spancollector.Start(t)
	s := startStudio(t, studioDB(t))
	require.NoError(t, models.EnsureSignInClients(s.db))
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		time.Sleep(300 * time.Millisecond) // a model takes longer than Studio's answer
		mockllm.WriteChatCompletion(w, body, []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"`+model+`","choices":[{"index":0,`+
			`"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}`))
	}))
	t.Cleanup(upstream.Close)
	llm := &models.LLM{Name: "Repositories", Vendor: models.OPENAI, Active: true, APIEndpoint: upstream.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	dev, colleague := &models.User{Email: "dev-e2e@example.com", Name: "Dev"}, &models.User{Email: "colleague-e2e@example.com", Name: "Colleague"}
	require.NoError(t, s.db.Create(dev).Error)
	require.NoError(t, s.db.Create(colleague).Error)
	const key = "repositories-e2e-key"
	cred := &models.Credential{KeyID: "repositories-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "repositories", UserID: dev.ID, IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)
	token := fmt.Sprintf("%s%064x", coresvc.AccessTokenPrefix, time.Now().UnixNano())
	require.NoError(t, s.db.Create(&models.AccessToken{Token: models.HashOAuthSecret(token), ClientID: models.SignInClientID(models.AgentTypeCodex),
		UserID: dev.ID, Scope: models.SignInScope, ExpiresAt: time.Now().Add(time.Hour), AppID: &app.ID,
		SignInBinding: models.SignInBinding{AgentType: models.AgentTypeCodex}}).Error)
	report := func(user *models.User, session, repository string) {
		require.NoError(t, models.SaveVCSReport(s.db, models.VCSReport{AppID: app.ID, UserID: user.ID, SessionID: session,
			Type: "git", Repository: repository, Revision: "rev-of-" + session}, time.Now()))
	}
	const shop = "https://github.com/acme/shop"
	report(dev, "reported", shop)
	report(dev, "both", shop)
	report(colleague, "colleague's", shop)

	e := startHubEdge(t, "edge-repositories", s.addr)
	s.push(t, e.id)
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))

	calls := 0
	// call makes one and returns its trace.
	call := func(path, key, session string, headers ...string) string {
		t.Helper()
		calls++
		trace := fmt.Sprintf("%032x", calls)
		req, err := http.NewRequest(http.MethodPost, e.baseURL+path+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions",
			strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("User-Agent", "codex_exec/0.179.0")
		req.Header.Set("Originator", "codex_exec")
		req.Header.Set("Traceparent", "00-"+trace+"-00000000000000a1-01")
		req.Header.Set(authidentity.HeaderSessionID, session)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
		return trace
	}
	// repository is what the exported spans of a trace have, the same on each hop.
	repository := func(trace string, hops int) [2]string {
		t.Helper()
		spans := collector.Calls(t, trace, hops)
		first := spancollector.Attributes(spans[0])
		for _, span := range spans[1:] {
			assert.Equal(t, first[url], spancollector.Attributes(span)[url], "each hop has it")
		}
		return [2]string{first[url], first[revision]}
	}
	const direct, bridge = "/llm/rest/", "/ai/"
	none := [2]string{}

	late, lateSince := call(direct, token, "late"), time.Now()
	assert.Equal(t, none, repository(late, 1), "nothing reported yet")
	report(dev, "late", shop)

	assert.Equal(t, [2]string{shop, "rev-of-reported"}, repository(call(direct, token, "reported"), 1), "the session's first call")
	assert.Equal(t, [2]string{shop, "rev-of-reported"}, repository(call(direct, token, "reported"), 1), "its second one")
	assert.Equal(t, [2]string{shop, "rev-of-reported"}, repository(call(bridge, token, "reported"), 2), "with an inner hop")
	assert.Equal(t, [2]string{"https://github.com/acme/site", "h1"}, repository(call(direct, token, "both",
		"X-Tyk-Vcs-Repository", "https://github.com/acme/site", "X-Tyk-Vcs-Revision", "h1"), 1), "the call's own headers win")
	assert.Equal(t, none, repository(call(direct, token, "unknown"), 1), "nothing reported")
	assert.Equal(t, none, repository(call(direct, token, "colleague's"), 1), "another user's report")
	assert.Equal(t, none, repository(call(direct, key, "reported"), 1), "an App key has no signed-in user")

	// With Studio's export of agent traces on, the Microgateway leaves its own span
	// out. AGENT_TRACING_KEEP_LIVE_SPAN=true keeps it, with the repository and a link
	// to the span that Studio exports for the same call.
	t.Run("agent trace export", func(t *testing.T) {
		agenttrace.SetEnabled(true)
		agenttrace.SetExportActive(true)
		defer func() {
			agenttrace.SetEnabled(false)
			agenttrace.SetExportActive(false)
			agenttrace.SetKeepLiveSpan(false)
		}()
		left := call(direct, token, "reported")
		agenttrace.SetKeepLiveSpan(true)
		kept := call(direct, token, "reported")
		assert.Equal(t, [2]string{shop, "rev-of-reported"}, repository(kept, 1))
		span := collector.Calls(t, kept, 1)[0]
		require.Len(t, span.Links, 1)
		assert.Equal(t, kept, hex.EncodeToString(span.Links[0].TraceId), "in the same trace")
		assert.NotEqual(t, span.SpanId, span.Links[0].SpanId)
		for _, s := range collector.Trace(left) {
			assert.NotEqual(t, tracepb.Span_SPAN_KIND_SERVER, s.Kind, "no span of the call")
		}
	})

	// A report that comes after the first calls is found half a minute later.
	time.Sleep(time.Until(lateSince.Add(31 * time.Second)))
	assert.Equal(t, [2]string{shop, "rev-of-late"}, repository(call(direct, token, "late"), 1))

	// The Microgateway does not tell Studio what it got from there: a usage record
	// would have it as said by the call.
	require.Eventually(t, func() bool { return pulses.count() == calls }, 10*time.Second, 20*time.Millisecond)
	said := 0
	pulses.mu.Lock()
	for _, p := range pulses.held {
		for _, ev := range p.AnalyticsEvents {
			if strings.Contains(ev.String(), "github.com/acme/") {
				assert.Contains(t, ev.String(), "https://github.com/acme/site")
				said++
			}
		}
	}
	pulses.mu.Unlock()
	assert.Equal(t, 1, said, "only the call with headers says it")
	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	withRepository := 0
	for _, rec := range hubRecords(t, s, app.ID, calls) {
		if rec.VCSRepositoryID != nil {
			withRepository++
		}
	}
	assert.Equal(t, calls-3, withRepository, "Studio puts it on the records, as before, also of the calls before a late report")

	// Studio is gone: what is known counts until it ends, other calls are served
	// as before, without a repository.
	s.stop()
	began := time.Now()
	assert.Equal(t, none, repository(call(direct, token, "after the end"), 1))
	assert.Less(t, time.Since(began), 15*time.Second)
}
