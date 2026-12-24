//go:build enterprise

// tests/integration/client_certificate_enterprise_test.go
//
// TAS-84 znqr.65 (R10): X.509-SVIDs over mTLS on the assembled Microgateway,
// checked by the real validator against a trust domain from the snapshot.
package integration

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/sqlitedsn"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestEdge_X509SVIDs(t *testing.T) {
	const bot = "spiffe://example.org/bot"
	ca, stranger := newTestAuthority(t), newTestAuthority(t)
	certFile, keyFile := ca.serverPair(t)
	t.Cleanup(services.ForgetAgents)
	var db *gorm.DB
	var gateway *config.Config
	var held *services.TokenBindingStore
	apply := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	var snapshot *pb.ConfigurationSnapshot
	baseURL, backend := setupTrafficTestContainer(t, func(cfg *config.Config) {
		cfg.Server.TLSEnabled, cfg.Server.TLSCertPath, cfg.Server.TLSKeyPath = true, certFile, keyFile
		cfg.Server.SPIFFEX509Enabled = true
		gateway = cfg
	}, func(c *services.ServiceContainer, d *gorm.DB, llm *mgwdb.LLM, app *mgwdb.App) {
		db = d
		require.NoError(t, services.PersistAppliedSnapshots(d, lkgTrafficKey))
		store, err := services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		c.TokenBindings, held = store, store
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: 21}}}})
		created := timestamppb.New(time.Now().Add(-time.Hour))
		snapshot = &pb.ConfigurationSnapshot{
			Llms: []*pb.LLMConfig{{Id: 12, Name: "open", Slug: "open", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true}}, {Id: 11, Name: "attested", Slug: "attested", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created,
				TokenAuth:            &pb.EndpointTokenAuthConfig{Enabled: true, AllowAppKeys: true},
				IdentityRequirements: &pb.IdentityRequirements{MinAssurance: "attested"}}},
			Apps: []*pb.AppConfig{
				{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11}, CreatedAt: created, UpdatedAt: created},
				{Id: uint32(app.ID), Name: app.Name, IsActive: true, LlmIds: []uint32{11}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}},
			SpiffeTrustDomains: []*pb.SPIFFETrustDomainConfig{{Id: 3, Name: "prod", TrustDomain: "example.org", Audiences: []string{"gw"}, BundleSource: "static",
				StaticBundle: `{"keys":[{"kty":"EC","use":"x509-svid","x5c":["` + base64.StdEncoding.EncodeToString(ca.cert.Raw) + `"]}]}`}},
		}
		apply(snapshot)
	})
	t.Cleanup(func() { apply(&pb.ConfigurationSnapshot{}) })
	target := baseURL + "/llm/call/attested/v1/chat/completions"

	good := newMTLSClient(t, ca.svid(t, bot, time.Hour), true)
	status, body := good.post(t, target, "")
	require.Equal(t, http.StatusOK, status, body)
	status, body = good.post(t, baseURL+"/ai/attested/v1/chat/completions", "")
	assert.Equal(t, http.StatusOK, status, body)
	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool { return db.Where("app_id = ?", 21).First(&ev).Error == nil }, 10*time.Second, 50*time.Millisecond)
	assert.Equal(t, bot, ev.ActingAgent)
	assert.EqualValues(t, authidentity.CredentialSVIDX509, ev.CredentialType)
	assert.EqualValues(t, authidentity.AssuranceAttested, ev.Assurance)

	refused := func(t *testing.T, c *mtlsClient, credential, code string, want int) {
		t.Helper()
		before := backend.GetRequestCount()
		status, body := c.post(t, target, credential)
		assert.Equal(t, want, status, body)
		assert.Contains(t, body, code)
		assert.Equal(t, before, backend.GetRequestCount(), "not sent to the vendor")
	}
	uris := func(ids ...string) *tls.Certificate {
		tmpl := &x509.Certificate{KeyUsage: x509.KeyUsageDigitalSignature, NotAfter: time.Now().Add(time.Hour)}
		for _, id := range ids {
			u, err := url.Parse(id)
			require.NoError(t, err)
			tmpl.URIs = append(tmpl.URIs, u)
		}
		c := ca.issue(t, tmpl)
		return &c
	}
	for name, cert := range map[string]*tls.Certificate{
		"another trust domain":     ca.svid(t, "spiffe://other.org/bot", time.Hour),
		"another domain's CA":      stranger.svid(t, bot, time.Hour),
		"more than one URI SAN":    uris(bot, "spiffe://example.org/other"),
		"an https URI SAN besides": uris(bot, "https://example.org"),
		"expired":                  ca.svid(t, bot, -time.Minute),
		"unbound":                  ca.svid(t, "spiffe://example.org/other", time.Hour),
	} {
		t.Run(name, func(t *testing.T) {
			refused(t, newMTLSClient(t, cert, false), "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
		})
	}
	before := backend.GetRequestCount()
	status, body = newMTLSClient(t, nil, false).post(t, baseURL+"/llm/call/open/v1/chat/completions", "")
	assert.Equal(t, http.StatusUnauthorized, status, "no credential at all: %s", body)
	assert.Equal(t, before, backend.GetRequestCount(), "not sent to the vendor")
	refused(t, newMTLSClient(t, nil, false), trafficTestToken, authidentity.ErrInsufficientIdentityAssurance, http.StatusForbidden)

	// Suspending the agent, then removing the trust domain, ends access on
	// the connection that is open.
	snapshot.AgentApps[0].Status = models.AgentStatusSuspended
	apply(snapshot)
	refused(t, good, "", authidentity.ErrAgentSuspended, http.StatusForbidden)
	snapshot.AgentApps[0].Status = models.AgentStatusActive
	apply(snapshot)
	status, body = good.post(t, target, "")
	require.Equal(t, http.StatusOK, status, body)

	domains := snapshot.SpiffeTrustDomains
	snapshot.SpiffeTrustDomains = nil
	apply(snapshot)
	refused(t, good, "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
	snapshot.SpiffeTrustDomains = domains
	apply(snapshot)
	status, body = good.post(t, target, "")
	require.Equal(t, http.StatusOK, status, body)
	assert.Len(t, good.conns, 1, "one connection")
	assert.Equal(t, "HTTP/2.0", good.proto)

	// Restarted without the control plane. The removed binding is in the
	// stored lists only: the stored snapshot still has it.
	fresh := newMTLSClient(t, ca.svid(t, bot, time.Hour), false)
	restarted, store := restartedEdge(t, db, gateway, held)
	status, body = fresh.post(t, restarted+"/llm/call/attested/v1/chat/completions", "")
	require.Equal(t, http.StatusOK, status, "restarted: %s", body)
	store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{}})
	restarted, _ = restartedEdge(t, db, gateway, store)
	status, body = fresh.post(t, restarted+"/llm/call/attested/v1/chat/completions", "")
	assert.Equal(t, http.StatusUnauthorized, status, "the binding removed, then restarted: %s", body)
	assert.Contains(t, body, authidentity.ErrInvalidToken)
}

