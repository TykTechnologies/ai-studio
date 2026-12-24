package grpc

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
)

// fakeProjects is a ProjectsSource with fixed settings and App projects.
type fakeProjects struct {
	require, personal bool
	apps              map[uint]projects.AppProject
}

func (f *fakeProjects) RequireProject() bool      { return f.require }
func (f *fakeProjects) PersonalKeysEnabled() bool { return f.personal }
func (f *fakeProjects) ProjectForApp(id uint) (projects.AppProject, bool) {
	p, ok := f.apps[id]
	return p, ok
}

// Edges learn the projects settings and each App's project (midsommar-clean-
// uise.12). With both settings off (the default) and Apps without a project,
// the snapshot, its checksum and every App's encoding are what they were
// before projects: no Pending churn on upgrade.
func TestSnapshot_ProjectsLeaveTheDefaultUnchanged(t *testing.T) {
	server, db := setupTestServer(t, nil)
	pid := uint(7)
	plain := &models.App{Name: "plain", IsActive: true}
	pinned := &models.App{Name: "pinned", IsActive: true, ProjectID: &pid}
	require.NoError(t, db.Create(plain).Error)
	require.NoError(t, db.Create(pinned).Error)

	before, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	beforeSum, err := ComputeSnapshotChecksum(before)
	require.NoError(t, err)
	plainBefore, err := proto.MarshalOptions{Deterministic: true}.Marshal(server.convertAppToProto(plain))
	require.NoError(t, err)

	src := &fakeProjects{apps: map[uint]projects.AppProject{
		pinned.ID: {ProjectID: pid, BudgetCode: "ENG-1", Archived: true},
	}}
	server.SetProjects(src)

	after, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assert.Nil(t, after.ProjectSettings, "both settings off: no settings in the snapshot")
	afterSum, err := ComputeSnapshotChecksum(after)
	require.NoError(t, err)
	assert.Equal(t, beforeSum, afterSum, "the default leaves the checksum unchanged")

	plainAfter, err := proto.MarshalOptions{Deterministic: true}.Marshal(server.convertAppToProto(plain))
	require.NoError(t, err)
	assert.Equal(t, plainBefore, plainAfter, "an App without a project encodes as before")

	got := server.convertAppToProto(pinned)
	assert.Equal(t, uint32(pid), got.ProjectId)
	assert.Equal(t, "ENG-1", got.ProjectCode)
	assert.True(t, got.ProjectArchived)
	assert.False(t, got.ManagedByProject, "a pinned App is not a member App")
	pinned.ManagedByProject = true
	assert.True(t, server.convertAppToProto(pinned).ManagedByProject, "a member App says so, for the edge's archived check")
	pinned.ManagedByProject = false
	for _, a := range after.Apps {
		if a.Id == uint32(pinned.ID) {
			assert.Equal(t, "ENG-1", a.ProjectCode, "the snapshot's App carries its project")
		}
	}

	// A setting turned on reaches edges and changes the checksum, so edges
	// show Pending until they load it.
	src.require = true
	on, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.NotNil(t, on.ProjectSettings)
	assert.True(t, on.ProjectSettings.RequireProject)
	assert.False(t, on.ProjectSettings.PersonalKeysEnabled)
	onSum, err := ComputeSnapshotChecksum(on)
	require.NoError(t, err)
	assert.NotEqual(t, beforeSum, onSum)

	src.require, src.personal = false, true
	pk, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.NotNil(t, pk.ProjectSettings)
	assert.True(t, pk.ProjectSettings.PersonalKeysEnabled)
}

