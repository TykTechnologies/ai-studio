package services

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credsync"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// syncedAfter reports whether a changes-only credential sync brings the App
// after change, made an hour after the last one to the App.
func syncedAfter(t *testing.T, db *gorm.DB, appID uint, change func() error) *models.App {
	t.Helper()
	old := time.Now().Add(-time.Hour)
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", appID).UpdateColumn("updated_at", old).Error)
	require.NoError(t, db.Model(&models.Credential{}).Where("1 = 1").UpdateColumn("updated_at", old).Error)
	since := time.Now().Add(-time.Minute)
	require.NoError(t, change())
	rows, err := credsync.Rows(context.Background(), db, 0, 100, &since)
	require.NoError(t, err)
	for _, r := range rows {
		if r.App != nil && r.App.ID == appID {
			return r.App
		}
	}
	return nil
}

// An edge with full credential sync gets an App's grants with the changes-only
// sync, which goes by apps.updated_at: every change of a grant must move it,
// whoever makes it, and also when there is no capability to clear.
func TestAppGrants_ComeWithTheChangesOnlySync(t *testing.T) {
	f := newDriftFixture(t, false)
	id := f.app.ID
	admin := WithCapabilityActor(f.admin.ID, true)
	llm2 := &models.LLM{Name: "claude", Vendor: "anthropic", Active: true}
	require.NoError(t, f.db.Create(llm2).Error)
	server := &models.MCPServer{Name: "Search"}
	require.NoError(t, f.db.Create(server).Error)
	model := &models.ModelRouter{Name: "Router", Slug: "router"}
	require.NoError(t, f.db.Create(model).Error)
	semantic := &models.SemanticRouter{Name: "Semantic", Slug: "semantic"}
	require.NoError(t, f.db.Create(semantic).Error)
	plugin := createTestPlugin(t, f.db, "kb")
	prt := &models.PluginResourceType{PluginID: plugin.ID, Slug: "kb", Name: "KB", AccessGrantedViaApp: true, IsActive: true}
	require.NoError(t, f.db.Create(prt).Error)
	addTool := func(opts ...AppOption) func() error {
		return func() error { _, err := f.svc.AddToolToApp(id, f.tool2.ID, opts...); return err }
	}
	setMCP := func(ids ...uint) func() error {
		return func() error { _, err := f.svc.SetAppMCPServers(id, ids, admin); return err }
	}
	setResources := func(ids ...string) func() error {
		return func() error { return f.svc.SetAppPluginResources(id, prt.ID, ids, admin) }
	}

	// (Granting again what the App has moves updated_at too: gorm's Append does.)
	// In order: each step starts from what the one before left.
	for _, c := range []struct {
		name   string
		synced bool
		change func() error
	}{
		{"a tool added", true, addTool(admin)},
		{"a tool removed", true, func() error { return f.svc.RemoveToolFromApp(id, f.tool2.ID, admin) }},
		{"a tool it does not have removed", false, func() error { return f.svc.RemoveToolFromApp(id, f.tool2.ID, admin) }},
		{"a tool added by someone else, clearing the capability", true, addTool()},
		{"a tool removed with nothing to clear", true, func() error { return f.svc.RemoveToolFromApp(id, f.tool2.ID) }},
		{"a data source added", true, func() error { return f.svc.AddDatasourceToApp(id, f.ds.ID, admin) }},
		{"a data source removed", true, func() error { return f.svc.RemoveDatasourceFromApp(id, f.ds.ID, admin) }},
		{"an LLM added", true, func() error { return f.svc.AddLLMToApp(id, llm2.ID) }},
		{"an LLM removed", true, func() error { return f.svc.RemoveLLMFromApp(id, llm2.ID) }},
		{"an MCP server added", true, setMCP(server.ID)},
		{"an MCP server removed", true, setMCP()},
		{"plugin resources set", true, setResources("a", "b")},
		{"the same plugin resources", false, setResources("b", "a")},
		{"a plugin resource removed", true, setResources("a")},
		{"every plugin resource removed", true, func() error { return f.svc.ClearAppPluginResources(id) }},
		{"none to remove", false, func() error { return f.svc.ClearAppPluginResources(id) }},
		{"routers granted", true, func() error {
			_, err := f.svc.UpdateApp(id, "Visor", "", f.writer.ID, nil, []uint{f.llm.ID}, []uint{f.tool.ID}, nil, nil, nil,
				WithModelRouters([]uint{model.ID}), WithSemanticRouters([]uint{semantic.ID}))
			return err
		}},
		{"a model router deleted", true, func() error { return model.Delete(f.db) }},
		{"a semantic router deleted", true, func() error { return semantic.Delete(f.db) }},
	} {
		if got := syncedAfter(t, f.db, id, c.change); c.synced {
			assert.NotNil(t, got, c.name)
		} else {
			assert.Nil(t, got, c.name)
		}
	}
}

// So do the details of a plugin's instance, which it keeps with the grant.
func TestAppGrants_InstanceDetailsComeWithTheChangesOnlySync(t *testing.T) {
	f := newDriftFixture(t, false)
	plugin := createTestPlugin(t, f.db, "kb")
	client := withLoadedResourcePlugin(f.svc, plugin.ID, map[string][]*pb.ResourceInstanceProto{
		"kb": {{Id: "a", Name: "A", PrivacyScore: 5, IsActive: true}}})
	prt := &models.PluginResourceType{PluginID: plugin.ID, Slug: "kb", Name: "KB", AccessGrantedViaApp: true, IsActive: true}
	require.NoError(t, f.db.Create(prt).Error)
	require.NoError(t, f.svc.SetAppPluginResources(f.app.ID, prt.ID, []string{"a"}))
	refresh := func() error { f.svc.refreshInstanceDetails("kb", "a"); return nil }

	assert.Nil(t, syncedAfter(t, f.db, f.app.ID, refresh), "nothing changed")
	for _, change := range []func(*pb.ResourceInstanceProto){
		func(i *pb.ResourceInstanceProto) { i.Name = "B" },
		func(i *pb.ResourceInstanceProto) { i.PrivacyScore = 7 },
		func(i *pb.ResourceInstanceProto) { i.Metadata = []byte(`{"k":"v"}`) },
	} {
		inst := client.instances["kb"][0]
		change(inst)
		got := syncedAfter(t, f.db, f.app.ID, refresh)
		require.NotNil(t, got, "%v", inst)
		require.Len(t, got.PluginResources, 1)
		r := got.PluginResources[0]
		assert.Equal(t, inst.Name, r.InstanceName)
		assert.EqualValues(t, inst.PrivacyScore, r.InstancePrivacyScore)
		assert.Equal(t, inst.Metadata, r.InstanceMetadata)
	}
}
