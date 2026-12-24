package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// agentTypeProjects charges every App to a project that expects Claude Code. The
// setting changes with each request, so a second decision for one request shows.
type agentTypeProjects struct {
	projects.Service
	action   string
	resolved atomic.Int32
}

func (p *agentTypeProjects) ResolveRequest(_ context.Context, _ *models.Credential, app *models.App, _ string) (*projects.Resolution, error) {
	res := &projects.Resolution{ProjectID: 7, BudgetCode: "ENG-CC", App: app}
	if p.resolved.Add(1) == 1 {
		res.AgentTypes = projects.AgentTypeRule{Expected: []string{agentident.ClaudeCode}, Action: p.action}
	}
	return res, nil
}

type agentTypeService struct {
	noTokenAuthEndpoints
	ps projects.Service
}

func (s agentTypeService) ProjectsService() projects.Service { return s.ps }

// agentTypeHarness is a gateway whose project has action; its registry gives
// every request agent type registry ("": none).
func agentTypeHarness(t *testing.T, action, registry string, primary http.HandlerFunc) (*failoverHarness, *agentTypeProjects) {
	h := newFailoverHarness(t, primary, serveOpenAIText("fallback"), nil)
	ps := &agentTypeProjects{Service: projects.NewCommunityService(), action: action}
	h.proxy.credValidator.service = agentTypeService{noTokenAuthEndpoints{h.service}, ps}
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
		if registry != "" {
			id.AgentType = &authidentity.AgentType{ID: registry, Source: authidentity.AgentTypeRegistry}
		}
		return nil
	}})
	return h, ps
}

// waitRecords is the App's chat records, once there are any.
func (h *failoverHarness) waitRecords() (recs []models.LLMChatRecord) {
	h.t.Helper()
	require.Eventually(h.t, func() bool {
		waitForProxyLogs(h.t, h.proxy, h.db, h.recorder)
		recs = h.chatRecords()
		return len(recs) > 0
	}, 10*time.Second, 20*time.Millisecond)
	return recs
}

// A request whose type is not verified is served and flagged, also when the
// project refuses: the chat record has the flag and where the type is from. On
// the bridge, the decision is the outer hop's, also for the LLM it fails over
// to.
func TestCheckAgentType_FlagsAndServes(t *testing.T) {
	t.Parallel()
	const native, bridge = "/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"
	codex := []string{"User-Agent", "codex_exec/0.179.0", "Originator", "codex_exec"}
	for name, tc := range map[string]struct {
		path, action, registry string
		headers                []string
		fails                  bool
		flag                   models.AgentTypeMismatch
		source                 string
	}{
		"detected":           {native, models.ProjectAgentTypeRefuse, "", codex, false, "unexpected", "detected"},
		"declared":           {native, models.ProjectAgentTypeRefuse, "", []string{authidentity.HeaderAgentType, "codex"}, false, "unexpected", "declared"},
		"declared, expected": {native, models.ProjectAgentTypeRefuse, "", []string{authidentity.HeaderAgentType, "claude-code"}, false, "", "declared"},
		"none":               {native, models.ProjectAgentTypeRefuse, "", nil, false, "unknown", ""},
		"verified, flag":     {native, models.ProjectAgentTypeFlag, "codex", nil, false, "unexpected", "registry"},
		"verified, expected": {native, models.ProjectAgentTypeRefuse, "claude_code", nil, false, "", "registry"},
		"detected, bridge":   {bridge, models.ProjectAgentTypeRefuse, "", codex, false, "unexpected", "detected"},
		"none, bridge":       {bridge, models.ProjectAgentTypeRefuse, "", nil, false, "unknown", ""},
		"expected, bridge":   {bridge, models.ProjectAgentTypeRefuse, "claude_code", nil, false, "", "registry"},
		"failover":           {bridge, models.ProjectAgentTypeRefuse, "", codex, true, "unexpected", "detected"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			serve := serveOpenAIText("primary")
			if tc.fails {
				serve = serveStatus(http.StatusInternalServerError)
			}
			h, _ := agentTypeHarness(t, tc.action, tc.registry, serve)
			resp, body := h.post(tc.path, failoverChatBody, tc.headers...)
			require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
			if tc.fails {
				require.Len(t, h.fallbackVendor.calls(), 1)
			}
			recs := h.waitRecords()
			for _, r := range recs {
				assert.Equal(t, tc.flag, r.AgentTypeMismatch)
				assert.Equal(t, tc.source, r.AgentTypeSource)
			}
			for _, v := range []*fakeVendor{h.primaryVendor, h.fallbackVendor} {
				for _, c := range v.calls() {
					assert.Empty(t, c.Headers.Get(hdrAuthHandoffMismatch))
				}
			}
		})
	}
}

