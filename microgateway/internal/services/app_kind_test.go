package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"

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
// kind, and an older control plane, which sends none, clears it.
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
				assert.Empty(t, servedKind(t, db, 10), "an older control plane says nothing")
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

// A plugin that stores an App says nothing of its kind: the App's key is no
// longer a user's.
func TestStoreApp_ResetsTheKind(t *testing.T) {
	db, server := setupStoreAppTestDB(t)
	defer database.Close(db)
	require.NoError(t, storePulledApp(db, memberPBApp(100, models.AppKindProjectMember)))
	require.Equal(t, models.AppKindProjectMember, servedKind(t, db, 100))
	_, err := server.StoreApp(boundTo(1), &mgmtpb.StoreAppRequest{
		Context: &mgmtpb.PluginContext{PluginId: 1, MethodScope: "apps.write"},
		AppId:   100, Name: "Plugin's", IsActive: true, UserId: 5,
	})
	require.NoError(t, err)
	assert.Empty(t, servedKind(t, db, 100))
}

// A suspended or removed member's key is refused, so it names nobody.
func TestAppKind_SuspendedMemberKeyRefused(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		resetAgents(t)
		e := newSyncedEdge(t, db, 24*time.Hour)
		e.hub.apps[1] = memberPBApp(1, models.AppKindProjectMember)
		cred := SyncedCredentialUpdate{CredentialID: 11, SecretHash: e.hash(keyA), AppID: 1, Active: true, UpdatedAt: time.Now()}
		e.hub.set(cred)
		require.NoError(t, e.list.Sync(context.Background(), e.hub))
		_, err := e.h.ValidateAPIToken(keyA)
		require.NoError(t, err)

		cred.Active, cred.UpdatedAt = false, time.Now()
		e.hub.set(cred)
		require.NoError(t, e.list.Sync(context.Background(), e.hub))
		_, err = e.h.ValidateAPIToken(keyA)
		require.Error(t, err)
	})
}
