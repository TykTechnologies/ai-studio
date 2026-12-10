package services

import (
	"encoding/base64"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func retargetSpec(host string) string {
	return base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"http://` +
		host + `:8080"}],"paths":{"/x":{"get":{"operationId":"getX","responses":{"200":{"description":"ok"}}}}}}`))
}

// C-M6: which writes give an asset other hosts.
func TestInternalHostRetargeted(t *testing.T) {
	for _, tc := range []struct {
		name          string
		before, after any
		want          bool
	}{
		{"llm path only", &models.LLM{Vendor: models.OLLAMA, APIEndpoint: "http://10.0.0.5:11434"},
			&models.LLM{Vendor: models.OLLAMA, APIEndpoint: "http://10.0.0.5:11434/v1"}, false},
		{"llm host", &models.LLM{Vendor: models.OLLAMA, APIEndpoint: "http://10.0.0.5:11434"},
			&models.LLM{Vendor: models.OLLAMA, APIEndpoint: "http://10.0.0.6:11434"}, true},
		{"llm becomes vertex", &models.LLM{Vendor: models.OPENAI, APIEndpoint: "my-project:us-central1"},
			&models.LLM{Vendor: models.VERTEX, APIEndpoint: "my-project:us-central1"}, true},
		{"llm secret reference", &models.LLM{Vendor: models.OLLAMA, APIEndpoint: "$SECRET/A"},
			&models.LLM{Vendor: models.OLLAMA, APIEndpoint: "$SECRET/B"}, true},
		{"llm same secret reference", &models.LLM{Vendor: models.OLLAMA, APIEndpoint: "$SECRET/A"},
			&models.LLM{Vendor: models.OLLAMA, APIEndpoint: "$SECRET/A"}, false},
		{"tool other operation", &models.Tool{OASSpec: retargetSpec("10.0.0.5")}, &models.Tool{OASSpec: retargetSpec("10.0.0.5")}, false},
		{"tool server", &models.Tool{OASSpec: retargetSpec("10.0.0.5")}, &models.Tool{OASSpec: retargetSpec("10.0.0.6")}, true},
		{"datasource dsn database", &models.Datasource{DBConnString: "postgres://u:p@pg:5432/a"},
			&models.Datasource{DBConnString: "host=pg dbname=b"}, false},
		{"datasource dsn host", &models.Datasource{DBConnString: "postgres://u:p@pg:5432/a"},
			&models.Datasource{DBConnString: "postgres://u:p@pg2:5432/a"}, true},
		{"embedder", &models.Embedder{Endpoint: "http://ollama:11434"}, &models.Embedder{Endpoint: "http://ollama2:11434"}, true},
		{"plugin version", &models.Plugin{OCIReference: "oci://reg.internal/p:1"}, &models.Plugin{OCIReference: "oci://reg.internal/p:2"}, false},
		{"plugin registry", &models.Plugin{OCIReference: "oci://reg.internal/p:1"}, &models.Plugin{OCIReference: "oci://reg2.internal/p:1"}, true},
		{"plugin grpc host", &models.Plugin{Command: "grpc://10.0.0.5:9001"}, &models.Plugin{Command: "grpc://10.0.0.6:9001"}, true},
		{"no switch", &models.App{}, &models.App{}, false},
	} {
		assert.Equal(t, tc.want, InternalHostRetargeted(tc.before, tc.after), tc.name)
	}

	guardrail := func(endpoint string) map[string]interface{} {
		return map[string]interface{}{"provider": "http", "connection": map[string]interface{}{"endpoint": endpoint, "api_key": "$SECRET/K"}}
	}
	assert.False(t, GuardrailInternalHostRetargeted(guardrail("http://clf:9000/a"), guardrail("http://clf:9000/b")))
	assert.True(t, GuardrailInternalHostRetargeted(guardrail("http://clf:9000/a"), guardrail("http://clf2:9000/a")))
	// An endpoint reference is resolved before the exemption: another
	// reference may be another host. A key reference is not an endpoint.
	assert.True(t, GuardrailInternalHostRetargeted(guardrail("$SECRET/A"), guardrail("$SECRET/B")))
	assert.True(t, GuardrailInternalHostRetargeted(guardrail("http://clf:9000/a"), guardrail("$ENV/CLF")))
	assert.False(t, GuardrailInternalHostRetargeted(guardrail("$SECRET/A"), guardrail("$SECRET/A")))
	rotated := guardrail("$SECRET/A")
	rotated["connection"].(map[string]interface{})["api_key"] = "$SECRET/K2"
	assert.False(t, GuardrailInternalHostRetargeted(guardrail("$SECRET/A"), rotated), "a key rotation")
}

