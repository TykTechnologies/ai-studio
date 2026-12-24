package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentGateAPI is an API with or without Enterprise token authentication,
// a request helper acting as a full administrator, and a body builder for
// that administrator's agent Apps.
func agentGateAPI(t *testing.T, enterprise bool) (*API, func(method, path string, attrs map[string]any) *httptest.ResponseRecorder) {
	t.Helper()
	api, admin, _ := setupAuthzAPI(t)
	api.tokenAuth = nil
	if enterprise {
		api.tokenAuth = statusesService{}
	}
	return api, func(method, path string, attrs map[string]any) *httptest.ResponseRecorder {
		a := map[string]any{"name": "bot", "kind": "agent", "user_id": admin.ID}
		for k, v := range attrs {
			a[k] = v
		}
		body := map[string]any{"data": map[string]any{"type": "apps", "attributes": a}}
		return apitest.PerformAuthRequest(api.router, method, path, body, admin.APIKey)
	}
}

func storedAgent(t *testing.T, api *API, w *httptest.ResponseRecorder) (path string, app func() models.App) {
	t.Helper()
	require.Less(t, w.Code, 300, w.Body.String())
	var created agentAppBody
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	return "/api/v1/apps/" + created.Data.ID, func() models.App {
		var a models.App
		require.NoError(t, api.service.DB.First(&a, created.Data.ID).Error)
		return a
	}
}

// An agent's minimum assurance is an identity requirement (znqr.288): the
// Community Edition cannot enforce it, and a Community Microgateway then
// refuses every call as the agent, so setting it is 402 on every write
// path. The stored one can be written back, and cleared.
func TestAgentMinAssurance_CommunityIs402(t *testing.T) {
	const byExt = "/api/v1/apps/by-external-id/bot"
	api, do := agentGateAPI(t, false)
	refused := func(w *httptest.ResponseRecorder, what string) {
		t.Helper()
		require.Equal(t, http.StatusPaymentRequired, w.Code, what+": "+w.Body.String())
		assert.Equal(t, authz.CodeEnterpriseRequired, decodeErrorCode(t, w.Body.Bytes()), what)
	}
	refused(do(http.MethodPost, "/api/v1/apps", map[string]any{"min_assurance": "key"}), "create")
	refused(do(http.MethodPut, byExt, map[string]any{"min_assurance": "key"}), "create by external_id")
	var n int64
	require.NoError(t, api.service.DB.Model(&models.App{}).Where("kind = ?", models.AppKindAgent).Count(&n).Error)
	assert.Zero(t, n, "nothing was created")

	path, stored := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", map[string]any{"min_assurance": ""}))
	refused(do(http.MethodPatch, path, map[string]any{"min_assurance": "jwt"}), "update")
	assert.Empty(t, stored().MinAssurance)
	_, ext := storedAgent(t, api, do(http.MethodPut, byExt, nil))
	refused(do(http.MethodPut, byExt, map[string]any{"min_assurance": "jwt"}), "update by external_id")
	assert.Empty(t, ext().MinAssurance)

	// One stored before (an Enterprise database, or an earlier release).
	require.NoError(t, api.service.DB.Model(&models.App{}).Where("id = ?", stored().ID).Update("min_assurance", "jwt").Error)
	w := do(http.MethodPatch, path, map[string]any{"min_assurance": "jwt", "agent_type": "coding"})
	assert.Equal(t, http.StatusOK, w.Code, "the stored one written back: "+w.Body.String())
	refused(do(http.MethodPatch, path, map[string]any{"min_assurance": "delegated"}), "a change")
	w = do(http.MethodPatch, path, map[string]any{"min_assurance": ""})
	assert.Equal(t, http.StatusOK, w.Code, "clearing it: "+w.Body.String())
	assert.Empty(t, stored().MinAssurance)
}

