package projectse2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
)

// TAS-99: a call each coding agent makes through a Microgateway reaches the
// hub's llm_chat_records with the agent, session, turn, request class and
// reasoning tokens, directly and through the /ai/ loopback, and its session
// is a work unit. Tracing is off. A client that is no known agent has none of
// it, except the session it asserts itself.
func TestE2E_AgentCallsReachTheHub(t *testing.T) {
	s := startStudio(t, studioDB(t))
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"`+model+`","content":[{"type":"text","text":"hi"}],`+
				`"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":50,"output_tokens_details":{"thinking_tokens":30}}}`)
		case strings.HasSuffix(r.URL.Path, "/responses"):
			_, _ = io.WriteString(w, `{"id":"resp_1","object":"response","status":"completed","model":"`+model+`","output":[],`+
				`"usage":{"input_tokens":10,"output_tokens":50,"total_tokens":60,"output_tokens_details":{"reasoning_tokens":30}}}`)
		default:
			mockllm.WriteChatCompletion(w, body, []byte(`{"id":"c1","object":"chat.completion","model":"`+model+`","choices":[{"index":0,"finish_reason":"stop",`+
				`"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":10,"completion_tokens":50,"total_tokens":60}}`))
		}
	}))
	t.Cleanup(up.Close)

	newLLM := func(name string, vendor models.Vendor, endpoint string) *models.LLM {
		llm := &models.LLM{Name: name, Vendor: vendor, Active: true, APIEndpoint: endpoint, APIKey: "upstream-key", DefaultModel: model, AllowInternalHost: true}
		require.NoError(t, s.db.Create(llm).Error)
		return llm
	}
	anthropic, openai := newLLM("Agents A", models.ANTHROPIC, up.URL), newLLM("Agents O", models.OPENAI, up.URL+"/v1")
	const key = "agents-e2e-key"
	cred := &models.Credential{KeyID: "agents-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "agents", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*anthropic, *openai}}
	require.NoError(t, s.db.Create(app).Error)

	e := startHubEdge(t, "edge-agents", s.addr)
	s.push(t, e.id)
	var edge models.EdgeInstance
	require.NoError(t, s.db.First(&edge, "edge_id = ?", e.id).Error)
	assert.True(t, edge.HasCapability(models.EdgeCapabilityAgentIdentity))
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))

	const (
		id1 = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
		id2 = "01a29c67-4362-70f2-88e5-c1e59a813e77"
		id3 = "01a29c67-44bb-75b3-8c8a-bf8c0432992f"
	)
	rest := func(l *models.LLM, path string) string { return "/llm/rest/" + models.LLMRouteSlug(l.Name) + path }
	messages, responses, chat := rest(anthropic, "/v1/messages"), rest(openai, "/v1/responses"), rest(openai, "/v1/chat/completions")
	const chatBody = `{"model":"` + model + `","max_tokens":100,"messages":[{"role":"user","content":"hi"}]}`
	thirty := 30

	type want struct {
		agent, version, session string
		call                    models.AgentCall
		binding                 models.WorkUnitBinding
	}
	calls := []struct {
		name, path, body string
		headers          []string
		want             want
	}{
		{"claude code", messages, chatBody, []string{"User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", id1,
			"X-Claude-Code-Prompt-Id", id3, "X-Claude-Code-Request-Class", "main"},
			want{"claude_code", "2.1.355", id1, models.AgentCall{TurnID: id3, RequestClass: models.RequestClassMain, Autonomy: models.AutonomyInteractive,
				ReasoningTokens: &thirty}, models.WorkUnitInferred}},
		{"codex", responses, `{"model":"` + model + `","input":"hi"}`, []string{"User-Agent", "codex_exec/0.179.0", "Originator", "codex_exec",
			"Session-Id", id2, "Thread-Id", id2, "X-Codex-Turn-Metadata", `{"turn_id":"` + id3 + `","request_kind":"turn"}`},
			want{"codex", "0.179.0", id2, models.AgentCall{TurnID: id3, RequestClass: models.RequestClassMain, Autonomy: models.AutonomyAutonomous,
				ReasoningTokens: &thirty}, models.WorkUnitInferred}},
		{"opencode", chat, chatBody, []string{"User-Agent", "opencode/1.19.6", "X-Opencode-Session-Id", "ses_root123456789"},
			want{"opencode", "1.19.6", "ses_root123456789", models.AgentCall{Autonomy: models.AutonomyUnknown}, models.WorkUnitInferred}},
		{"opencode sub-agent, /ai/", "/ai/" + models.LLMRouteSlug(openai.Name) + "/v1/chat/completions", chatBody,
			[]string{"User-Agent", "opencode/1.19.6", "X-Opencode-Session-Id", "ses_child12345678", "X-Opencode-Parent-Session-Id", "ses_root123456789",
				"X-Tyk-Vcs-Type", "git", "X-Tyk-Vcs-Repository", "https://ci:s3cret@github.com/acme/shop", "X-Tyk-Vcs-Revision", "a1"},
			want{"opencode", "1.19.6", "ses_child12345678", models.AgentCall{ParentSessionID: "ses_root123456789", RequestClass: models.RequestClassSubagent,
				Autonomy: models.AutonomyUnknown}, models.WorkUnitInferred}},
		{"goose", chat, chatBody, []string{"Agent-Session-Id", "20261222_1"},
			want{"goose", "", "20261222_1", models.AgentCall{Autonomy: models.AutonomyUnknown}, models.WorkUnitInferred}},
		{"another client", chat, chatBody, []string{"User-Agent", "openai-python/1.0", "X-Tyk-Session-Id", "mine",
			"X-Tyk-Vcs-Type", "jj", "X-Tyk-Vcs-Repository", "git@GitHub.com:acme/shop.git", "X-Tyk-Vcs-Revision", "qpvuntsm (a)"},
			want{"", "", "mine", models.AgentCall{}, models.WorkUnitAsserted}},
	}
	for i, c := range calls {
		req, err := http.NewRequest(http.MethodPost, e.baseURL+c.path, strings.NewReader(c.body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		for j := 0; j < len(c.headers); j += 2 {
			req.Header.Set(c.headers[j], c.headers[j+1])
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", c.name, body)
		require.Eventually(t, func() bool { return pulses.count() == i+1 }, 10*time.Second, 20*time.Millisecond, "%s: its pulse", c.name)
	}

	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	pulses.release(t) // sent again: nothing is stored twice

	recs := hubRecords(t, s, app.ID, len(calls))
	sessions := map[string]bool{}
	for _, c := range calls {
		sessions[c.want.session] = true
	}
	require.Eventually(t, func() bool {
		var stored, linked int64
		return s.db.Model(&models.WorkUnit{}).Where("app_id = ?", app.ID).Count(&stored).Error == nil && int(stored) == len(sessions) &&
			s.db.Model(&models.WorkUnit{}).Where("app_id = ? AND parent_id IS NOT NULL", app.ID).Count(&linked).Error == nil && linked == 1
	}, 10*time.Second, 20*time.Millisecond, "the sessions are written after the records")
	units := map[string]models.WorkUnit{}
	for i, c := range calls {
		r := recs[i]
		assert.Equal(t, c.want.agent, r.AgentTypeID, c.name)
		assert.Equal(t, c.want.version, r.AgentTypeVersion, c.name)
		if c.want.agent != "" {
			assert.Equal(t, "detected", r.AgentTypeSource, c.name)
		}
		assert.Equal(t, c.want.session, r.SessionID, c.name)
		assert.Equal(t, c.want.call, r.AgentCall, c.name)
		assert.Equal(t, 50, r.ResponseTokens, c.name)

		var u models.WorkUnit
		require.NoError(t, s.db.First(&u, "app_id = ? AND external_key = ?", app.ID, c.want.session).Error, c.name)
		assert.Equal(t, c.want.binding, u.BindingSource, c.name)
		assert.Equal(t, c.want.agent, u.AgentType, c.name)
		units[c.want.session] = u
	}
	// The repository each of two of them named (TAS-114), directly and through
	// the loopback, in one form.
	var repos []models.VCSRepository
	require.NoError(t, s.db.Find(&repos).Error)
	require.Len(t, repos, 1)
	assert.Equal(t, "https://github.com/acme/shop", repos[0].URL)
	for session, want := range map[string][2]string{"mine": {"jj", "qpvuntsm (a)"}, "ses_child12345678": {"git", "a1"}} {
		var of models.WorkUnitRepository
		require.NoError(t, s.db.First(&of, "work_unit_id = ? AND repository_id = ?", units[session].ID, repos[0].ID).Error, session)
		assert.Equal(t, want, [2]string{of.Type, of.LastRevision}, "the type is the session's own, not the address's")
	}
	for i, c := range calls {
		assert.Equal(t, slices.Contains(c.headers, "X-Tyk-Vcs-Type"), recs[i].VCSRepositoryID != nil, c.name)
	}

	root, child := units["ses_root123456789"], units["ses_child12345678"]
	require.NotNil(t, child.ParentID)
	assert.Equal(t, root.ID, *child.ParentID)
	usage, err := models.SessionUsages(s.db, []uint{root.ID})
	require.NoError(t, err)
	require.Len(t, usage, 1)
	assert.EqualValues(t, 2, usage[0].Calls, "the sub-agent's call counts for the session that started it")
}
