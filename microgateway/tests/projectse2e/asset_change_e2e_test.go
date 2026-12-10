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

	"github.com/TykTechnologies/midsommar/v2/models"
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

// A project asset change reaches a member App on an edge only through a
// push (DESIGN D6): until then the edge shows Pending and serves the old
// set; after it, the member key reaches the added LLM and is refused the
// removed tool.
func TestE2E_AssetChangeReachesTheEdgeByPush(t *testing.T) {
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
	owner := &models.User{Email: "member@example.test", Name: "Mia", EmailVerified: true}
	require.NoError(t, s.db.Create(owner).Error)
	p := &models.Project{Name: "Apollo", BudgetCode: "APL-E2E", Status: models.ProjectStatusActive}
	require.NoError(t, s.db.Create(p).Error)
	app, err := s.svc.CreateMemberApp(ctx, projects.MemberAppSpec{ProjectID: p.ID, OwnerID: owner.ID, Name: "Apollo: Mia",
		Assets: []projects.Asset{asset(models.ProjectAssetLLM, first.ID), asset(models.ProjectAssetTool, tool.ID)}})
	require.NoError(t, err)
	key := app.Credential.Secret
	require.NotEmpty(t, key)

	llmPath := func(l *models.LLM) string { return "/llm/rest/" + models.LLMRouteSlug(l.Name) + "/v1/chat/completions" }
	toolPath := "/tools/" + tool.Slug
	toolBody := `{"operation_id":"lookup","parameters":{}}`

	e := startHubEdge(t, "edge-projects", s.addr)
	s.push(t, e.id)
	code, body := e.post(t, key, llmPath(first), chat())
	require.Equal(t, http.StatusOK, code, body)
	code, body = e.post(t, key, llmPath(second), chat())
	require.NotEqual(t, http.StatusOK, code, "not in the set yet: %s", body)
	code, body = e.post(t, key, toolPath, toolBody)
	require.NotEqual(t, http.StatusUnauthorized, code, "the tool is in the set: %s", body)
	require.Eventually(t, func() bool { return s.edgeStatus(t, e.id) == models.EdgeSyncStatusInSync }, 10*time.Second, 50*time.Millisecond)

	// The asset change, as the projects service makes it: the second LLM
	// added, the tool removed.
	var after func()
	require.NoError(t, s.db.Transaction(func(tx *gorm.DB) error {
		after, err = s.svc.ApplyMemberAppAssets(ctx, tx, []uint{app.ID},
			[]projects.Asset{asset(models.ProjectAssetLLM, first.ID), asset(models.ProjectAssetLLM, second.ID)}, 0)
		return err
	}))
	after()

	// No automatic push: the edge shows Pending, still serves the old set,
	// and the project's pending-push view lists the App.
	require.Eventually(t, func() bool { return s.edgeStatus(t, e.id) == models.EdgeSyncStatusPending }, 10*time.Second, 50*time.Millisecond,
		"the edge shows Pending")
	pending, err := s.svc.PendingProjectApps(ctx, p.ID)
	require.NoError(t, err)
	require.Len(t, pending, 1)
	assert.Equal(t, app.ID, pending[0].AppID)
	code, _ = e.post(t, key, llmPath(second), chat())
	assert.NotEqual(t, http.StatusOK, code, "not pushed yet")

	s.push(t, e.id)
	code, body = e.post(t, key, llmPath(second), chat())
	assert.Equal(t, http.StatusOK, code, "after the push the member key reaches the added LLM: %s", body)
	code, body = e.post(t, key, llmPath(first), chat())
	assert.Equal(t, http.StatusOK, code, body)
	code, body = e.post(t, key, toolPath, toolBody)
	assert.Equal(t, http.StatusUnauthorized, code, "after the push the removed tool is refused: %s", body)
	pending, err = s.svc.PendingProjectApps(ctx, p.ID)
	require.NoError(t, err)
	assert.Empty(t, pending, "nothing waits after the push")
}
