package services

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// A start from the stored configuration keeps the edge's own newer Apps,
// grants, clients and tokens, and restores the rest of the snapshot. The next
// snapshot the control plane sends is applied in full, even the same one.
//
// Only full credential sync stores changed Apps between snapshots; an edge
// that checks keys on demand stores the ones it looks up.
func TestStoredConfigurationStartKeepsNewerRows(t *testing.T) {
	for name, synced := range map[string]bool{"on demand": false, "full credential sync": true} {
		t.Run(name, func(t *testing.T) { testStoredConfigurationStart(t, synced) })
	}
}

func testStoredConfigurationStart(t *testing.T, synced bool) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		good, revoked, lookedUp := mintedToken(43301), mintedToken(43302), mintedToken(43303)
		t.Cleanup(func() { clearInstalled(t) })
		memory := revokedTokens
		t.Cleanup(func() { revokedTokens = memory })
		revokedTokens = newRevokedAccessTokens()

		at := time.Now().Add(-time.Hour)
		snap := lkgSnapshot(at, "c1")
		snap.Llms = append(snap.Llms, syncLLM(2, "smart", at.Add(-time.Hour)))
		app := func(id uint32, llms ...uint32) *pb.AppConfig {
			a := syncApp(id, llms, at.Add(-time.Hour))
			a.ToolIds = []uint32{3}
			return a
		}
		snap.Apps = []*pb.AppConfig{app(1, 1), app(2, 1), app(3, 1, 2), app(5, 1), app(6, 1)}
		snap.Tools = []*pb.ToolConfig{{Id: 3, Name: "tool", Slug: "tool", IsActive: true}}
		snap.OauthClients = []*pb.OAuthClientConfig{{Id: 1, ClientId: "cli", ClientName: "cli", CreatedAt: timestamppb.New(at), UpdatedAt: timestamppb.New(at)}}
		token := func(id uint32, value string, app uint32) *pb.AccessTokenConfig {
			return &pb.AccessTokenConfig{Id: id, TokenHash: tokenHashOf(value), ClientId: "cli", AppId: app, UserId: 7,
				ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), CreatedAt: timestamppb.New(at), UpdatedAt: timestamppb.New(at)}
		}
		snap.AccessTokens = []*pb.AccessTokenConfig{token(1, good, 1), token(2, revoked, 1)}
		require.NoError(t, persistingSync(t, db, "").SyncConfiguration(proto.Clone(snap).(*pb.ConfigurationSnapshot)))

		tokens := func() []string {
			t.Helper()
			var hashes []string
			require.NoError(t, db.Model(&database.AccessTokenEdge{}).Order("id").Pluck("token_hash", &hashes).Error)
			return hashes
		}
		active := func(id uint) bool {
			t.Helper()
			var a database.App
			require.NoError(t, db.First(&a, id).Error)
			return a.IsActive
		}
		grants := func(app uint, table, column string) []uint {
			t.Helper()
			var ids []uint
			require.NoError(t, db.Table(table).Where("app_id = ?", app).Order(column).Pluck(column, &ids).Error)
			return ids
		}

		// Changes between two snapshots, as the edge learns of them.
		OAuthTokensRevokedHandler(db)(revokedEvent(t, revoked))
		if synced {
			off, narrowed := app(2, 1), app(3, 1)
			off.IsActive = false
			require.NoError(t, storeApps(db, []*pb.AppConfig{off, narrowed}))
		}
		// In the snapshot, and no longer here: one retired, one without a row.
		require.NoError(t, db.Exec("DELETE FROM app_llms WHERE app_id IN (5, 6)").Error)
		require.NoError(t, db.Exec("DELETE FROM app_tools WHERE app_id IN (5, 6)").Error)
		require.NoError(t, db.Delete(&database.App{}, 5).Error)
		require.NoError(t, db.Unscoped().Delete(&database.App{}, 6).Error)
		_, err := (&accessTokenLookup{db: db}).store(&pb.AccessTokenValidationResponse{
			Token: token(9, lookedUp, 4), Client: snap.OauthClients[0], App: app(4, 2)})
		require.NoError(t, err)

		check := func(when string) {
			t.Helper()
			assert.Equal(t, []string{tokenHashOf(good), tokenHashOf(lookedUp)}, tokens(), when)
			a := newCachingAdapter(db)
			a.SetAccessTokenResolver(&fakeTokenHub{answer: func(string) (*pb.AccessTokenValidationResponse, error) {
				return nil, errors.New("no control plane")
			}})
			for _, token := range []string{good, lookedUp} {
				_, err := a.GetValidAccessTokenByToken(token)
				assert.NoError(t, err, when)
			}
			_, err := a.GetValidAccessTokenByToken(revoked)
			assert.Error(t, err, "%s: the revoked token", when)

			assert.True(t, active(1), when)
			assert.Equal(t, !synced, active(2), "%s: the deactivated App", when)
			llmsOfThree := []uint{1, 2}
			if synced {
				llmsOfThree = []uint{1}
			}
			assert.Equal(t, llmsOfThree, grants(3, "app_llms", "llm_id"), "%s: the withdrawn grant", when)
			var apps []uint
			require.NoError(t, db.Model(&database.App{}).Order("id").Pluck("id", &apps).Error)
			assert.Equal(t, []uint{1, 2, 3, 4}, apps, "%s: no App is created again", when)
			for _, id := range []uint{5, 6} {
				assert.Empty(t, grants(id, "app_llms", "llm_id"), "%s: App %d", when, id)
				assert.Empty(t, grants(id, "app_tools", "tool_id"), "%s: App %d", when, id)
			}
			assert.Equal(t, []uint{2}, grants(4, "app_llms", "llm_id"), when)
			for _, id := range []uint{1, 2, 3, 4} {
				assert.Equal(t, []uint{3}, grants(id, "app_tools", "tool_id"), "%s: App %d", when, id)
			}
			var clients, llms, tools int64
			require.NoError(t, db.Model(&database.OAuthClientEdge{}).Count(&clients).Error)
			require.NoError(t, db.Model(&database.LLM{}).Count(&llms).Error)
			require.NoError(t, db.Model(&database.Tool{}).Count(&tools).Error)
			assert.Equal(t, []int64{1, 2, 1}, []int64{clients, llms, tools}, when)
		}
		check("before the restart")

		// Restart without a control plane, twice: memory is gone.
		for range 2 {
			revokedTokens = newRevokedAccessTokens()
			clearInstalled(t)
			appliedSnapshots.Delete(appliedKey{db: dbKey(db), namespace: ""})
			lkg, err := LoadLastKnownGood(db, snapshotTestKey, "", 72*time.Hour, time.Now())
			require.NoError(t, err)
			KeepStoredSnapshot(db, lkg)
			require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(lkg.Snapshot))
			check("restarted")
			assert.Equal(t, 1, InstalledPromptTemplates(1), "the rest of the snapshot is back in memory")
		}

		// The control plane is back and sends the very same snapshot: it is
		// applied in full.
		require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(proto.Clone(snap).(*pb.ConfigurationSnapshot)))
		assert.True(t, active(2))
		assert.Equal(t, []uint{1, 2}, grants(3, "app_llms", "llm_id"))
		assert.True(t, slices.Contains(tokens(), tokenHashOf(revoked)), "as the control plane says")
	})
}
