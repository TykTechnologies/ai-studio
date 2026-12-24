package services

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	mgmtpb "github.com/TykTechnologies/midsommar/v2/proto/microgateway_management"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The kind the control plane sent decides whether an App's own key is a
// user's (rule R7): only project_member makes it one, and only on positive
// evidence.

func memberPBApp(id uint32, kind string) *pb.AppConfig {
	app := pbApp(id, "member", true)
	app.UserId, app.ManagedByProject, app.Kind = 118, true, kind
	return app
}

// servedKind is the kind the shared proxy sees.
func servedKind(t *testing.T, db *gorm.DB, id uint) string {
	t.Helper()
	var app database.App
	require.NoError(t, db.First(&app, id).Error)
	m := (&GatewayServiceAdapter{db: db}).convertDatabaseAppToModel(&app)
	return m.Kind
}

// Every way the control plane's App reaches the edge's database stores its
// kind, and one from an older control plane, which sends none, leaves the stored
// kind as it is: replicas of both versions serve an edge in a rolling upgrade.
func TestAppKind_StoredOnEveryPath(t *testing.T) {
	version := 0
	for name, store := range map[string]func(*testing.T, *gorm.DB, *pb.AppConfig){
		"snapshot": func(t *testing.T, db *gorm.DB, app *pb.AppConfig) {
			version++
			require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
				Version: string(rune('0' + version)), SnapshotTime: timestamppb.Now(), Apps: []*pb.AppConfig{app}}))
		},
		"pulled": func(t *testing.T, db *gorm.DB, app *pb.AppConfig) { require.NoError(t, storePulledApp(db, app)) },
		"synced": func(t *testing.T, db *gorm.DB, app *pb.AppConfig) {
			require.NoError(t, storeApps(db, []*pb.AppConfig{app}))
		},
	} {
		t.Run(name, func(t *testing.T) {
			forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
				resetAgents(t)
				// An App stored before the kind was known, then the upgraded
				// control plane's, then an older one's again.
				store(t, db, memberPBApp(10, ""))
				assert.Empty(t, servedKind(t, db, 10), "unknown: not inferred from managed_by_project")
				store(t, db, memberPBApp(10, models.AppKindProjectMember))
				assert.Equal(t, models.AppKindProjectMember, servedKind(t, db, 10))
				store(t, db, memberPBApp(10, ""))
				assert.Equal(t, models.AppKindProjectMember, servedKind(t, db, 10), "an older control plane says nothing")
				store(t, db, memberPBApp(10, models.AppKindApp))
				assert.Empty(t, servedKind(t, db, 10), "a kind it does send counts")
			})
		})
	}
}

// Only project_member reaches the proxy, and not for an App the edge knows
// to be an agent.
func TestAppKind_ServedForMembersOnly(t *testing.T) {
	conv := &GatewayServiceAdapter{}
	for _, tc := range []struct {
		kind  string
		agent bool
		want  string
	}{
		{models.AppKindProjectMember, false, models.AppKindProjectMember},
		{models.AppKindProjectMember, true, ""},
		{models.AppKindAgent, false, ""},
		{models.AppKindApp, false, ""},
		{"", false, ""},
		{"something_new", false, ""},
	} {
		m := conv.convertDatabaseAppToModel(&database.App{Kind: tc.kind, Agent: tc.agent, UserID: 118, ManagedByProject: true})
		assert.Equal(t, tc.want, m.Kind, "%+v", tc)
	}
}

// The control plane is upgraded first: the older gateway fingerprinted the
// kind without storing it. The upgraded gateway stores the App again.
func TestAppKind_StoredAfterAnOlderGatewaysFingerprint(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		app := memberPBApp(10, models.AppKindProjectMember)
		require.NoError(t, storeApps(db, []*pb.AppConfig{app}))
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(app)
		require.NoError(t, err)
		old := sha256.Sum256(b)
		require.NoError(t, db.Model(&database.SyncedAppFingerprint{}).Where("app_id = ?", 10).
			UpdateColumn("fingerprint", hex.EncodeToString(old[:])).Error)
		require.NoError(t, db.Model(&database.App{}).Where("id = ?", 10).UpdateColumn("kind", "").Error)

		require.NoError(t, storeApps(db, []*pb.AppConfig{proto.Clone(app).(*pb.AppConfig)}))
		assert.Equal(t, models.AppKindProjectMember, servedKind(t, db, 10))
	})
}

// A plugin that updates a member App leaves its kind alone, but its word does
// not make the key another user's, nor a new App's key anyone's.
func TestStoreApp_KeepsTheKind(t *testing.T) {
	db, server := setupStoreAppTestDB(t)
	defer database.Close(db)
	require.NoError(t, storePulledApp(db, memberPBApp(100, models.AppKindProjectMember)))
	store := func(app, user uint32) {
		t.Helper()
		_, err := server.StoreApp(boundTo(1), &mgmtpb.StoreAppRequest{
			Context: &mgmtpb.PluginContext{PluginId: 1, MethodScope: "apps.write"},
			AppId:   app, Name: "Plugin's", IsActive: true, UserId: user,
		})
		require.NoError(t, err)
	}
	store(100, 118)
	assert.Equal(t, models.AppKindProjectMember, servedKind(t, db, 100), "the same user's")
	store(100, 5)
	assert.Empty(t, servedKind(t, db, 100), "another user's")
	store(101, 118)
	assert.Empty(t, servedKind(t, db, 101), "a new App")
	require.NoError(t, storePulledApp(db, memberPBApp(100, models.AppKindProjectMember)))
	assert.Equal(t, models.AppKindProjectMember, servedKind(t, db, 100), "the control plane's word counts again")
}
