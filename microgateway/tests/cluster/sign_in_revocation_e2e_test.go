package cluster

import (
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// signInEdge is an edge with access tokens wired as cmd/microgateway does, and
// the production heartbeat: a revocation travels on the event stream.
type signInEdge struct {
	id      string
	db      *gorm.DB
	client  *edgegrpc.SimpleEdgeClient
	adapter *services.GatewayServiceAdapter
}

func startSignInEdge(t *testing.T, id, path string, fwd *forwarder) *signInEdge {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=5000"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	client := edgegrpc.NewSimpleEdgeClient(&config.Config{HubSpoke: config.HubSpokeConfig{
		Mode: "edge", ControlEndpoint: fwd.addr(), EdgeID: id,
		ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 30 * time.Second,
		SyncTimeout: 5 * time.Second, ClientToken: authToken, AllowInsecure: true,
	}}, "e2e", "hash", "now")
	syncService := services.NewEdgeSyncService(db, "")
	client.SetOnConfigChange(func(snap *pb.ConfigurationSnapshot) {
		if err := syncService.SyncConfiguration(snap); err != nil {
			t.Logf("edge %s: sync failed: %v", id, err)
		}
	})
	client.GetEventBus().Subscribe(eventbridge.OAuthTokensRevokedTopic, services.OAuthTokensRevokedHandler(db))
	e := &signInEdge{id: id, db: db, client: client}
	e.adapter = services.NewGatewayServiceAdapter(services.NewDatabaseGatewayService(db, database.NewRepository(db)),
		nil, nil, nil, nil, nil, nil, db).(*services.GatewayServiceAdapter)
	e.adapter.SetAccessTokenResolver(client)
	require.NoError(t, client.Start())
	t.Cleanup(e.stop)
	return e
}

func (e *signInEdge) stop() {
	if e.client != nil {
		_ = e.client.Stop()
		e.client = nil
		_ = database.Close(e.db)
	}
}

// holds reports whether the edge's own database has a token of the user: the
// revoked hashes are process-wide, so an edge's refusal alone does not show
// that this edge of the test heard of the revocation.
func (e *signInEdge) holds(userID uint) bool {
	var n int64
	return e.db.Unscoped().Model(&database.AccessTokenEdge{}).Where("user_id = ?", userID).Count(&n).Error != nil || n > 0
}

func (e *signInEdge) serves(token string) bool {
	_, err := e.adapter.GetValidAccessTokenByToken(token)
	return err == nil
}

// signIn creates a user with an App and a sign-in token for it.
func signIn(t *testing.T, db *gorm.DB, name string) (*models.User, *models.App, string) {
	t.Helper()
	user := &models.User{Email: name + "@example.test", Name: name}
	require.NoError(t, db.Create(user).Error)
	cred := &models.Credential{KeyID: name + "-key-id", Secret: name + "-secret-0123456789abcdef0123456789abcdef", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: name, UserID: user.ID, IsActive: true, CredentialID: cred.ID}
	require.NoError(t, db.Create(app).Error)
	client := &models.OAuthClient{ClientID: "client-" + name, ClientName: name, ClientSecret: "x", UserID: &user.ID, Scope: "mcp"}
	require.NoError(t, db.Create(client).Error)
	row, token, err := coresvc.NewAccessTokenService(db).CreateAccessToken(coresvc.CreateAccessTokenArgs{
		ClientID: client.ClientID, UserID: user.ID, AppID: &app.ID, Scope: "mcp", ExpiresIn: time.Hour})
	require.NoError(t, err)
	require.NoError(t, db.Model(row).Update("agent_type", "claude-code").Error)
	return user, app, token
}

// A token revoked after an edge has taken the snapshot of its registration
// and before its event stream is open is in neither the edge's next event
// nor any heartbeat: the edge must ask about the tokens it holds (znqr.42).
func TestE2E_RevocationBetweenSnapshotAndStream(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		a := startReplica(t, sdb, "node-a")
		user, _, revoked := signIn(t, a.db, "revoked")
		_, _, live := signIn(t, a.db, "live")
		fwd := newForwarder(t, a.addr)
		e := startSignInEdge(t, "edge-gap", filepath.Join(t.TempDir(), "edge.db"), fwd)
		waitOwner(t, a.db, "edge-gap", "node-a")
		require.True(t, e.serves(revoked))
		require.True(t, e.serves(live))

		// Runs when the hub has answered the registration, before the edge
		// stores its snapshot and opens the stream.
		var registered atomic.Bool
		var start time.Time
		e.client.AddRegisteredHook(func() {
			if registered.Swap(true) {
				return
			}
			start = time.Now()
			_, err := studioService(a).SetUserDisabled(0, user.ID, true)
			assert.NoError(t, err)
		})
		fwd.cut()
		require.Eventually(t, func() bool { return registered.Load() && e.client.ControlLink().Connected }, 10*time.Second, 10*time.Millisecond)
		var n int64
		require.NoError(t, a.db.Model(&models.AccessToken{}).Where("user_id = ?", user.ID).Count(&n).Error)
		require.Zero(t, n, "revoked on the hub")
		require.Eventually(t, func() bool { return !e.serves(revoked) }, 5*time.Second, 20*time.Millisecond,
			"the edge still serves the revoked token")
		t.Logf("%s: refused %s after the revocation", sdb.name, time.Since(start).Round(time.Millisecond))
		assert.True(t, e.serves(live))
	})
}