// An older Microgateway ignores an agent's minimum assurance, so setting it
// is 409, naming them, while one that would receive the App is connected.
func TestAgentMinAssurance_RefusedForOlderEdges(t *testing.T) {
	const byExt = "/api/v1/apps/by-external-id/bot"
	jwt := map[string]any{"min_assurance": "jwt"}
	api, do := agentGateAPI(t, true)
	path, stored := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", jwt))
	plain, _ := storedAgent(t, api, do(http.MethodPost, "/api/v1/apps", map[string]any{"name": "plain"}))
	old := registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
	registerEdge(t, api, "edge-us-new", "us", models.EdgeStatusConnected, true)
	registerEdge(t, api, "edge-us-gone", "us", models.EdgeStatusDisconnected, false)

	refused := func(w *httptest.ResponseRecorder, what string) {
		t.Helper()
		require.Equal(t, http.StatusConflict, w.Code, what+": "+w.Body.String())
		assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w), what)
	}
	refused(do(http.MethodPost, "/api/v1/apps", jwt), "create, every namespace")
	refused(do(http.MethodPost, "/api/v1/apps", map[string]any{"min_assurance": "jwt", "namespace": "eu"}), "create in its namespace")
	refused(do(http.MethodPut, byExt, jwt), "create by external_id")
	refused(do(http.MethodPatch, plain, map[string]any{"name": "plain", "min_assurance": "jwt"}), "update")
	refused(do(http.MethodPatch, path, map[string]any{"min_assurance": "delegated"}), "a change")
	assert.Equal(t, "jwt", stored().MinAssurance)

	w := do(http.MethodPost, "/api/v1/apps", map[string]any{"min_assurance": "jwt", "namespace": "us"})
	assert.Equal(t, http.StatusCreated, w.Code, "another namespace's edge does not block: "+w.Body.String())
	us, usStored := storedAgent(t, api, w)
	w = do(http.MethodPatch, us, map[string]any{"min_assurance": "delegated"})
	assert.Equal(t, http.StatusOK, w.Code, "nor on an update: "+w.Body.String())
	assert.Equal(t, "delegated", usStored().MinAssurance)
	w = do(http.MethodPatch, path, map[string]any{"min_assurance": "jwt", "agent_type": "coding"})
	assert.Equal(t, http.StatusOK, w.Code, "an unchanged one is not checked: "+w.Body.String())
	w = do(http.MethodPatch, path, map[string]any{"min_assurance": ""})
	assert.Equal(t, http.StatusOK, w.Code, "clearing it: "+w.Body.String())

	old.Metadata = map[string]interface{}{models.EdgeMetadataCapabilities: models.EdgeCapabilityIdentityRequirements}
	require.NoError(t, api.service.DB.Save(old).Error)
	w = do(http.MethodPatch, path, jwt)
	assert.Equal(t, http.StatusOK, w.Code, "the edge upgraded: "+w.Body.String())
}

// agentMemberSpy is a projects service with agent members that records what
// it is asked to add (the real one is Enterprise).
type agentMemberSpy struct {
	inviteSpy
	projects.AgentMembers
	added []projects.AgentMemberInput
}

func (s *agentMemberSpy) AddAgentMember(_ context.Context, _ *models.User, projectID uint, in projects.AgentMemberInput) (*projects.AgentMember, error) {
	s.added = append(s.added, in)
	return &projects.AgentMember{}, nil
}

// A project's new agent member goes through the same gate: its App has no
// namespace, so every edge counts.
func TestAgentMinAssurance_ProjectMember(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-1"}
	require.NoError(t, api.service.DB.Create(p).Error)
	spy := &agentMemberSpy{inviteSpy: inviteSpy{db: api.service.DB}}
	api.service.Projects = spy
	add := func(min string) *httptest.ResponseRecorder {
		return apitest.PerformAuthRequest(api.router, http.MethodPost, "/api/v1/projects/"+uintStr(p.ID)+"/members/agents",
			map[string]any{"data": map[string]any{"name": "bot", "min_assurance": min}}, admin.APIKey)
	}

	api.tokenAuth = nil
	w := add("jwt")
	assert.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())

	api.tokenAuth = statusesService{}
	registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
	w = add("jwt")
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w))
	assert.Empty(t, spy.added, "refused before the App is made")

	w = add("")
	assert.Equal(t, http.StatusCreated, w.Code, "none is not checked: "+w.Body.String())
	assert.Len(t, spy.added, 1)
}

// An App created with plugin resources is stored without the namespace it
// asked for, so an older edge of any namespace would receive it.
func TestAgentMinAssurance_PluginResourcesReachEveryEdge(t *testing.T) {
	api, do := agentGateAPI(t, true)
	registerEdge(t, api, "edge-eu-old", "eu", models.EdgeStatusConnected, false)
	w := do(http.MethodPost, "/api/v1/apps", map[string]any{"min_assurance": "jwt", "namespace": "us",
		"plugin_resources": []map[string]any{{"plugin_id": 1, "resource_type_slug": "x", "instance_ids": []string{"a"}}}})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, []string{"edge-eu-old"}, edgeIDsOf(t, w))
}

// PUT by external_id compares an agent's sent fields with the stored ones:
// a change of only those is written, not answered as a no-op.
func TestAgentFields_PUTByExternalIDWritesAChange(t *testing.T) {
	const byExt = "/api/v1/apps/by-external-id/bot"
	api, do := agentGateAPI(t, true)
	_, stored := storedAgent(t, api, do(http.MethodPut, byExt, map[string]any{"agent_type": "coding", "min_assurance": "jwt"}))
	w := do(http.MethodPut, byExt, map[string]any{"min_assurance": "delegated"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "delegated", stored().MinAssurance)
	assert.Equal(t, "coding", stored().AgentType, "omitted: kept")
	w = do(http.MethodPut, byExt, map[string]any{"agent_type": "support"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "support", stored().AgentType)
	assert.Equal(t, "delegated", stored().MinAssurance, "omitted: kept")

	before := stored()
	w = do(http.MethodPut, byExt, map[string]any{"agent_type": "support", "min_assurance": "delegated"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, before.UpdatedAt, stored().UpdatedAt, "the same fields again: nothing is written")
}
