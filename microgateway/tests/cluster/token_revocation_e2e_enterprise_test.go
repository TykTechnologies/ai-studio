//go:build enterprise

package cluster

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"maps"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"

	// The token validator, as the enterprise microgateway main registers it.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/edge"
)

// Token revocation (TAS-51): a client whose App, key, owner, binding or
// issuer is revoked in Studio is refused by real edges, validating real
// JWTs, as fast as an App key: connected edges within about a second,
// through either replica; an edge that was disconnected as soon as it is
// back; an edge restarted after the revocation from its first request.

const revocationIssuer = "https://idp.example.test/revocation"

// revocationIDP serves one RSA key as a JWKS over TLS.
type revocationIDP struct {
	*httptest.Server
	key *rsa.PrivateKey
}

func newRevocationIDP(t *testing.T) *revocationIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p := &revocationIDP{key: key}
	b64 := base64.RawURLEncoding.EncodeToString
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(p.Close)
	return p
}

// token is a valid RS256 token for client of tenant t.
func (p *revocationIDP) token(t *testing.T, client string) string {
	t.Helper()
	return p.sign(t, client, "svc")
}

// userToken is a token user signed in to a client bound to no App.
func (p *revocationIDP) userToken(t *testing.T, user string) string {
	t.Helper()
	return p.sign(t, "coding-tool", user)
}

// sign is a valid token of client for sub, with the claims of extra as well.
func (p *revocationIDP) sign(t *testing.T, client, sub string, extra ...map[string]any) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	claims := map[string]any{"iss": revocationIssuer, "aud": "api://gw", "tid": "t", "azp": client, "sub": sub,
		"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()}
	for _, more := range extra {
		maps.Copy(claims, more)
	}
	c, _ := json.Marshal(claims)
	input := b64(h) + "." + b64(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, d[:])
	require.NoError(t, err)
	return "Bearer " + input + "." + b64(sig)
}

// tokenEdge is an edge as cmd/microgateway wires token auth: its binding
// table loaded from its database and set before the client starts, the
// snapshot's issuers installed by the edge sync, the validator fed them.
type tokenEdge struct {
	id     string
	path   string
	client *edgegrpc.SimpleEdgeClient
	auth   *services.TokenAuthenticator
	db     *gorm.DB
	store  *services.TokenBindingStore
}

func startTokenEdge(t *testing.T, id, path string, fwd *forwarder) *tokenEdge {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(path+edgeDBOptions), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db)) // as Connect does
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	cfg := &config.Config{HubSpoke: config.HubSpokeConfig{
		Mode: "edge", ControlEndpoint: fwd.addr(), EdgeID: id,
		// The production heartbeat: a revocation reaches the edges by the
		// push, not by the heartbeat's hash (the backstop).
		ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 30 * time.Second,
		SyncTimeout: 5 * time.Second, ClientToken: authToken, AllowInsecure: true,
	}}
	client := edgegrpc.NewSimpleEdgeClient(cfg, "e2e", "hash", "now")
	syncService := services.NewEdgeSyncService(db, "")
	client.SetOnConfigChange(func(snap *pb.ConfigurationSnapshot) {
		if err := syncService.SyncConfiguration(snap); err != nil {
			t.Logf("edge %s: sync failed: %v", id, err)
		}
	})
	client.SetTokenBindings(store)
	// Before the client starts: it registers callbacks on db, as opening the
	// database does in the microgateway, and the client writes to it.
	auth := services.NewTokenAuthenticator(db, services.NewCryptoService(encryptionKey).Decrypt, store)
	require.NoError(t, client.Start())
	e := &tokenEdge{id: id, path: path, client: client, db: db, auth: auth, store: store}
	t.Cleanup(e.stop)
	return e
}

func (e *tokenEdge) stop() {
	if e.client != nil {
		_ = e.client.Stop()
		e.client = nil
		e.store.Close()
		_ = database.Close(e.db)
	}
}

// accepts reports whether the edge authenticates the token.
func (e *tokenEdge) accepts(token string) bool {
	_, err := e.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
	return err == nil
}

// refusesWithin waits until every edge refuses the token, d from start
// (the change).
func refusesWithin(t *testing.T, start time.Time, d time.Duration, token, what string, edges ...*tokenEdge) {
	t.Helper()
	for _, e := range edges {
		require.Eventually(t, func() bool { return !e.accepts(token) }, time.Until(start.Add(d)), 20*time.Millisecond, "%s: edge %s still accepts the token", what, e.id)
	}
	t.Logf("%s: refused on %d edge(s) %s after the change", what, len(edges), time.Since(start).Round(time.Millisecond))
}

// revocationStudio is the Studio side: an issuer served by idp, and one
// bound client per App.
type revocationStudio struct {
	db     *gorm.DB
	issuer *models.TokenIssuer
	admin  *models.User
}