// C-M6: UpdateLLM (used by the plugin service API, which cannot set the
// switch) clears "Allow internal host" when the LLM gets new hosts, unless
// the caller sets it again (WithAllowInternalHost, an administrator's).
func TestUpdateLLM_RetargetClearsAllowInternalHost(t *testing.T) {
	db := setupDependentsTestDB(t)
	s := NewService(db)
	llm, err := s.CreateLLM("local", "", "http://10.0.0.5:11434", 10, "", "", "", models.OLLAMA, true,
		nil, "llama3", nil, nil, nil, false, nil, nil, WithAllowInternalHost(true))
	require.NoError(t, err)
	update := func(endpoint string, opts ...LLMOption) bool {
		_, err := s.UpdateLLM(llm.ID, "local", "", endpoint, 10, "", "", "", models.OLLAMA, true,
			nil, "llama3", nil, nil, nil, "", false, nil, nil, opts...)
		require.NoError(t, err)
		got, err := s.GetLLMByID(llm.ID)
		require.NoError(t, err)
		return got.AllowInternalHost
	}
	assert.True(t, update("http://10.0.0.5:11434/v1"), "same host")
	assert.True(t, update("http://10.0.0.6:11434", WithAllowInternalHost(true)), "re-confirmed")
	assert.False(t, update("http://10.0.0.7:11434"), "new host")
}

// C-M6: a before-update object hook that gives an LLM a new endpoint clears
// its "Allow internal host" switch (and cannot set it, w4e).
func TestObjectHooks_RetargetClearsAllowInternalHost(t *testing.T) {
	db := setupDependentsTestDB(t)
	s := NewService(db)
	llm, err := s.CreateLLM("local", "", "http://10.0.0.5:11434", 10, "", "", "", models.OLLAMA, true,
		nil, "llama3", nil, nil, nil, false, nil, nil, WithAllowInternalHost(true))
	require.NoError(t, err)
	plugin := &hookPlugin{}
	withHookPlugin(t, s, plugin)
	update := func() bool {
		_, err := s.UpdateLLM(llm.ID, "local", "", "http://10.0.0.5:11434", 10, "", "", "", models.OLLAMA, true,
			nil, "llama3", nil, nil, nil, "", false, nil, nil, WithAllowInternalHost(true))
		require.NoError(t, err)
		got, err := s.GetLLMByID(llm.ID)
		require.NoError(t, err)
		return got.AllowInternalHost
	}

	plugin.modify = func(obj map[string]any) { obj["short_description"] = "by the hook" }
	assert.True(t, update(), "a hook that keeps the endpoint keeps the switch")
	plugin.modify = func(obj map[string]any) { obj["api_endpoint"] = "http://10.0.0.9:11434" }
	assert.False(t, update(), "a hook's new endpoint clears it")
}

