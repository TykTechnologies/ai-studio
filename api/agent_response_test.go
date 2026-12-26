package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-143: agent responses on the admin API carry created_at/updated_at and
// summaries of what the agent's App may use, and never the credentials of
// those resources.

type agentDoc struct {
	ID           uint            `json:"id"`
	Slug         string          `json:"slug"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	OldCreatedAt json.RawMessage `json:"CreatedAt"`
	OldUpdatedAt json.RawMessage `json:"UpdatedAt"`
	AppID        uint            `json:"app_id"`
	AppHidden    bool            `json:"app_hidden"`
	App          *struct {
		ID          uint                     `json:"id"`
		Name        string                   `json:"name"`
		LLMs        []map[string]interface{} `json:"llms"`
		Tools       []map[string]interface{} `json:"tools"`
		Datasources []map[string]interface{} `json:"datasources"`
	} `json:"app"`
}

// seedAgentResources links the App of a seeded agent to one resource of each
// kind, with every credential and address field filled with the marker.
func seedAgentResources(t *testing.T, db *gorm.DB) (*models.Plugin, *models.App, *models.AgentConfig) {
	t.Helper()
	plugin, llm := seedSecretPlugin(t, db, true)
	app, agent := seedEmbedders(t, db, plugin, llm)
	mark := func(s string) string { return redactionSecretMark + s }

	require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).Update("key_id", mark("key-id")).Error)
	cred := &models.Credential{}
	require.NoError(t, db.First(cred, app.CredentialID).Error)
	cred.Secret = mark("credential")
	require.NoError(t, db.Save(cred).Error)

	llm.APIKey, llm.APIEndpoint = mark("llm-key"), "https://"+mark("llm-host")
	llm.VendorWorkspaceID = mark("vendor-workspace")
	llm.Metadata = models.JSONMap{"token": mark("llm-metadata")}
	require.NoError(t, db.Save(llm).Error)

	tool := &models.Tool{Name: "Weather", Slug: "weather", ToolType: "REST", AuthKey: mark("tool-key"),
		AuthSchemaName: mark("tool-schema"), OASSpec: mark("tool-spec"), Metadata: models.JSONMap{"token": mark("tool-metadata")}}
	require.NoError(t, db.Create(tool).Error)
	embedder := &models.Embedder{Name: mark("embedder"), Vendor: "openai", APIKey: mark("embedder-key")}
	require.NoError(t, db.Create(embedder).Error)
	ds := &models.Datasource{Name: "Manual", DBSourceType: "pgvector", Url: mark("ds-url"), DBConnString: mark("ds-conn"),
		DBConnAPIKey: mark("ds-key"), DBName: mark("ds-name"), EmbedderID: &embedder.ID, Metadata: models.JSONMap{"token": mark("ds-metadata")}}
	require.NoError(t, db.Create(ds).Error)
	require.NoError(t, db.Exec("INSERT INTO app_tools (app_id, tool_id) VALUES (?, ?)", app.ID, tool.ID).Error)
	require.NoError(t, db.Exec("INSERT INTO app_datasources (app_id, datasource_id) VALUES (?, ?)", app.ID, ds.ID).Error)
	return plugin, app, agent
}

func assertAgentDoc(t *testing.T, d agentDoc) {
	t.Helper()
	assert.False(t, d.CreatedAt.IsZero(), "created_at")
	assert.False(t, d.UpdatedAt.IsZero(), "updated_at")
	assert.JSONEq(t, `"`+d.CreatedAt.Format(time.RFC3339Nano)+`"`, string(d.OldCreatedAt), "CreatedAt is kept")
	assert.JSONEq(t, `"`+d.UpdatedAt.Format(time.RFC3339Nano)+`"`, string(d.OldUpdatedAt), "UpdatedAt is kept")
	require.NotNil(t, d.App)
	assert.Equal(t, "agent-app", d.App.Name, "the App's own fields are kept")
	// Exact keys: id, name and vendor or type, nothing else.
	require.Len(t, d.App.LLMs, 1)
	assert.Equal(t, map[string]interface{}{"id": d.App.LLMs[0]["id"], "name": "gpt", "vendor": "openai"}, d.App.LLMs[0])
	assert.NotZero(t, d.App.LLMs[0]["id"])
	require.Len(t, d.App.Tools, 1)
	assert.Equal(t, map[string]interface{}{"id": d.App.Tools[0]["id"], "name": "Weather", "tool_type": "REST"}, d.App.Tools[0])
	assert.NotZero(t, d.App.Tools[0]["id"])
	require.Len(t, d.App.Datasources, 1)
	assert.Equal(t, map[string]interface{}{"id": d.App.Datasources[0]["id"], "name": "Manual", "db_source_type": "pgvector"}, d.App.Datasources[0])
	assert.NotZero(t, d.App.Datasources[0]["id"])
}

func TestAgentResponses_DatesAndSafeAppSummaries(t *testing.T) {
	a, admin, member := setupAuthzAPI(t)
	db := a.service.DB
	plugin, app, agent := seedAgentResources(t, db)
	path := fmt.Sprintf("/api/v1/agents/%d", agent.ID)
	do := func(method, path string, body interface{}, as *models.User, want int) []byte {
		t.Helper()
		w := apitest.PerformAuthRequest(a.router, method, path, body, as.APIKey)
		require.Equal(t, want, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), redactionSecretMark, "%s %s returns a secret", method, path)
		return w.Body.Bytes()
	}
	one := func(raw []byte) agentDoc {
		t.Helper()
		var doc struct{ Data agentDoc }
		require.NoError(t, json.Unmarshal(raw, &doc))
		return doc.Data
	}
	write := func(name string) map[string]interface{} {
		return map[string]interface{}{"name": name, "plugin_id": plugin.ID, "app_id": app.ID,
			"config": map[string]interface{}{"redis_password": redactionSecretMark + "sent"}}
	}

	assertAgentDoc(t, one(do(http.MethodGet, path, nil, admin, http.StatusOK)))
	assertAgentDoc(t, one(do(http.MethodPost, "/api/v1/agents", write("Second"), admin, http.StatusCreated)))
	assertAgentDoc(t, one(do(http.MethodPut, path, write("Renamed"), admin, http.StatusOK)))

	var list struct{ Data []agentDoc }
	require.NoError(t, json.Unmarshal(do(http.MethodGet, "/api/v1/agents", nil, admin, http.StatusOK), &list))
	require.Len(t, list.Data, 2)
	for _, d := range list.Data {
		assertAgentDoc(t, d)
	}

	// The portal gets no App data, and its response has no new fields.
	for _, p := range []string{"/common/agents", fmt.Sprintf("/common/agents/%d", agent.ID)} {
		body := string(do(http.MethodGet, p, nil, member, http.StatusOK))
		for _, s := range []string{`"app":`, `"llms"`, `"tools"`, `"datasources"`, `"created_at"`, "agent-app", "Weather", "Manual"} {
			assert.NotContains(t, body, s, p)
		}
		assert.Contains(t, body, `"CreatedAt"`, p)
	}
}

// An App without resources lists none, as empty arrays; a deleted resource
// is left out.
func TestAgentResponses_EmptyAndDeleted(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	db := a.service.DB
	_, _, agent := seedAgentResources(t, db)
	require.NoError(t, db.Where("1 = 1").Delete(&models.Tool{}).Error)
	require.NoError(t, db.Exec("DELETE FROM app_datasources").Error)

	w := apitest.PerformAuthRequest(a.router, http.MethodGet, fmt.Sprintf("/api/v1/agents/%d", agent.ID), nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"tools":[]`)
	assert.Contains(t, w.Body.String(), `"datasources":[]`)
	assert.Contains(t, w.Body.String(), `"name":"gpt"`)
}

