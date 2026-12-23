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
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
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

	// Restarted without the control plane, on the stored lists.
	restart := func() string {
		services.ForgetAgents()
		apply(proto.Clone(snapshot).(*pb.ConfigurationSnapshot))
		return restartedEdge(t, db, gateway) + "/llm/call/attested/v1/chat/completions"
	}
	target2 := restart()
	fresh := newMTLSClient(t, ca.svid(t, bot, time.Hour), true)
	status, body = fresh.post(t, target2, "")
	assert.Equal(t, http.StatusOK, status, "restarted: %s", body)
	held.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{}}) // the binding is removed
	refused(t, good, "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
	status, body = fresh.post(t, restart(), "")
	assert.Equal(t, http.StatusUnauthorized, status, "removed, then restarted: %s", body)
	held.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: 21}}}})
	status, body = good.post(t, target, "")
	require.Equal(t, http.StatusOK, status, body)

	snapshot.SpiffeTrustDomains = nil
	apply(snapshot)
	refused(t, good, "", authidentity.ErrInvalidToken, http.StatusUnauthorized)
	assert.Len(t, good.conns, 1, "one connection")
	assert.Equal(t, "HTTP/2.0", good.proto)
}

// restartedEdge starts another gateway on db, as one that restarts without its
// control plane: it goes by what db holds. It returns its URL.
func restartedEdge(t *testing.T, db *gorm.DB, was *config.Config) string {
	t.Helper()
	cfg := *was
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	cfg.Server.Port = ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	container, err := services.NewServiceContainer(db, &cfg)
	require.NoError(t, err)
	container.TokenBindings, err = services.NewTokenBindingStore(db)
	require.NoError(t, err)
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
	return url
}

// A trust domain whose bundle comes from an endpoint. A gateway that has the
// bundle goes on without the endpoint; one that restarts has none, and refuses
// the workload until it can fetch it. The control plane is not needed for it.
func TestEdge_X509SVIDs_RestartWithoutTheBundleEndpoint(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the bundle endpoint is on 127.0.0.1
	const bot = "spiffe://example.org/bot"
	ca := newTestAuthority(t)
	certFile, keyFile := ca.serverPair(t)
	t.Cleanup(services.ForgetAgents)
	var down atomic.Bool
	var fetches atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fetches.Add(1); down.Load() {
			panic(http.ErrAbortHandler) // the connection fails
		}
		fmt.Fprintf(w, `{"keys":[{"kty":"EC","use":"x509-svid","x5c":["%s"]}]}`, base64.StdEncoding.EncodeToString(ca.cert.Raw))
	}))
	t.Cleanup(endpoint.Close)
	var db *gorm.DB
	var gateway *config.Config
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
		c.TokenBindings = store
		store.ApplySPIFFEBindings(&pb.TokenBindingTable{SpiffeBindings: &pb.SPIFFEBindings{Bindings: []*pb.SPIFFEBinding{{SpiffeId: bot, AppId: 21}}}})
		created := timestamppb.New(time.Now().Add(-time.Hour))
		apply(&pb.ConfigurationSnapshot{
			Llms: []*pb.LLMConfig{{Id: 11, Name: "open", Slug: "open", Vendor: "openai", Endpoint: llm.Endpoint, DefaultModel: "gpt-4",
				IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true}}},
			Apps: []*pb.AppConfig{{Id: 21, Name: "bot", IsActive: true, LlmIds: []uint32{11}, CreatedAt: created, UpdatedAt: created}},
			AgentApps: []*pb.AgentAppConfig{{AppId: 21, Status: models.AgentStatusActive,
				Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingSPIFFE, Value: bot}}}},
			SpiffeTrustDomains: []*pb.SPIFFETrustDomainConfig{{Id: 3, Name: "prod", TrustDomain: "example.org", Audiences: []string{"gw"}, BundleSource: "https_web",
				BundleEndpointUrl: endpoint.URL, CaBundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: endpoint.Certificate().Raw}))}},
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

	down.Store(true)
	served(baseURL, "the endpoint down, the bundle held")
	restarted := restartedEdge(t, db, gateway)
	before, asked := backend.GetRequestCount(), fetches.Load()
	for range 3 {
		status, body := client.post(t, restarted+"/llm/call/open/v1/chat/completions", "")
		assert.Equal(t, http.StatusUnauthorized, status, "restarted, the endpoint down: %s", body)
		assert.Contains(t, body, authidentity.ErrInvalidToken)
	}
	assert.Equal(t, before, backend.GetRequestCount(), "not sent to the vendor")
	assert.Equal(t, asked+1, fetches.Load(), "asked once, not by every request")
	served(baseURL, "the gateway that holds the bundle is not affected")

	down.Store(false)
	served(restartedEdge(t, db, gateway), "restarted without the control plane, the endpoint up")
}
