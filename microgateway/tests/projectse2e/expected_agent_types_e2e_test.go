package projectse2e

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// agentTypeProject is the hub's projects service: every App in apps is charged
// to one project, with rule.
type agentTypeProject struct {
	projects.Service
	mu   sync.Mutex
	id   uint
	apps map[uint]bool
	rule projects.AgentTypeRule
}

func (p *agentTypeProject) ProjectForApp(appID uint) (projects.AppProject, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.apps[appID] {
		return projects.AppProject{}, false
	}
	return projects.AppProject{ProjectID: p.id, BudgetCode: "ENG-CC", AgentTypes: p.rule}, true
}

func (p *agentTypeProject) set(rule projects.AgentTypeRule) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rule = rule
}

// TAS-107: a Microgateway applies the agent types a project expects as the hub
// sent them. An agent whose registered type is another one is refused before
// the vendor is called, and the hub gets one policy block for it and no usage. A
// client that only says or looks like another type is served, and its chat
// record on the hub is flagged. A changed setting takes effect with the next
// configuration.
func TestE2E_ExpectedAgentTypes(t *testing.T) {
	s := startStudio(t, studioDB(t))
	var vendorCalls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		vendorCalls.Add(1)
		mockllm.WriteChatCompletion(w, body, []byte(`{"id":"c1","object":"chat.completion","model":"`+model+`","choices":[{"index":0,"finish_reason":"stop",`+
			`"message":{"role":"assistant","content":"hi"}}],"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}`))
	}))
	t.Cleanup(up.Close)
	llm, agent, agentKey := agentOnLLM(t, s, "agent-types", models.OPENAI, up.URL+"/v1", model, "codex")
	const appKey = "agent-types-app-key"
	cred := &models.Credential{KeyID: "agent-types-key", Secret: appKey, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: "ordinary", IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)

	project := &models.Project{Name: "Claude Code", BudgetCode: "ENG-CC"}
	require.NoError(t, s.db.Create(project).Error)
	hub := &agentTypeProject{Service: projects.NewCommunityService(), id: project.ID, apps: map[uint]bool{agent.ID: true, app.ID: true},
		rule: projects.AgentTypeRule{Expected: []string{"claude_code"}, Action: models.ProjectAgentTypeRefuse}}
	for id := range hub.apps {
		require.NoError(t, models.SetAppProject(s.db, id, &project.ID))
	}
	s.server.SetProjects(hub)

	e := startHubEdge(t, "edge-agent-types", s.addr)
	s.push(t, e.id)
	var edge models.EdgeInstance
	require.NoError(t, s.db.First(&edge, "edge_id = ?", e.id).Error)
	assert.True(t, edge.HasCapability(models.EdgeCapabilityExpectedAgentTypes))
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))

	slug := models.LLMRouteSlug(llm.Name)
	native, bridge := "/llm/rest/"+slug+"/v1/chat/completions", "/ai/"+slug+"/v1/chat/completions"
	sent := 0
	call := func(key, path string, headers ...string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, e.baseURL+path, strings.NewReader(`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		for i := 0; i < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		sent++
		require.Eventually(t, func() bool { return pulses.count() == sent }, 10*time.Second, 20*time.Millisecond, "its pulse")
		return resp.StatusCode, string(body)
	}

	for _, path := range []string{native, bridge} {
		code, body := call(agentKey, path)
		require.Equal(t, http.StatusForbidden, code, body)
		assert.Contains(t, body, "agent_type_not_expected", path)
	}
	assert.Zero(t, vendorCalls.Load())

	served := []struct {
		path    string
		headers []string
		flag    models.AgentTypeMismatch
		source  string
	}{
		{native, []string{"X-Tyk-Agent-Type", "codex"}, models.AgentTypeMismatchUnexpected, "declared"},
		{bridge, []string{"User-Agent", "codex_exec/0.179.0", "Originator", "codex_exec"}, models.AgentTypeMismatchUnexpected, "detected"},
		{native, []string{"User-Agent", "openai-python/1.0"}, models.AgentTypeMismatchUnknown, ""},
		{native, []string{"User-Agent", "claude-cli/2.1.355 (external, cli)"}, "", "detected"},
	}
	for _, c := range served {
		code, body := call(appKey, c.path, c.headers...)
		require.Equal(t, http.StatusOK, code, body)
	}

	hub.set(projects.AgentTypeRule{Expected: []string{"claude_code"}, Action: models.ProjectAgentTypeFlag})
	s.push(t, e.id)
	code, body := call(agentKey, native)
	require.Equal(t, http.StatusOK, code, body)

	require.NoError(t, analytics.Migrate(s.db))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)

	for i, r := range hubRecords(t, s, app.ID, len(served)) {
		assert.Equal(t, served[i].flag, r.AgentTypeMismatch, "call %d", i)
		assert.Equal(t, served[i].source, r.AgentTypeSource, "call %d", i)
	}
	recs := hubRecords(t, s, agent.ID, 1)
	assert.Equal(t, models.AgentTypeMismatchUnexpected, recs[0].AgentTypeMismatch)
	assert.Equal(t, "registry", recs[0].AgentTypeSource)

	var blocks []models.ProxyLog
	require.NoError(t, s.db.Where("blocked = ?", true).Find(&blocks).Error)
	require.Len(t, blocks, 2, "one for each refused request")
	for _, b := range blocks {
		assert.Equal(t, agent.ID, b.AppID)
		assert.Equal(t, http.StatusForbidden, b.ResponseCode)
		assert.Equal(t, models.ViolationPolicyViolation, b.BlockType)
		assert.Equal(t, "codex", b.AgentTypeID)
	}
}