// What a caller may not see stays out: the App and its summaries when the
// App is in another Workspace, and a kind of resource the caller cannot
// read. LLMs, tools and datasources are read-global: read in one Workspace
// shows those of the others too, as on their own endpoints.
func TestAgentResponses_Visibility(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	db := a.service.DB
	_, app, agent := seedAgentResources(t, db)
	const w1, w2 = uint(101), uint(102)
	place := func(appWS, resourceWS uint) {
		t.Helper()
		require.NoError(t, db.Model(&models.AgentConfig{}).Where("id = ?", agent.ID).UpdateColumn("workspace_id", w1).Error)
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn("workspace_id", appWS).Error)
		for _, m := range []interface{}{&models.LLM{}, &models.Tool{}, &models.Datasource{}} {
			require.NoError(t, db.Model(m).Where("1 = 1").UpdateColumn("workspace_id", resourceWS).Error)
		}
	}
	// Both read handlers as a caller holding perms in W1 only.
	read := func(perms ...authz.Permission) []string {
		t.Helper()
		grants := authz.Grants{Global: authz.NewSet(), Workspaces: map[uint]authz.Set{w1: authz.NewSet(perms...)}}
		var bodies []string
		for _, h := range []gin.HandlerFunc{a.HandleGetAgent, a.HandleListAgents} {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
			c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.ID)}}
			c.Set(authzGatedKey, true)
			c.Set("user", admin)
			authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return grants, nil }))
			h(c)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), redactionSecretMark)
			assert.Contains(t, w.Body.String(), `"slug":"agent"`)
			bodies = append(bodies, w.Body.String())
		}
		return bodies
	}
	all := []authz.Permission{authz.Read("agents"), authz.Read("apps"), authz.Read("llms"), authz.Read("tools"), authz.Read("datasources")}

	place(w2, w1)
	for _, body := range read(all...) {
		assert.Contains(t, body, `"app_hidden":true`)
		for _, s := range []string{`"app":`, `"name":"gpt"`, "Weather", "Manual"} {
			assert.NotContains(t, body, s, "hidden App")
		}
	}

	place(w1, w2)
	for _, body := range read(authz.Read("agents"), authz.Read("apps")) {
		assert.Contains(t, body, "agent-app")
		assert.Contains(t, body, `"llms":[]`)
		assert.Contains(t, body, `"tools":[]`)
		assert.Contains(t, body, `"datasources":[]`)
	}
	for _, body := range read(authz.Read("agents"), authz.Read("apps"), authz.Read("tools")) {
		assert.Contains(t, body, "Weather")
		assert.NotContains(t, body, `"name":"gpt"`)
		assert.NotContains(t, body, "Manual")
	}
	for _, body := range read(all...) {
		assert.Contains(t, body, `"name":"gpt"`)
		assert.Contains(t, body, "Weather")
		assert.Contains(t, body, "Manual")
	}
}

