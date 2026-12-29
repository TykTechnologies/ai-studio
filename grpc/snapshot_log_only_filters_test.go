package grpc

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const newEdgeCapabilities = models.EdgeCapabilityProjects + "," + models.EdgeCapabilityLogOnlyFilters

// logOnlySnapshotObjects stores an enforcing and a log-only filter, both on
// one LLM and one tool.
func logOnlySnapshotObjects(t *testing.T, db *gorm.DB) (enforce, logOnly *models.Filter) {
	t.Helper()
	enforce = &models.Filter{Name: "enforcing", Script: []byte(`output := {block: false}`)}
	logOnly = &models.Filter{Name: "trial", Script: []byte(`output := {block: true}`), Mode: models.FilterModeLogOnly}
	require.NoError(t, db.Create(enforce).Error)
	require.NoError(t, db.Create(logOnly).Error)
	llm := &models.LLM{Name: "Main", Vendor: models.OPENAI, APIKey: "k", Active: true, Filters: []*models.Filter{logOnly, enforce}}
	require.NoError(t, llm.Create(db))
	tool := &models.Tool{Name: "Fetcher", ToolType: models.ToolTypeREST, Active: true, Filters: []models.Filter{*enforce, *logOnly}}
	require.NoError(t, db.Create(tool).Error)
	return enforce, logOnly
}

func addEdge(t *testing.T, db *gorm.DB, id, namespace, status, capabilities string) *models.EdgeInstance {
	t.Helper()
	e := &models.EdgeInstance{EdgeID: id, Namespace: namespace, Status: status, SessionID: id,
		Metadata: map[string]interface{}{models.EdgeMetadataCapabilities: capabilities}}
	require.NoError(t, e.Create(db))
	return e
}

func assertLogOnlySent(t *testing.T, snap *pb.ConfigurationSnapshot, enforce, logOnly *models.Filter, sent bool) {
	t.Helper()
	require.Len(t, snap.Llms, 1)
	require.Len(t, snap.Tools, 1)
	modes := map[uint32]string{}
	for _, f := range snap.Filters {
		modes[f.Id] = f.Mode
	}
	if sent {
		assert.Equal(t, map[uint32]string{uint32(enforce.ID): "", uint32(logOnly.ID): models.FilterModeLogOnly}, modes)
		assert.Equal(t, []uint32{uint32(logOnly.ID), uint32(enforce.ID)}, snap.Llms[0].FilterIds)
		assert.ElementsMatch(t, []uint32{uint32(enforce.ID), uint32(logOnly.ID)}, snap.Tools[0].FilterIds)
		return
	}
	assert.Equal(t, map[uint32]string{uint32(enforce.ID): ""}, modes)
	assert.Equal(t, []uint32{uint32(enforce.ID)}, snap.Llms[0].FilterIds)
	assert.Equal(t, []uint32{uint32(enforce.ID)}, snap.Tools[0].FilterIds)
}

func TestSnapshotLogOnlyFilters_LeftOutWhileAnOlderEdgeWouldEnforceThem(t *testing.T) {
	for name, tc := range map[string]struct {
		namespace, status, capabilities string
		sent                            bool
	}{
		"a current edge":                         {"eu", models.EdgeStatusConnected, newEdgeCapabilities, true},
		"an older edge":                          {"eu", models.EdgeStatusConnected, models.EdgeCapabilityProjects, false},
		"an older edge that has just registered": {"eu", models.EdgeStatusRegistered, "", false},
		"an unhealthy older edge":                {"eu", models.EdgeStatusUnhealthy, "", false},
		"a disconnected older edge":              {"eu", models.EdgeStatusDisconnected, "", true},
		"an older edge of another namespace":     {"us", models.EdgeStatusConnected, "", true},
	} {
		t.Run(name, func(t *testing.T) {
			server, db := setupTestServer(t, nil)
			enforce, logOnly := logOnlySnapshotObjects(t, db)
			addEdge(t, db, "current", "eu", models.EdgeStatusConnected, newEdgeCapabilities)
			addEdge(t, db, "other", tc.namespace, tc.status, tc.capabilities)

			snap, err := server.getConfigurationSnapshot("eu")
			require.NoError(t, err)
			assertLogOnlySent(t, snap, enforce, logOnly, tc.sent)
		})
	}
}

// "", "global" and "default" are one namespace, however the edge is filed.
func TestSnapshotLogOnlyFilters_DefaultNamespaceSpellings(t *testing.T) {
	server, db := setupTestServer(t, nil)
	enforce, logOnly := logOnlySnapshotObjects(t, db)
	addEdge(t, db, "old", "default", models.EdgeStatusConnected, "")
	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	assertLogOnlySent(t, snap, enforce, logOnly, false)
}