// Saving the projects settings (midsommar-clean-uise.105) reaches the
// control server's config topics: the namespace checksum is recomputed and,
// with a setting turned on, edges become Pending.
func TestProjectSettingsChangeMarksEdgesPending(t *testing.T) {
	server, db := setupTestServer(t, nil)
	src := &fakeProjects{}
	server.SetProjects(src)
	bus := eventbridge.NewBus()
	server.eventBus = bus
	server.subscribeToConfigChanges()
	emit := services.NewSystemEventEmitter(bus, "control")

	edge := models.EdgeInstance{EdgeID: "edge-projects", Namespace: models.DefaultNamespace, Status: models.EdgeStatusConnected}
	require.NoError(t, db.Create(&edge).Error)
	server.onConfigurationChanged(topicProjectSettingsChanged, eventbridge.Event{ID: "seed"})
	var status models.NamespaceSyncStatus
	require.NoError(t, status.GetByNamespace(db, models.DefaultNamespace))
	before := status.ExpectedChecksum
	syncOf := func() string {
		var e models.EdgeInstance
		require.NoError(t, db.Where("edge_id = ?", edge.EdgeID).First(&e).Error)
		return e.SyncStatus
	}
	require.NoError(t, db.Model(&models.EdgeInstance{}).Where("edge_id = ?", edge.EdgeID).Update("sync_status", models.EdgeSyncStatusInSync).Error)

	src.require = true
	emit.EmitProjectSettingsChanged(1)
	require.Eventually(t, func() bool { return syncOf() == models.EdgeSyncStatusPending }, 3*time.Second, 50*time.Millisecond,
		"turning require_project on marks the edge Pending")
	require.NoError(t, status.GetByNamespace(db, models.DefaultNamespace))
	assert.NotEqual(t, before, status.ExpectedChecksum)
}

// An App carries the agent types its project expects, in the snapshot and
// wherever one App is sent. Without the setting its encoding is as before.
func TestSetAppProject_AgentTypes(t *testing.T) {
	server, db := setupTestServer(t, nil)
	pid := uint(7)
	app := &models.App{Name: "pinned", IsActive: true, ProjectID: &pid}
	require.NoError(t, db.Create(app).Error)
	p := projects.AppProject{ProjectID: pid, BudgetCode: "ENG-1"}
	src := &fakeProjects{apps: map[uint]projects.AppProject{app.ID: p}}
	server.SetProjects(src)
	encoded := func() []byte {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(server.convertAppToProto(app))
		require.NoError(t, err)
		return b
	}
	before := encoded()
	p.AgentTypes.Action = models.ProjectAgentTypeFlag // every project has an action
	src.apps[app.ID] = p
	assert.Equal(t, before, encoded(), "no list: nothing is sent")

	p.AgentTypes = projects.AgentTypeRule{Expected: []string{"claude_code", "codex"}, Action: models.ProjectAgentTypeRefuse}
	src.apps[app.ID] = p
	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.Apps, 1)
	assert.Equal(t, []string{"claude_code", "codex"}, snap.Apps[0].ExpectedAgentTypes)
	assert.Equal(t, "refuse", snap.Apps[0].AgentTypeMismatchAction)
}

// The snapshot and a single App (pull on miss, credential sync) carry the
// App's kind, with or without a projects service.
func TestAppConfig_CarriesTheKind(t *testing.T) {
	server, db := setupTestServer(t, nil)
	pid := uint(7)
	apps := map[string]*models.App{
		models.AppKindApp:           {Name: "plain", IsActive: true},
		models.AppKindProjectMember: {Name: "member", IsActive: true, UserID: 118, ProjectID: &pid, ManagedByProject: true},
		models.AppKindAgent:         {Name: "bot", IsActive: true, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive},
	}
	for kind, app := range apps {
		require.NoError(t, db.Create(app).Error)
		require.Equal(t, kind, app.Kind)
	}
	check := func(t *testing.T) {
		t.Helper()
		snap, err := server.getConfigurationSnapshot("")
		require.NoError(t, err)
		sent := map[uint32]string{}
		for _, a := range snap.Apps {
			sent[a.Id] = a.Kind
		}
		for kind, app := range apps {
			assert.Equal(t, kind, sent[uint32(app.ID)], "snapshot")
			assert.Equal(t, kind, server.convertAppToProto(app).Kind, "single App")
		}
	}
	t.Run("without a projects service", check)
	server.SetProjects(&fakeProjects{apps: map[uint]projects.AppProject{apps[models.AppKindProjectMember].ID: {ProjectID: pid, BudgetCode: "ENG-1"}}})
	t.Run("with one", check)
}
