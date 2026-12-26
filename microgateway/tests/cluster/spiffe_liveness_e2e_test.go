//go:build !enterprise

package cluster

import (
	"context"
	"crypto/x509"
	"errors"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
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
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// svidValidator stands in for the Enterprise validator: the credential is
// the SPIFFE ID of a JWT-SVID that checks out, or a certificate with it.
type svidValidator struct{}

func (svidValidator) Update(tokenauth.Config) {}

func (svidValidator) Validate(_ context.Context, credential string, _ []uint) (*tokenauth.Result, error) {
	id := strings.TrimPrefix(credential, "Bearer ")
	return &tokenauth.Result{TrustDomainID: 1, SPIFFEID: id, Actor: id, Identity: &authidentity.IdentityContext{
		CredentialType: authidentity.CredentialSVIDJWT,
		Actor:          &authidentity.Principal{Issuer: "spiffe://example.org", ID: id, Verification: authidentity.VerificationVerified},
	}}, nil
}

func (v svidValidator) ValidateCertificate(ctx context.Context, chain []*x509.Certificate) (*tokenauth.Result, error) {
	res, err := v.Validate(ctx, chain[0].URIs[0].String(), nil)
	if err == nil {
		res.Identity.CredentialType = authidentity.CredentialSVIDX509
	}
	return res, err
}

// spiffeEdge is an edge as cmd/microgateway wires it for tokens.
type spiffeEdge struct {
	db     *gorm.DB
	client *edgegrpc.SimpleEdgeClient
	auth   *services.TokenAuthenticator
	store  *services.TokenBindingStore
	// last is the last snapshot sent, written on the client's goroutines.
	last atomic.Pointer[pb.ConfigurationSnapshot]
}

func startSPIFFEEdge(t *testing.T, addr string) *spiffeEdge {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "edge.db")+edgeDBOptions), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, database.EnsureConfigGenerationCallbacks(db)) // as Connect does
	require.NoError(t, services.PersistAppliedSnapshots(db, encryptionKey))
	e := &spiffeEdge{db: db}
	e.store, err = services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(e.store.Close)
	e.auth = services.NewTokenAuthenticator(db, services.NewCryptoService(encryptionKey).Decrypt, e.store)
	e.client = edgegrpc.NewSimpleEdgeClient(&config.Config{Security: config.SecurityConfig{EncryptionKey: encryptionKey}, HubSpoke: config.HubSpokeConfig{
		Mode: "edge", EdgeID: "edge-1", ControlEndpoints: []string{addr}, ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 300 * time.Millisecond,
		SyncTimeout: 5 * time.Second, ClientToken: authToken, AllowInsecure: true}}, "e2e", "hash", "now")
	syncService := services.NewEdgeSyncService(db, "")
	// The client may still be reconnecting when it is stopped, and must not
	// touch t after the test.
	var stopped atomic.Bool
	e.client.SetOnConfigChange(func(snap *pb.ConfigurationSnapshot) {
		if stopped.Load() {
			return
		}
		e.last.Store(snap)
		if err := syncService.SyncConfiguration(snap); err != nil && !stopped.Load() {
			t.Errorf("sync: %v", err)
		}
	})
	e.client.SetTokenBindings(e.store)
	require.NoError(t, e.client.Start())
	t.Cleanup(func() {
		stopped.Store(true)
		_ = e.client.Stop()
		e.store.Close()
		_ = database.Close(db)
	})
	return e
}

// authenticate returns what id is answered with a JWT-SVID (token) and with an
// X.509-SVID (cert).
func (e *spiffeEdge) authenticate(id string) (token, cert error) {
	_, token = e.auth.Authenticate(context.Background(), "Bearer "+id, services.EndpointTokenAuthSetting{})
	u, err := url.Parse(id)
	if err != nil {
		return token, err
	}
	_, cert = e.auth.AuthenticateCertificate(context.Background(), []*x509.Certificate{{URIs: []*url.URL{u}}}, services.EndpointTokenAuthSetting{})
	return token, cert
}

func agentSuspended(err error) bool {
	var refused *authidentity.Error
	return errors.As(err, &refused) && refused.Code == authidentity.ErrAgentSuspended
}

func (e *spiffeEdge) servesBoth(id string) bool {
	token, cert := e.authenticate(id)
	return token == nil && cert == nil
}

func (e *spiffeEdge) servesNeither(id string) bool {
	token, cert := e.authenticate(id)
	return token != nil && cert != nil
}

