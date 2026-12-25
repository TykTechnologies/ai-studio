package grpc

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/guardrails"
	"github.com/TykTechnologies/midsommar/v2/guardrails/templates"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A snapshot of more Apps than a statement takes values (32,766 on SQLite,
// 65,535 on Postgres) has all of them, each once and in order, with what
// belongs to each.
func TestSnapshotOfManyApps_Postgres(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		server, db := setupTestServer(t, nil)
		testSnapshotOfManyApps(t, server, db, 32_800)
	})
	t.Run("postgres", func(t *testing.T) {
		db := budgetSyncPostgresDB(t)
		t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", testEncryptionKey)
		require.NoError(t, models.InitModels(db))
		testSnapshotOfManyApps(t, setupControlServer(t, db), db, 65_600)
	})
}

func testSnapshotOfManyApps(t *testing.T, server *ControlServer, db *gorm.DB, n int) {
	now := time.Now()
	llm := createTestLLMs(db, "")[0]
	tool := &models.Tool{Name: "Tool", ToolType: models.ToolTypeREST, Active: true}
	require.NoError(t, db.Create(tool).Error)
	ds := &models.Datasource{Name: "Data", Active: true}
	require.NoError(t, db.Create(ds).Error)
	plugin := &models.Plugin{Name: "p", Command: "/usr/bin/p", HookType: models.HookTypeResourceProvider, IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	kind := &models.PluginResourceType{PluginID: plugin.ID, Slug: "servers", Name: "Servers", AccessGrantedViaApp: true, IsActive: true}
	require.NoError(t, db.Create(kind).Error)

	apps := make([]models.App, n)
	for i := range apps {
		apps[i] = models.App{Name: fmt.Sprintf("app-%d", i), IsActive: true, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive, GuardrailCapability: string(guardrails.CapabilityReadOnly)}
	}
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).CreateInBatches(&apps, 500).Error)
	for _, insert := range []string{
		fmt.Sprintf("INSERT INTO app_llms (app_id, llm_id) SELECT id, %d FROM apps", llm.ID),
		fmt.Sprintf("INSERT INTO app_tools (app_id, tool_id) SELECT id, %d FROM apps", tool.ID),
		fmt.Sprintf("INSERT INTO app_datasources (app_id, datasource_id) SELECT id, %d FROM apps", ds.ID),
		fmt.Sprintf("INSERT INTO app_plugin_resources (app_id, plugin_resource_type_id, instance_id) SELECT id, %d, 'srv' FROM apps", kind.ID),
	} {
		require.NoError(t, db.Exec(insert).Error)
	}
	bindings := make([]models.AppTokenBinding, n)
	for i, a := range apps {
		bindings[i] = models.AppTokenBinding{AppID: a.ID, Kind: models.AppBindingSPIFFE, ClientID: fmt.Sprintf("spiffe://example.org/%d", i), ApprovalStatus: models.TokenBindingApproved}
	}
	require.NoError(t, db.CreateInBatches(&bindings, 500).Error)
	// On the first and the last App, which are read in different batches.
	for _, a := range []models.App{apps[0], apps[n-1]} {
		tpl := &models.AppPromptTemplate{AppID: a.ID, Name: "tpl", Version: 1, Status: templates.StatusApproved, ApprovedAt: &now, ExpiresAfterDays: 30,
			Parts: []templates.Part{{Const: snapTplIntro}, {Slot: "diff"}, {Const: snapTplOutro}}}
		tpl.SetPlacement(templates.Placement{Role: templates.RoleUser}.Normalize())
		require.NoError(t, tpl.Create(db))
		createGuardrailException(t, db, a.ID, 1, string(guardrails.ChannelTextUser), guardrails.ActionLog, models.GuardrailExceptionApproved)
	}

	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.Apps, n)
	require.Len(t, snap.AgentApps, n)
	for i, a := range snap.Apps {
		id := uint32(apps[i].ID)
		if a.Id != id || len(a.LlmIds) != 1 || len(a.ToolIds) != 1 || len(a.DatasourceIds) != 1 || len(a.PluginResources) != 1 {
			t.Fatalf("App %d of the snapshot is incomplete: %v", i, a)
		}
		agent := snap.AgentApps[i]
		if agent.AppId != id || len(agent.Bindings) != 1 || agent.Bindings[0].Value != bindings[i].ClientID {
			t.Fatalf("agent %d of the snapshot is incomplete: %v", i, agent)
		}
	}
	require.Len(t, snap.PromptTemplates, 2)
	assert.Equal(t, uint32(apps[0].ID), snap.PromptTemplates[0].AppId)
	assert.Equal(t, uint32(apps[n-1].ID), snap.PromptTemplates[1].AppId)
	require.Len(t, snap.GuardrailExceptions, 2)
	assert.Equal(t, uint32(apps[0].ID), snap.GuardrailExceptions[0].AppId)
	assert.Equal(t, uint32(apps[n-1].ID), snap.GuardrailExceptions[1].AppId)
}

// A snapshot whose Apps' plugin resources, tools or datasources cannot be
// read is not sent: the Apps would go out without them.
func TestSnapshotFailsWhenAppGrantsCannotBeRead(t *testing.T) {
	for _, table := range []string{"app_plugin_resources", "plugin_resource_types"} {
		t.Run(table, func(t *testing.T) {
			server, db := setupTestServer(t, nil)
			app := createTestApps(db, "", createTestLLMs(db, ""))[0]
			require.NoError(t, db.Create(&models.AppPluginResource{AppID: app.ID, PluginResourceTypeID: 1, InstanceID: "srv"}).Error)
			_, err := server.getConfigurationSnapshot("")
			require.NoError(t, err)
			require.NoError(t, db.Migrator().DropTable(table))
			_, err = server.getConfigurationSnapshot("")
			require.ErrorContains(t, err, "plugin resources")
		})
	}
	// The Apps' own lists are read first, from the same tables: make only
	// the read by tool or datasource fail.
	for table, text := range map[string]string{"app_tools": "Apps' tools", "app_datasources": "Apps' datasources"} {
		t.Run(table, func(t *testing.T) {
			server, db := setupTestServer(t, nil)
			require.NoError(t, db.Create(&models.Tool{Name: "Tool", ToolType: models.ToolTypeREST, Active: true}).Error)
			require.NoError(t, db.Create(&models.Datasource{Name: "Data", Active: true}).Error)
			_, err := server.getConfigurationSnapshot("")
			require.NoError(t, err)
			require.NoError(t, db.Migrator().DropTable(table)) // no Apps, so nothing else reads it
			_, err = server.getConfigurationSnapshot("")
			require.ErrorContains(t, err, text)
		})
	}
}