// The list runs the same number of queries for one agent as for many.
func TestListAgents_QueryCount(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	db := a.service.DB
	plugin, app, _ := seedAgentResources(t, db)
	queries := 0
	count := func(*gorm.DB) { queries++ }
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:count_query", count))
	require.NoError(t, db.Callback().Row().After("gorm:row").Register("test:count_row", count))

	// The queries of the handler alone: the middleware's vary with caches.
	list := func() (int, int) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
		c.Set(authzGatedKey, true)
		c.Set("user", admin)
		authz.WithContext(c, authz.NewContext(admin.ID, false, func() (authz.Set, error) {
			return authz.NewSet(authz.Read("agents"), authz.Read("apps"), authz.Read("llms"), authz.Read("tools"), authz.Read("datasources")), nil
		}))
		queries = 0
		a.HandleListAgents(c)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var got struct{ Data []agentDoc }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		for _, d := range got.Data {
			require.NotNil(t, d.App)
			assert.Len(t, d.App.LLMs, 1)
		}
		return queries, len(got.Data)
	}
	list() // warm any lazily loaded settings
	one, n := list()
	require.Equal(t, 1, n)
	require.NotZero(t, one)

	var llm models.LLM
	require.NoError(t, db.First(&llm).Error)
	for i := 0; i < 5; i++ {
		other := &models.App{Name: fmt.Sprintf("app-%d", i), UserID: 1, CredentialID: app.CredentialID}
		require.NoError(t, db.Create(other).Error)
		require.NoError(t, db.Exec("INSERT INTO app_llms (app_id, llm_id) VALUES (?, ?)", other.ID, llm.ID).Error)
		require.NoError(t, db.Create(&models.AgentConfig{Name: "more", Slug: fmt.Sprintf("more-%d", i), PluginID: plugin.ID, AppID: other.ID}).Error)
	}
	many, n := list()
	require.Equal(t, 6, n)
	assert.Equal(t, one, many)
}