// TAS-84 znqr.401: what ends a token client's access ends a workload's as
// fast, over a real control stream and without a push of the configuration:
// its agent deleted, also one suspended before, or switched off, its
// credential or owner disabled, its binding removed, its trust domain
// disabled or deleted. And an edge restarted without its control plane goes by
// the bindings it was sent last, over its older snapshot.
func TestE2E_SPIFFEAccessEndsWithoutAPush(t *testing.T) {
	tokenauth.Register(func() tokenauth.Validator { return svidValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		t.Cleanup(services.ForgetAgents)
		// As pkg/studio does at start: without it a switched-off credential
		// raises no event.
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		a := startReplica(t, sdb, "node-a")
		bus := a.server.GetEventBus()
		events := coresvc.NewSystemEventEmitter(bus, "control")
		svc := &coresvc.Service{DB: a.db, EventBus: bus, SystemEvents: events}
		admin := &models.User{Email: "admin@example.com", Name: "admin", IsAdmin: true}
		require.NoError(t, a.db.Create(admin).Error)
		domains := map[string]*models.SPIFFETrustDomain{}
		for _, name := range []string{"example.org", "off.example", "gone.example"} {
			d := &models.SPIFFETrustDomain{Name: name, TrustDomain: name, Audiences: []string{"gw"}, StaticBundle: "{}", Enabled: true}
			require.NoError(t, a.db.Create(d).Error)
			domains[name] = d
		}

		cases := map[string]func(app *models.App, owner *models.User, b *models.AppTokenBinding) error{
			"deleted":                 func(app *models.App, _ *models.User, _ *models.AppTokenBinding) error { return svc.DeleteApp(app.ID) },
			"suspended, then deleted": nil, // below
			"revoked, then deleted":   nil,
			"switched off": func(app *models.App, _ *models.User, _ *models.AppTokenBinding) error {
				_, err := svc.SetAppActive(app.ID, false, admin.ID)
				return err
			},
			"its credential switched off": func(app *models.App, _ *models.User, _ *models.AppTokenBinding) error {
				return svc.DeactivateAppCredential(app.ID)
			},
			"its owner disabled": func(_ *models.App, owner *models.User, _ *models.AppTokenBinding) error {
				_, err := svc.SetUserDisabled(admin.ID, owner.ID, true)
				return err
			},
			"its binding removed": func(app *models.App, _ *models.User, b *models.AppTokenBinding) error {
				return svc.DeleteAppBinding(app.ID, b.ID, admin.ID)
			},
			"its trust domain disabled": func(*models.App, *models.User, *models.AppTokenBinding) error {
				d := domains["off.example"]
				err := a.db.Model(d).Update("enabled", false).Error
				events.EmitTokenAuthChanged("spiffe_trust_domain", d.ID, admin.ID)
				return err
			},
			"its trust domain deleted": func(*models.App, *models.User, *models.AppTokenBinding) error {
				d := domains["gone.example"]
				err := a.db.Delete(d).Error
				events.EmitTokenAuthChanged("spiffe_trust_domain", d.ID, admin.ID)
				return err
			},
			"untouched": nil,
		}
		for name, status := range map[string]string{"suspended, then deleted": models.AgentStatusSuspended, "revoked, then deleted": models.AgentStatusRevoked} {
			cases[name] = func(app *models.App, _ *models.User, _ *models.AppTokenBinding) error {
				if _, err := svc.SetAgentStatus(app.ID, status, admin.ID); err != nil {
					return err
				}
				return svc.DeleteApp(app.ID)
			}
		}
		type agent struct {
			app     *models.App
			owner   *models.User
			binding *models.AppTokenBinding
		}
		agents := map[string]agent{}
		for name := range cases {
			slug := strings.NewReplacer(" ", "-", ",", "").Replace(name)
			domain := map[string]string{"its trust domain disabled": "off.example", "its trust domain deleted": "gone.example"}[name]
			if domain == "" {
				domain = "example.org"
			}
			owner := &models.User{Email: slug + "@example.com", Name: slug}
			require.NoError(t, a.db.Create(owner).Error)
			app := hubKey(t, a.db, slug, "key-"+slug+"-0123456789abcdef0123456789abcdef", true)
			require.NoError(t, a.db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive, "user_id": owner.ID}).Error)
			b := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://" + domain + "/" + slug, ApprovalStatus: models.TokenBindingApproved}
			require.NoError(t, a.db.Create(b).Error)
			agents[name] = agent{app, owner, b}
		}

		edge := startSPIFFEEdge(t, newForwarder(t, a.addr).addr())
		waitOwner(t, a.db, "edge-1", "node-a")
		for name, ag := range agents {
			require.True(t, assertEventually401(func() bool { return edge.servesBoth(ag.binding.ClientID) }), "%s: before", name)
		}
		pushed := edge.last.Load().Version

		start := time.Now()
		for name, change := range cases {
			if change != nil {
				require.NoError(t, change(agents[name].app, agents[name].owner, agents[name].binding), name)
			}
		}
		check := func(when string) {
			t.Helper()
			for name, ag := range agents {
				if cases[name] == nil {
					assert.True(t, edge.servesBoth(ag.binding.ClientID), "%s, %s", when, name)
					continue
				}
				assert.True(t, assertEventually401(func() bool { return edge.servesNeither(ag.binding.ClientID) }), "%s, %s", when, name)
				// An agent that is there and switched off gets the answer its
				// token client gets, whichever way it was switched off (znqr.428).
				if slices.Contains([]string{"switched off", "its credential switched off", "its owner disabled"}, name) {
					assert.True(t, assertEventually401(func() bool {
						token, cert := edge.authenticate(ag.binding.ClientID)
						return agentSuspended(token) && agentSuspended(cert)
					}), "%s, %s: agent_suspended", when, name)
				}
			}
		}
		check("changed")
		t.Logf("%s: refused %s after the changes", sdb.name, time.Since(start).Round(time.Millisecond))
		assert.Equal(t, pushed, edge.last.Load().Version, "the configuration was not pushed")

		// Restarted without the control plane: the stored snapshot, from
		// before the changes, has every agent and binding.
		require.NoError(t, edge.client.Stop())
		edge.store.Close()
		services.ForgetAgents()
		var err error
		edge.store, err = services.NewTokenBindingStore(edge.db)
		require.NoError(t, err)
		t.Cleanup(edge.store.Close)
		edge.auth = services.NewTokenAuthenticator(edge.db, services.NewCryptoService(encryptionKey).Decrypt, edge.store)
		require.NoError(t, services.NewEdgeSyncService(edge.db, "").SyncConfiguration(edge.last.Load()))
		check("restarted")
	})
}