// A verified type the project does not expect is refused before any vendor call:
// one policy block is logged, with no usage, and no other LLM is tried.
func TestCheckAgentType_Refuses(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			h, ps := agentTypeHarness(t, models.ProjectAgentTypeRefuse, "codex", serveOpenAIText("primary"))
			resp, body := h.post(path, failoverChatBody)
			require.Equal(t, http.StatusForbidden, resp.StatusCode, string(body))
			assert.Contains(t, string(body), `"code":"agent_type_not_expected"`)
			assert.Contains(t, string(body), `project \"ENG-CC\" does not accept requests from codex`)
			assert.NotContains(t, string(body), "claude_code", "the expected types are not named")
			assert.EqualValues(t, 1, ps.resolved.Load(), "there is no inner hop")
			assert.Empty(t, h.primaryVendor.calls())
			assert.Empty(t, h.fallbackVendor.calls())
			waitForProxyLogs(t, h.proxy, h.db, h.recorder)
			assert.Empty(t, h.chatRecords())

			logs := appLogs(t, h.db, h.app.ID)
			require.Len(t, logs, 1)
			require.NotNil(t, logs[0].Blocked)
			assert.True(t, *logs[0].Blocked)
			assert.Equal(t, models.ViolationPolicyViolation, logs[0].BlockType)
			assert.Equal(t, http.StatusForbidden, logs[0].ResponseCode)
			assert.Equal(t, "codex", logs[0].AgentTypeID)
			assert.Equal(t, "registry", logs[0].AgentTypeSource)
		})
	}
}

// The refusal comes in the error format of the API the client speaks. Tools and
// datasources are not checked, nor is a request charged to no project.
func TestCheckAgentType_RoutesAndFormats(t *testing.T) {
	cv := &CredentialValidator{p: &Proxy{llms: map[string]*models.LLM{
		"claude": {Vendor: models.ANTHROPIC}, "titan": {Vendor: models.BEDROCK}, "gpt": {Vendor: models.OPENAI}}}}
	rule := projects.AgentTypeRule{Expected: []string{"claude_code"}, Action: models.ProjectAgentTypeRefuse}
	run := func(path string, res *projects.Resolution) (*httptest.ResponseRecorder, bool) {
		id := &AuthIdentity{}
		id.AgentType = &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeToken}
		r := httptest.NewRequest(http.MethodPost, path, nil)
		r = r.WithContext(withProjectResolved(WithAuthIdentity(r.Context(), id), res))
		w := httptest.NewRecorder()
		_, refused := cv.checkAgentType(w, r)
		return w, refused
	}
	res := &projects.Resolution{BudgetCode: "ENG-CC", AgentTypes: rule}
	for path, want := range map[string]string{
		"/llm/rest/claude/v1/messages":                `"type":"permission_error"`,
		"/anthropic/r/v1/messages":                    `"type":"permission_error"`,
		"/llm/rest/gpt/v1/chat/completions":           `"code":"agent_type_not_expected"`,
		"/v1/chat/completions":                        `"code":"agent_type_not_expected"`,
		"/llm/rest/titan/model/amazon.titan/converse": `{"message":"agent_type_not_expected: `,
	} {
		w, refused := run(path, res)
		assert.True(t, refused, path)
		assert.Equal(t, http.StatusForbidden, w.Code, path)
		assert.Contains(t, w.Body.String(), want, path)
	}
	for _, path := range []string{"/tools/search", "/datasource/docs"} {
		_, refused := run(path, res)
		assert.False(t, refused, path)
	}
	_, refused := run("/v1/chat/completions", nil)
	assert.False(t, refused)
}

// The outer hop's decision is not taken from a client: the header changes
// neither the flag nor a refusal, and the vendor does not get it.
func TestCheckAgentType_HandoffHeaderFromAClient(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/llm/call/primary/v1/chat/completions", "/ai/primary/v1/chat/completions"} {
		for sent, tc := range map[string]struct {
			registry string
			status   int
			flag     models.AgentTypeMismatch
		}{
			"unknown":    {"codex", http.StatusForbidden, ""},
			"unexpected": {"claude_code", http.StatusOK, ""},
			"":           {"", http.StatusOK, models.AgentTypeMismatchUnknown},
		} {
			t.Run(path+" "+sent, func(t *testing.T) {
				t.Parallel()
				h, _ := agentTypeHarness(t, models.ProjectAgentTypeRefuse, tc.registry, serveOpenAIText("primary"))
				resp, body := h.post(path, failoverChatBody, hdrAuthHandoffMismatch, sent,
					hdrAuthHandoffApp, strconv.FormatUint(uint64(h.app.ID), 10), hdrInternalHop, "1")
				require.Equal(t, tc.status, resp.StatusCode, string(body))
				if tc.status != http.StatusOK {
					assert.Empty(t, h.primaryVendor.calls())
					return
				}
				require.Len(t, h.primaryVendor.calls(), 1)
				assert.NotContains(t, h.primaryVendor.calls()[0].Headers, http.CanonicalHeaderKey(hdrAuthHandoffMismatch))
				for _, r := range h.waitRecords() {
					assert.Equal(t, tc.flag, r.AgentTypeMismatch)
				}
			})
		}
	}
}