// A user suspended or an App deactivated in Studio: their sign-in tokens are
// refused on both edges within 30 seconds, and stay refused on an edge that
// was down meanwhile, from its first request after the restart (znqr.42).
func TestE2E_SignInTokenRevocationWithin30s(t *testing.T) {
	const bound = 30 * time.Second
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			// The changes go through replica B; the edges are held by A.
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		svc := studioService(writer)
		suspend := func(u *models.User, _ *models.App) error {
			_, err := svc.SetUserDisabled(0, u.ID, true)
			return err
		}
		deactivate := func(_ *models.User, app *models.App) error {
			_, err := svc.SetAppActive(app.ID, false, 0)
			return err
		}
		type subject struct {
			user  *models.User
			app   *models.App
			token string
		}
		subjects := map[string]subject{}
		for _, name := range []string{"live", "suspended", "deactivated", "suspended-down", "deactivated-down"} {
			u, app, token := signIn(t, a.db, name)
			subjects[name] = subject{u, app, token}
		}
		fwd := newForwarder(t, a.addr)
		path := filepath.Join(t.TempDir(), "edge-2.db")
		one := startSignInEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		two := startSignInEdge(t, "edge-2", path, fwd)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		for name, s := range subjects {
			for _, e := range []*signInEdge{one, two} {
				require.True(t, e.serves(s.token), "%s on %s before any change", name, e.id)
			}
		}

		for _, c := range []struct {
			name   string
			change func(*models.User, *models.App) error
		}{{"suspended", suspend}, {"deactivated", deactivate}} {
			s, start := subjects[c.name], time.Now()
			require.NoError(t, c.change(s.user, s.app))
			for _, e := range []*signInEdge{one, two} {
				require.Eventually(t, func() bool { return !e.serves(s.token) && !e.holds(s.user.ID) }, time.Until(start.Add(bound)), 10*time.Millisecond,
					"%s: %s still serves the token", c.name, e.id)
			}
			t.Logf("%s: %s: refused on both edges %s after the change", sdb.name, c.name, time.Since(start).Round(time.Millisecond))
		}

		// Both edges are down: nothing in this process hears of the events.
		one.stop()
		two.stop()
		require.NoError(t, suspend(subjects["suspended-down"].user, nil))
		require.NoError(t, deactivate(nil, subjects["deactivated-down"].app))
		two = startSignInEdge(t, "edge-2", path, fwd)
		for name, s := range subjects {
			assert.Equal(t, name == "live", two.serves(s.token), "%s on the restarted edge", name)
			assert.Equal(t, name == "live", two.holds(s.user.ID), "%s's token on the restarted edge", name)
		}
	})
}

// readEntitlements answers from the database, and false when it cannot be
// read, as the Enterprise service does for a namespace.
type readEntitlements struct{ entitlements.Service }

func (readEntitlements) IsNamespaceLicensed(db *gorm.DB, _ string) bool {
	var n int64
	return db.Model(&models.LicensedNamespace{}).Count(&n).Error == nil
}

// The hub's database fails while it checks a token an edge holds: whichever
// query fails, the edge keeps the token and serves it, and a token revoked
// meanwhile is refused at a check after the fault (znqr.343).
func TestE2E_HubDatabaseFailsDuringTokenCheck(t *testing.T) {
	for _, table := range []string{"licensed_namespaces", "access_tokens", "users"} {
		t.Run(table, func(t *testing.T) {
			forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
				a := startReplica(t, sdb, "node-a")
				a.server.SetEntitlements(readEntitlements{entitlements.NewCommunityService()})
				_, _, live := signIn(t, a.db, "live")
				user, _, revoked := signIn(t, a.db, "revoked")
				fwd := newForwarder(t, a.addr)
				e := startSignInEdge(t, "edge-fault", filepath.Join(t.TempDir(), "edge.db"), fwd)
				waitOwner(t, a.db, "edge-fault", "node-a")
				require.True(t, e.holds(user.ID))

				require.NoError(t, a.db.Migrator().RenameTable(table, table+"_away"))
				for range 3 {
					require.True(t, e.serves(live))
					require.True(t, e.serves(revoked))
				}
				require.True(t, e.holds(user.ID))
				require.NoError(t, a.db.Migrator().RenameTable(table+"_away", table))

				// Without an event; a new stream ends the pause.
				require.NoError(t, a.db.Unscoped().Where("user_id = ?", user.ID).Delete(&models.AccessToken{}).Error)
				fwd.cut()
				require.Eventually(t, func() bool { return !e.serves(revoked) }, 10*time.Second, 20*time.Millisecond)
				assert.True(t, e.serves(live))
			})
		})
	}
}
