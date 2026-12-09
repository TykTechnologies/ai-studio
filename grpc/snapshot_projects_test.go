package grpc

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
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
