package projectse2e

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func asset(typ string, id uint) projects.Asset {
	return projects.Asset{Type: typ, ID: strconv.FormatUint(uint64(id), 10)}
}

func chat() string {
	b, _ := json.Marshal(map[string]any{"model": model, "messages": []map[string]string{{"role": "user", "content": "hi"}}})
	return string(b)
}

// A project asset change reaches a member App on an edge like any App change:
// without a push, once the edge next checks the key. The member key then
// reaches the added LLM, is refused the removed tool, and loses the removed
// plugin resource; the edge stays in sync throughout.
func TestE2E_AssetChangeReachesTheEdgeWithoutAPush(t *testing.T) {
	s := startStudio(t, studioDB(t))
	up := newUpstream(t)
	ctx := context.Background()

	newLLM := func(name string) *models.LLM {
		llm := &models.LLM{Name: name, Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "upstream-key",
			DefaultModel: model, AllowInternalHost: true}
		require.NoError(t, s.db.Create(llm).Error)
		return llm
	}
	first, second := newLLM("First"), newLLM("Second")
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Lookup","version":"1.0.0"},"servers":[{"url":%q}],"paths":{"/lookup":{"post":{"operationId":"lookup","responses":{"200":{"description":"OK"}}}}}}`, up.URL)
	tool, err := s.svc.CreateTool("Lookup", "A tool", models.ToolTypeREST, base64.StdEncoding.EncodeToString([]byte(spec)), 0, "", "")
	require.NoError(t, err)
	require.NoError(t, s.db.Model(tool).UpdateColumn("rest_access_disabled", false).Error)
	plugin := &models.Plugin{Name: "Servers", Command: "/usr/bin/servers", HookType: models.HookTypeResourceProvider, IsActive: true}
	require.NoError(t, s.db.Create(plugin).Error)
	require.NoError(t, s.db.Create(&models.PluginResourceType{PluginID: plugin.ID, Slug: "mcp_servers", Name: "MCP Servers", AccessGrantedViaApp: true, IsActive: true}).Error)
	resource := func(instance string) projects.Asset {
		return projects.Asset{Type: models.ProjectAssetPluginResource, ID: fmt.Sprintf("%d:mcp_servers:%s", plugin.ID, instance)}
	}
	owner := &models.User{Email: "member@example.test", Name: "Mia", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-E2E", Status: models.ProjectStatusActive}
	require.NoError(t, s.db.Create(p).Error)
	app, err := s.svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia",
		Assets: []projects.Asset{asset(models.ProjectAssetLLM, first.ID), asset(models.ProjectAssetTool, tool.ID)}})
	require.NoError(t, err)
	// change is an asset change as the projects service makes it.
	change := func(set ...projects.Asset) {
		t.Helper()
		var after func()
		require.NoError(t, s.db.Transaction(func(tx *gorm.DB) error {
			after, err = s.svc.ApplyMemberAppAssets(ctx, tx, []uint{app.ID}, set, 0)
			return err
		}))
		after()
	}
	change(asset(models.ProjectAssetLLM, first.ID), asset(models.ProjectAssetTool, tool.ID), resource("kept"), resource("removed"))
	key := app.Credential.Secret
	require.NotEmpty(t, key)

	llmPath := func(l *models.LLM) string { return "/llm/rest/" + models.LLMRouteSlug(l.Name) + "/v1/chat/completions" }
	toolPath := "/tools/" + tool.Slug
	toolBody := `{"operation_id":"lookup","parameters":{}}`

	e := startHubEdge(t, "edge-projects", s.addr, func(c *config.Config) { c.HubSpoke.TokenCacheTTL = 2 * time.Second })
	s.push(t, e.id)
	code, body := e.post(t, key, llmPath(first), chat())
	require.Equal(t, http.StatusOK, code, body)
	code, body = e.post(t, key, llmPath(second), chat())
	require.NotEqual(t, http.StatusOK, code, "not in the set yet: %s", body)
	code, body = e.post(t, key, toolPath, toolBody)
	require.NotEqual(t, http.StatusUnauthorized, code, "the tool is in the set: %s", body)
	require.Eventually(t, func() bool { return s.edgeStatus(t, e.id) == models.EdgeSyncStatusInSync }, 10*time.Second, 50*time.Millisecond)

	// What the edge goes by when it serves a plugin's endpoint to the App.
	held := func() string {
		t.Helper()
		granted, err := e.sc.Management.GetAppGrants(app.ID)
		require.NoError(t, err)
		return string(granted.PluginResourcesJSON)
	}
	require.Contains(t, held(), `"kept"`)
	require.Contains(t, held(), `"removed"`)

	// The second LLM added, the tool and one plugin resource removed.
	change(asset(models.ProjectAssetLLM, first.ID), asset(models.ProjectAssetLLM, second.ID), resource("kept"))

	require.Eventually(t, func() bool {
		code, _ := e.post(t, key, llmPath(second), chat())
		return code == http.StatusOK
	}, 20*time.Second, 100*time.Millisecond, "the member key reaches the added LLM without a push")
	require.Eventually(t, func() bool {
		code, _ := e.post(t, key, toolPath, toolBody)
		return code == http.StatusUnauthorized
	}, 20*time.Second, 100*time.Millisecond, "the removed tool is refused without a push")
	assert.NotContains(t, held(), `"removed"`, "the plugin resource leaves with it")
	assert.Contains(t, held(), `"kept"`)
	code, body = e.post(t, key, llmPath(first), chat())
	assert.Equal(t, http.StatusOK, code, body)

	// Nothing waits for an administrator: the edge does not turn Pending.
	assert.Never(t, func() bool { return s.edgeStatus(t, e.id) != models.EdgeSyncStatusInSync }, 3*time.Second, 100*time.Millisecond,
		"the edge stays in sync")
	pending, err := services.NewSyncStatusService(s.db).GetPendingChanges("")
	require.NoError(t, err)
	assert.Zero(t, pending.Total, "nothing to push: %v", pending.Changes)
}