// countingResolver counts what the control plane is asked.
type countingResolver struct {
	services.TokenClientResolver
	asked atomic.Int32
}

func (c *countingResolver) ProvisionTokenClient(ctx context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	c.asked.Add(1)
	return c.TokenClientResolver.ProvisionTokenClient(ctx, req)
}

// TAS-84 znqr.575: an agent approved after the edge's last configuration push
// is served on the first request with either SVID, without a push: the edge
// gets its App from the control plane, which it asks once.
func TestE2E_ApprovedSPIFFEAgentIsServedWithoutAPush(t *testing.T) {
	tokenauth.Register(func() tokenauth.Validator { return svidValidator{} })
	t.Cleanup(func() { tokenauth.Register(nil) })
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		t.Cleanup(services.ForgetAgents)
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		a := startReplica(t, sdb, "node-a")
		bus := a.server.GetEventBus()
		svc := &coresvc.Service{DB: a.db, EventBus: bus, SystemEvents: coresvc.NewSystemEventEmitter(bus, "control")}
		admin := &models.User{Email: "admin@example.com", Name: "admin", IsAdmin: true}
		require.NoError(t, a.db.Create(admin).Error)
		require.NoError(t, a.db.Create(&models.SPIFFETrustDomain{Name: "example.org", TrustDomain: "example.org", Audiences: []string{"gw"}, StaticBundle: "{}", Enabled: true}).Error)

		fwd := newForwarder(t, a.addr)
		edge := startSPIFFEEdge(t, fwd.addr())
		hub := &countingResolver{TokenClientResolver: edge.client}
		edge.auth.SetTokenClientResolver(hub)
		waitOwner(t, a.db, "edge-1", "node-a")
		require.True(t, assertEventually401(func() bool { return edge.last.Load() != nil }))
		pushed := edge.last.Load().Version

		approve := func(name string) string {
			t.Helper()
			app := hubKey(t, a.db, name, "key-"+name+"-0123456789abcdef0123456789abcdef", false)
			require.NoError(t, a.db.Model(app).UpdateColumns(map[string]any{"kind": models.AppKindAgent, "agent_status": models.AgentStatusActive,
				"is_active": false, "user_id": admin.ID}).Error)
			_, _, err := svc.SetAppGovernanceState(app.ID, nil, map[string]string{coresvc.TokenClientPendingApprovalFlag: coresvc.TokenClientPendingApprovalValue}, "registered", "portal")
			require.NoError(t, err)
			require.NoError(t, svc.MarkPortalAgentRegistered(app.ID, "registered", "portal"))
			id := "spiffe://example.org/" + name
			require.NoError(t, a.db.Create(&models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingSPIFFE, ClientID: id, ApprovalStatus: models.TokenBindingPending}).Error)
			assert.True(t, edge.servesNeither(id), "%s: awaits approval", name)
			_, err = svc.ApproveTokenBinding(app.ID, admin.ID)
			require.NoError(t, err)
			return id
		}

		start := time.Now()
		first := approve("first")
		require.True(t, assertEventually401(func() bool { return edge.servesBoth(first) }), "approved")
		t.Logf("%s: served %s after the approval", sdb.name, time.Since(start).Round(time.Millisecond))
		assert.Equal(t, pushed, edge.last.Load().Version, "the configuration was not pushed")
		assert.True(t, edge.servesNeither("spiffe://example.org/stranger"))
		assert.EqualValues(t, 1, hub.asked.Load())
	})
}

func assertEventually401(cond func() bool) bool {
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return true
		}
	}
	return cond()
}