func newRevocationStudio(t *testing.T, db *gorm.DB, idp *revocationIDP) *revocationStudio {
	t.Helper()
	s := &revocationStudio{db: db}
	s.issuer = &models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: revocationIssuer, JWKSURI: idp.URL + "/keys", Audience: "api://gw",
		CABundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})), Enabled: true}
	s.issuer.ApplyDefaults()
	require.NoError(t, db.Create(s.issuer).Error)
	s.admin = &models.User{Email: "admin@example.test", Name: "Admin", IsAdmin: true}
	require.NoError(t, db.Create(s.admin).Error)
	return s
}

// bind creates an active, approved App owned by a user of its own, with an
// active key, and binds client to it.
func (s *revocationStudio) bind(t *testing.T, client string) (*models.App, *models.User) {
	t.Helper()
	owner := &models.User{Email: client + "@example.test", Name: client}
	require.NoError(t, s.db.Create(owner).Error)
	cred := &models.Credential{KeyID: client + "-key", Secret: client + "-secret-0123456789abcdef0123456789abcdef", Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: client, UserID: owner.ID, IsActive: true, CredentialID: cred.ID}
	require.NoError(t, s.db.Create(app).Error)
	require.NoError(t, s.db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: s.issuer.ID, TenantID: "t", ClientID: client, ApprovalStatus: models.TokenBindingApproved}).Error)
	return app, owner
}

// person creates a user linked to the issuer's subject name, who is a member
// of project, their default one, with key n.
func (s *revocationStudio) person(t *testing.T, project *models.Project, name string, n int) *models.User {
	t.Helper()
	app := hubKey(t, s.db, name, key(n), true)
	u := &models.User{Email: name + "@example.test", Name: name, DefaultProjectID: &project.ID}
	require.NoError(t, s.db.Create(u).Error)
	require.NoError(t, s.db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindProjectMember, "managed_by_project": true,
		"project_id": project.ID, "user_id": u.ID}).Error)
	require.NoError(t, s.db.Create(&models.ProjectMember{ProjectID: project.ID, UserID: u.ID, AppID: &app.ID, Status: models.ProjectMemberActive, JoinedAt: time.Now()}).Error)
	require.NoError(t, s.db.Create(&models.UserExternalIdentity{UserID: u.ID, IssuerID: s.issuer.ID, Subject: name,
		Source: models.ExternalIdentityLinkedByAdmin, IssuerKey: s.issuer.LinkKey()}).Error)
	return u
}

// studioWriter is replica r's Studio service, raising its events on r's
// bus (as studioService, with the system events the API raises).
func studioWriter(r *replica) *coresvc.Service {
	bus := r.server.GetEventBus()
	return &coresvc.Service{DB: r.db, EventBus: bus, SystemEvents: coresvc.NewSystemEventEmitter(bus, "control")}
}

func TestE2E_TokenRevocation(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			// The changes go through replica B; the edges are held by A.
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		studio := newRevocationStudio(t, a.db, idp)
		svc := studioWriter(writer)
		apps := map[string]*models.App{}
		owners := map[string]*models.User{}
		for _, c := range []string{"live", "deactivated", "keyless", "deleted", "owner-off", "unbound", "offline", "restarted"} {
			apps[c], owners[c] = studio.bind(t, c)
		}

		fwd := newForwarder(t, a.addr)
		one := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		two := startTokenEdge(t, "edge-2", filepath.Join(t.TempDir(), "edge-2.db"), fwd)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		for c := range apps {
			for _, e := range []*tokenEdge{one, two} {
				require.True(t, e.accepts(idp.token(t, c)), "edge %s accepts %s before any change", e.id, c)
			}
		}

		// Connected edges: refused within about a second (2 s allowed).
		revocations := []struct {
			client string
			revoke func()
		}{
			{"deactivated", func() {
				_, err := svc.SetAppActive(apps["deactivated"].ID, false, studio.admin.ID)
				require.NoError(t, err)
			}},
			{"keyless", func() { require.NoError(t, svc.DeactivateAppCredential(apps["keyless"].ID)) }},
			{"deleted", func() { require.NoError(t, svc.DeleteApp(apps["deleted"].ID)) }},
			{"owner-off", func() {
				_, err := svc.SetUserDisabled(studio.admin.ID, owners["owner-off"].ID, true)
				require.NoError(t, err)
			}},
			{"unbound", func() {
				require.NoError(t, models.DeleteAppTokenBinding(a.db, apps["unbound"].ID))
				svc.SystemEvents.EmitObjectEvent("system.token_bindings.changed", "app", "token_binding_changed", apps["unbound"].ID, studio.admin.ID, nil)
			}},
		}
		for _, r := range revocations {
			start := time.Now()
			r.revoke()
			refusesWithin(t, start, 2*time.Second, idp.token(t, r.client), sdb.name+": "+r.client+" through "+writer.id, one, two)
			require.True(t, one.accepts(idp.token(t, "live")), "other clients are unaffected")
		}

		// An edge disconnected during the change refuses the token within a
		// heartbeat of reconnecting.
		fwd.fail()
		require.Eventually(t, func() bool { return !one.client.ControlLink().Connected }, 5*time.Second, 20*time.Millisecond)
		_, err := svc.SetAppActive(apps["offline"].ID, false, studio.admin.ID)
		require.NoError(t, err)
		time.Sleep(1500 * time.Millisecond) // the push went nowhere
		require.True(t, one.accepts(idp.token(t, "offline")), "cut off, the edge still has the old table")
		fwd.setUp()
		require.Eventually(t, func() bool { return one.client.ControlLink().Connected }, 10*time.Second, 20*time.Millisecond)
		refusesWithin(t, time.Now(), 2*time.Second, idp.token(t, "offline"), sdb.name+": after reconnecting", one, two)

		// An edge restarted after a revocation made while it was down
		// refuses the token from its first request.
		two.stop()
		_, err = svc.SetAppActive(apps["restarted"].ID, false, studio.admin.ID)
		require.NoError(t, err)
		restarted := startTokenEdge(t, "edge-2", two.path, fwd)
		require.False(t, restarted.accepts(idp.token(t, "restarted")), "the first request after the restart is refused")
		require.True(t, restarted.accepts(idp.token(t, "live")), "and a live client is still served")
	})
}