// C-M6: an approved update submission or a rollback that gives a tool or
// datasource new hosts clears its "Allow internal host" switch; one that
// keeps them keeps it.
func TestSubmissionRetargetClearsAllowInternalHost(t *testing.T) {
	db := setupTestDBForSubmissions(t)
	s := NewService(db)
	user := createSubmissionTestUser(t, s, "contrib@test.com")
	admin := createSubmissionTestAdmin(t, s, "admin@test.com")
	approveUpdate := func(resourceType string, id uint, payload models.JSONMap) {
		sub, err := s.CreateUpdateSubmission(user.ID, resourceType, id, payload, nil, 2, "", "c@test.com", "", "", nil, "", "",
			models.SubmissionStatusSubmitted)
		require.NoError(t, err)
		_, err = s.ApproveSubmission(sub.ID, admin.ID, 2, nil, "")
		require.NoError(t, err)
	}

	t.Run("tool", func(t *testing.T) {
		sub := submitTool(t, s, user.ID, "Internal")
		approved, err := s.ApproveSubmission(sub.ID, admin.ID, 2, nil, "")
		require.NoError(t, err)
		id := *approved.ResourceID
		require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", id).Update("allow_internal_host", true).Error)
		stored := func() bool {
			tool, err := s.GetToolByID(id)
			require.NoError(t, err)
			return tool.AllowInternalHost
		}
		approveUpdate(models.SubmissionResourceTypeTool, id, models.JSONMap{"description": "edited"})
		assert.True(t, stored(), "same host")
		approveUpdate(models.SubmissionResourceTypeTool, id, models.JSONMap{"oas_spec": retargetSpec("10.0.0.6")})
		assert.False(t, stored(), "new host")

		// A rollback to the version on the old host clears it too.
		require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", id).Update("allow_internal_host", true).Error)
		versions, err := s.GetResourceVersions(models.SubmissionResourceTypeTool, id)
		require.NoError(t, err)
		var first *models.SubmissionVersion
		for i := range versions {
			if first == nil || versions[i].VersionNumber < first.VersionNumber {
				first = &versions[i]
			}
		}
		require.NotNil(t, first)
		require.NoError(t, s.RollbackResource(models.SubmissionResourceTypeTool, id, first.ID, admin.ID))
		tool, err := s.GetToolByID(id)
		require.NoError(t, err)
		require.Equal(t, base64.StdEncoding.EncodeToString([]byte(validOASSpec)), tool.OASSpec, "rolled back")
		assert.False(t, tool.AllowInternalHost, "rolled back to other hosts")
	})

	t.Run("datasource", func(t *testing.T) {
		ds, err := s.CreateDatasource("Docs", "s", "l", "", "", 2, user.ID, nil, "postgres://u:p@10.0.0.5:5432/vec", "pgvector", "", "db",
			EmbedderInput{}, true)
		require.NoError(t, err)
		on := func() {
			require.NoError(t, s.SetDatasourceAllowInternalHost(ds.ID, true))
		}
		stored := func() bool {
			got, err := s.GetDatasourceByID(ds.ID)
			require.NoError(t, err)
			return got.AllowInternalHost
		}
		on()
		approveUpdate(models.SubmissionResourceTypeDatasource, ds.ID, models.JSONMap{"short_description": "edited"})
		assert.True(t, stored(), "same host")
		approveUpdate(models.SubmissionResourceTypeDatasource, ds.ID, models.JSONMap{"db_conn_string": "postgres://u:p@10.0.0.6:5432/vec"})
		assert.False(t, stored(), "new host")
	})
}

// C-M6: UpdatePlugin (the API, the plugin management API and the
// microgateway-style callers) clears a plugin's "Allow internal host" when
// its command names other hosts, unless the request sets it again. A new
// internal host without it is refused, as on create.
func TestUpdatePlugin_RetargetClearsAllowInternalHost(t *testing.T) {
	t.Setenv("ALLOW_INTERNAL_NETWORK_ACCESS", "")
	t.Setenv("LLM_UPSTREAM_ALLOWED_INTERNAL_HOSTS", "")
	db := setupDependentsTestDB(t)
	ps := NewPluginService(db)
	plugin, err := ps.CreatePlugin(&CreatePluginRequest{Name: "internal", Command: "grpc://10.0.0.5:9001", HookType: "post_auth",
		AllowInternalHost: true})
	require.NoError(t, err)
	str := func(s string) *string { return &s }
	on := true
	stored := func() bool {
		got, err := ps.GetPlugin(plugin.ID)
		require.NoError(t, err)
		return got.AllowInternalHost
	}

	_, err = ps.UpdatePlugin(plugin.ID, &UpdatePluginRequest{Description: str("edited"), Command: str("grpc://10.0.0.5:9001")})
	require.NoError(t, err)
	assert.True(t, stored(), "same host")

	_, err = ps.UpdatePlugin(plugin.ID, &UpdatePluginRequest{Command: str("grpc://10.0.0.6:9001")})
	assert.Error(t, err, "a new internal host without the switch")
	assert.True(t, stored(), "nothing saved")

	_, err = ps.UpdatePlugin(plugin.ID, &UpdatePluginRequest{Command: str("grpc://10.0.0.6:9001"), AllowInternalHost: &on})
	require.NoError(t, err)
	assert.True(t, stored(), "re-confirmed")

	_, err = ps.UpdatePlugin(plugin.ID, &UpdatePluginRequest{Command: str("grpc://93.184.216.34:9001")})
	require.NoError(t, err)
	assert.False(t, stored(), "new host")
}