// Once the last older edge has gone the filter is sent, though nothing in the
// configuration changed; so it is by a replica that has only just started.
func TestSnapshotLogOnlyFilters_SentOnceTheLastOlderEdgeHasGone(t *testing.T) {
	for _, restarted := range []bool{false, true} {
		server, db := setupTestServer(t, nil)
		logOnlySnapshotObjects(t, db)
		old := addEdge(t, db, "old", "eu", models.EdgeStatusConnected, "")
		current := addEdge(t, db, "current", "eu", models.EdgeStatusConnected, newEdgeCapabilities)

		stored := func() string {
			var st models.NamespaceSyncStatus
			require.NoError(t, st.GetByNamespace(db, "eu"))
			return st.ExpectedChecksum
		}
		without, err := server.getConfigurationSnapshot("eu")
		require.NoError(t, err)
		server.markEdgeInSync(current.EdgeID, without)
		server.recheckWithheldFilters()
		assert.Equal(t, without.Checksum, stored(), "still withheld")

		require.NoError(t, db.Model(old).Update("status", models.EdgeStatusDisconnected).Error)
		if restarted {
			server.logOnlyWithheld.Clear()
		}
		server.recheckWithheldFilters()
		assert.NotEqual(t, without.Checksum, stored())
		require.NoError(t, current.GetByEdgeID(db, current.EdgeID))
		assert.Equal(t, models.EdgeSyncStatusPending, current.SyncStatus, "the edge is shown to need the new configuration")
	}
}

// The hub's own registration and reload paths: an older edge never gets a
// log-only filter, even one the hub holds as disconnected or does not know.
func TestSnapshotLogOnlyFilters_NeverHandedToAnOlderEdge(t *testing.T) {
	server, db := setupTestServer(t, nil)
	enforce, logOnly := logOnlySnapshotObjects(t, db)

	resp, err := server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "current", Version: "2",
		Metadata: map[string]string{models.EdgeMetadataCapabilities: newEdgeCapabilities}})
	require.NoError(t, err)
	assertLogOnlySent(t, resp.InitialConfig, enforce, logOnly, true)

	for _, id := range []string{"old", "unknown"} {
		if id == "old" {
			addEdge(t, db, id, "default", models.EdgeStatusDisconnected, models.EdgeCapabilityProjects)
		}
		snap, err := server.GetFullConfiguration(edgeCtx("default"), &pb.ConfigurationRequest{EdgeId: id})
		require.NoError(t, err)
		assertLogOnlySent(t, snap, enforce, logOnly, false)
		assert.NotEmpty(t, snap.Checksum)
		assert.NotEqual(t, resp.InitialConfig.Checksum, snap.Checksum)
	}
	snap, err := server.GetFullConfiguration(edgeCtx("default"), &pb.ConfigurationRequest{EdgeId: "current"})
	require.NoError(t, err)
	assertLogOnlySent(t, snap, enforce, logOnly, true)

	resp, err = server.RegisterEdge(edgeCtx("default"), &pb.EdgeRegistrationRequest{EdgeId: "old", Version: "1",
		Metadata: map[string]string{models.EdgeMetadataCapabilities: models.EdgeCapabilityProjects}})
	require.NoError(t, err)
	assertLogOnlySent(t, resp.InitialConfig, enforce, logOnly, false)
}

// The snapshot made for an older edge has a stable checksum, though its secrets
// are encrypted anew each time: the one the namespace has once that edge
// counts, so the edge is then in sync with what it holds.
func TestSnapshotLogOnlyFilters_OlderEdgesChecksumIsStable(t *testing.T) {
	server, db := setupTestServer(t, nil)
	enforce, logOnly := logOnlySnapshotObjects(t, db)
	old := addEdge(t, db, "old", "default", models.EdgeStatusDisconnected, models.EdgeCapabilityProjects)
	fetch := func() *pb.ConfigurationSnapshot {
		snap, err := server.GetFullConfiguration(edgeCtx("default"), &pb.ConfigurationRequest{EdgeId: "old"})
		require.NoError(t, err)
		assertLogOnlySent(t, snap, enforce, logOnly, false)
		require.NotEmpty(t, snap.Llms[0].ApiKeyEncrypted)
		return snap
	}
	expected := func() string {
		var sync models.NamespaceSyncStatus
		require.NoError(t, sync.GetByNamespace(db, "default"))
		return sync.ExpectedChecksum
	}
	first, second := fetch(), fetch()
	assert.NotEqual(t, first.Llms[0].ApiKeyEncrypted, second.Llms[0].ApiKeyEncrypted)
	assert.Equal(t, first.Checksum, second.Checksum)
	assert.NotEqual(t, first.Checksum, expected(), "the other edges keep the log-only filter")

	require.NoError(t, db.Model(old).Update("status", models.EdgeStatusConnected).Error)
	_, err := server.checksummedSnapshot("default")
	require.NoError(t, err)
	assert.Equal(t, first.Checksum, expected())
}

// An upgrade marks no edge pending: a configuration without log-only filters
// has the checksum it had before the mode existed.
func TestSnapshotLogOnlyFilters_EnforcingFilterCarriesNoMode(t *testing.T) {
	server, db := setupTestServer(t, nil)
	require.NoError(t, db.Create(&models.Filter{Name: "f", Script: []byte(`output := {block: false}`), Mode: models.FilterModeEnforce}).Error)
	snap, err := server.getConfigurationSnapshot("")
	require.NoError(t, err)
	require.Len(t, snap.Filters, 1)
	assert.Empty(t, snap.Filters[0].Mode)
}