// restartedEdge starts a gateway on db's file as an edge that restarts without
// its control plane does: once the store of the one before has written its
// lists, and with nothing left in memory, it goes by the stored snapshot and
// lists. It returns its URL and store.
func restartedEdge(t *testing.T, db *gorm.DB, was *config.Config, before *services.TokenBindingStore) (string, *services.TokenBindingStore) {
	t.Helper()
	before.Close()
	// What a snapshot installs in memory is the process's, whatever the
	// database: an empty one, on another database, clears it.
	other := openTestDB(t)
	require.NoError(t, mgwdb.Migrate(other))
	require.NoError(t, services.NewEdgeSyncService(other, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().UnixNano()), SnapshotTime: timestamppb.Now()}))
	services.ForgetAgents()

	var file string
	require.NoError(t, db.Raw("SELECT file FROM pragma_database_list WHERE name = 'main'").Scan(&file).Error)
	db = openTestDBFile(t, file)
	require.NoError(t, services.PersistAppliedSnapshots(db, lkgTrafficKey))
	stored, err := services.LoadLastKnownGood(db, lkgTrafficKey, "", 0, time.Now())
	require.NoError(t, err)
	services.KeepStoredSnapshot(db, stored)
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(stored.Snapshot))

	cfg := *was
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	cfg.Server.Port = ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	container, err := services.NewServiceContainer(db, &cfg)
	require.NoError(t, err)
	t.Cleanup(container.Cleanup)
	container.TokenBindings = store
	srv, err := server.New(&cfg, container, "test", "test", "test")
	require.NoError(t, err)
	go func() { _ = srv.Start() }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	url := fmt.Sprintf("https://127.0.0.1:%d", cfg.Server.Port)
	waitForHealthy(t, url)
	return url, store
}

// openTestDBFile opens an existing SQLite file, as a new process does.
func openTestDBFile(t *testing.T, file string) *gorm.DB {
	t.Helper()
	dsn, _ := sqlitedsn.Normalize(file)
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, mgwdb.EnsureConfigGenerationCallbacks(db)) // as Connect does
	t.Cleanup(func() { _ = mgwdb.Close(db) })
	return db
}