// Disabling an App's owner revokes the App's key on connected edges at
// once (credential.changed), not at the edges' cache expiry: the edge held
// by replica A refuses a key it cached for ten minutes within 2 seconds of
// the owner being disabled through replica B (TAS-51 owner-disable fix).
func TestE2E_OwnerDisableRevokesTheAppKey(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		admin := &models.User{Email: "admin@example.test", Name: "Admin", IsAdmin: true}
		require.NoError(t, a.db.Create(admin).Error)
		owner := &models.User{Email: "owner@example.test", Name: "Owner"}
		require.NoError(t, a.db.Create(owner).Error)
		app := revocableKey(t, a.db, revokedKey)
		require.NoError(t, a.db.Model(app).Update("user_id", owner.ID).Error)

		fwd := newForwarder(t, a.addr)
		edge := onDemandEdge(t, "edge-1", fwd)
		waitOwner(t, a.db, "edge-1", "node-a")
		_, err := edge.ValidateAPIToken(revokedKey)
		require.NoError(t, err, "valid, and cached for ten minutes")

		start := time.Now()
		_, err = studioWriter(writer).SetUserDisabled(admin.ID, owner.ID, true)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			_, err := edge.ValidateAPIToken(revokedKey)
			return err != nil
		}, 2*time.Second, 20*time.Millisecond, "refused within 2 s of the owner being disabled")
		t.Logf("%s: key refused %s after the owner was disabled through %s", sdb.name, time.Since(start).Round(time.Millisecond), writer.id)
	})
}

// personalAccess is a projects service with personal access on.
type personalAccess struct{ project *models.Project }

func (personalAccess) RequireProject() bool      { return false }
func (personalAccess) PersonalKeysEnabled() bool { return true }
func (p personalAccess) ProjectForApp(uint) (projects.AppProject, bool) {
	return projects.AppProject{ProjectID: p.project.ID, BudgetCode: p.project.BudgetCode}, true
}

// A suspended user's own IdP token (a token linked to the user, served as the
// user's member App) is refused on both edges within 30 seconds, and on an
// edge that was down meanwhile (znqr.42).
func TestE2E_UserTokenRevocationWithin30s(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	requireSyncHandler(t)
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		project := &models.Project{Name: "fleet", BudgetCode: "BC-fleet", Status: models.ProjectStatusActive}
		a := startReplica(t, sdb, "node-a")
		a.server.SetProjects(personalAccess{project})
		writer := a
		if sdb.postgres {
			// The changes go through replica B; the edges are held by A.
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		studio := newRevocationStudio(t, a.db, idp)
		require.NoError(t, a.db.Create(project).Error)
		alice, bob := studio.person(t, project, "alice", 21), studio.person(t, project, "bob", 22)
		studio.person(t, project, "carol", 23)

		fwd := newForwarder(t, a.addr)
		one := startAgentEdge(t, "edge-1", fwd, true, time.Hour, 30*time.Second)
		cut := newForwarder(t, a.addr)
		two := startAgentEdge(t, "edge-2", cut, true, time.Hour, 30*time.Second)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		serves := func(name string) func(*agentEdge) *string {
			token := idp.userToken(t, name)
			return func(e *agentEdge) *string { return e.token(token) }
		}
		for _, name := range []string{"alice", "bob", "carol"} {
			within(t, time.Now(), sdb.name+": "+name+" before any change", nil, serves(name), one, two)
		}
		suspend := func(u *models.User) {
			_, err := studioWriter(writer).SetUserDisabled(studio.admin.ID, u.ID, true)
			require.NoError(t, err)
		}
		refused := authidentity.ErrSubjectNotProvisioned
		start := time.Now()
		suspend(alice)
		within(t, start, sdb.name+": suspended user's token", &refused, serves("alice"), one, two)

		cut.fail()
		require.Eventually(t, func() bool { return !two.client.ControlLink().Connected }, 5*time.Second, 20*time.Millisecond)
		suspend(bob)
		require.Nil(t, serves("bob")(two), "cut off, the edge cannot know")
		cut.setUp()
		within(t, time.Now(), sdb.name+": after reconnecting", &refused, serves("bob"), two)
		require.Nil(t, serves("carol")(two), "other users are unaffected")
	})
}