// A trust domain whose bundle comes from an endpoint. A gateway that has the
// bundle goes on without the endpoint; one that restarts has none, and answers
// the workload a retryable 503 until it can fetch it. So does a token beside the
// certificate while the keys of its issuer were never fetched. The control plane is not needed for it.
func TestEdge_X509SVIDs_RestartWithoutTheBundleEndpoint(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the bundle endpoint is on 127.0.0.1
	const bot = "spiffe://example.org/bot"
	ca := newTestAuthority(t)
	certFile, keyFile := ca.serverPair(t)
	t.Cleanup(services.ForgetAgents)
	var down atomic.Bool
	var fetches atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jwks" { // the token issuer's is never up
			panic(http.ErrAbortHandler)
		}
		if fetches.Add(1); down.Load() {
			panic(http.ErrAbortHandler) // the connection fails
		}
		fmt.Fprintf(w, `{"keys":[{"kty":"EC","use":"x509-svid","x5c":["%s"]}]}`, base64.StdEncoding.EncodeToString(ca.cert.Raw))
	}))
	t.Cleanup(endpoint.Close)
	endpointCA := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}))
	var db *gorm.DB
	var gateway *config.Config
	var held *services.TokenBindingStore
	apply := func(snap *pb.ConfigurationSnapshot) {
		snap.Version, snap.SnapshotTime = fmt.Sprint(time.Now().UnixNano()), timestamppb.Now()
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snap))
	}
	baseURL, backend := setupTrafficTestContainer(t, func(cfg *config.Config) {
		cfg.Server.TLSEnabled, cfg.Server.TLSCertPath, cfg.Server.TLSKeyPath = true, certFile, keyFile
		cfg.Server.SPIFFEX509Enabled = true
		gateway = cfg
	}, func(c *services.ServiceContainer, d *gorm.DB, llm *mgwdb.LLM, _ *mgwdb.App) {
		db = d
		require.NoError(t, services.PersistAppliedSnapshots(d, lkgTrafficKey))
		store, err := services.NewTokenBindingStore(d)
		require.NoError(t, err)
		t.Cleanup(store.Close)
		c.TokenBindings, held = store, store
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: 21}}}})
		created := timestamppb.New(time.Now().Add(-time.Hour))
		apply(&pb.ConfigurationSnapshot{
			Llms: []*pb.LLMConfig{{Id: 11, Name: "open", Slug: "open", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true}}},
			Apps: []*pb.AppConfig{{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}},
			SpiffeTrustDomains: []*pb.SPIFFETrustDomainConfig{{Id: 3, Name: "prod", TrustDomain: "example.org", Audiences: []string{"gw"}, BundleSource: "https_web",
				BundleEndpointUrl: endpoint.URL, CaBundle: endpointCA}},
			TokenIssuers: []*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: "https://idp.example.org", JwksUri: endpoint.URL + "/jwks", CaBundle: endpointCA, Enabled: true}},
		})
	})
	t.Cleanup(func() { apply(&pb.ConfigurationSnapshot{}) })
	client := newMTLSClient(t, ca.svid(t, bot, time.Hour), false)
	served := func(url, when string) {
		t.Helper()
		status, body := client.post(t, url+"/llm/call/open/v1/chat/completions", "")
		assert.Equal(t, http.StatusOK, status, "%s: %s", when, body)
	}
	served(baseURL, "the bundle fetched")

	part := func(claims string) string { return base64.RawURLEncoding.EncodeToString([]byte(claims)) }
	token := part(`{"alg":"ES256","kid":"k1"}`) + "." + part(fmt.Sprintf(`{"iss":"https://idp.example.org","sub":"alice","azp":"web","exp":%d}`, time.Now().Add(time.Hour).Unix())) + "." + part("signature")
	notChecked := func(url, credential, when string) {
		t.Helper()
		before := backend.GetRequestCount()
		status, body := client.post(t, url+"/llm/call/open/v1/chat/completions", credential)
		assert.Equal(t, http.StatusServiceUnavailable, status, "%s: %s", when, body)
		assert.Contains(t, body, "credential_check_unavailable", when)
		assert.Equal(t, "5", client.retry, when)
		assert.Equal(t, before, backend.GetRequestCount(), "%s: not sent to the vendor", when)
	}
	notChecked(baseURL, token, "a good certificate, the keys of the token's issuer never fetched")

	down.Store(true)
	served(baseURL, "the endpoint down, the bundle held")
	restarted, store := restartedEdge(t, db, gateway, held)
	asked := fetches.Load()
	for _, credential := range []string{"", token, ""} {
		notChecked(restarted, credential, "restarted, the endpoint down")
	}
	assert.Equal(t, asked+1, fetches.Load(), "asked once, not by every request")

	down.Store(false)
	assert.Eventually(t, func() bool {
		status, _ := client.post(t, restarted+"/llm/call/open/v1/chat/completions", "")
		return status == http.StatusOK
	}, 30*time.Second, 500*time.Millisecond, "it fetches the bundle within seconds once the endpoint is back")
	restarted, _ = restartedEdge(t, db, gateway, store)
	served(restarted, "restarted without the control plane, the endpoint up")
}
