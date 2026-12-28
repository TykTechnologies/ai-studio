//go:build enterprise

// tests/integration/token_auth_conformance_enterprise_test.go
//
// Native token auth (TAS-51) end to end on the assembled microgateway with
// no plugins, against a test identity provider (TAS-51 [12/14]; real IdPs
// are the live conformance tests): every refusal reason (criterion 2), key
// rotation (3), a JWKS outage (4), a large body (5), the identity on the
// edge analytics, the auth span and agent traces (7), and real tokens on
// every kind of endpoint token auth covers: LLM, tool, datasource, Model
// Router, Semantic Router (the plugin endpoint: internal/api,
// token_auth_plugin_endpoint_enterprise_test.go). Revocation on two edges
// (6) is tests/cluster.
//
// Rotation and the outage run at the shortest settings Studio accepts
// (JWKS cache TTL 60 s, max staleness 60 s), so they take about two
// minutes; -short skips them.
package integration

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/ai-studio-enterprise/v2/features/agenttracing/keys"
	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	mgwplugins "github.com/TykTechnologies/midsommar/microgateway/internal/plugins"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	aiconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	confAudience = "api://conformance"
	confChat     = `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`

	// Issuer ids of the conformance edge.
	confIssuerMain     = 11 // the IdP most scenarios use
	confIssuerRotation = 12 // its keys are rotated
	confIssuerOutage   = 13 // its JWKS goes down after the first fetch
	confIssuerDown     = 14 // its JWKS never answers
	confIssuerUnusable = 15 // a request header that cannot be decrypted

	confAppID       = 70 // holds every endpoint
	confInactiveApp = 71
	confPendingApp  = 72

	// Endpoint ids.
	confLLMID      = 1
	confToolID     = 20
	confDSID       = 21
	confRouterID   = 30
	confSemanticID = 31
)

// confKey is a signing key of the test IdP.
type confKey struct {
	kid    string
	alg    string
	signer crypto.Signer
}

// confIDP is a test identity provider over TLS: OIDC discovery, a JWKS it
// can rotate or take down, and tokens signed with any of its keys.
type confIDP struct {
	*httptest.Server
	t *testing.T

	mu        sync.Mutex
	keys      map[string]*confKey // every key it can sign with
	published []string            // the kids its JWKS serves
	down      bool                // the JWKS answers 503

	jwksHits      atomic.Int32
	discoveryHits atomic.Int32
}

func newConfIDP(t *testing.T) *confIDP {
	t.Helper()
	p := &confIDP{t: t, keys: map[string]*confKey{}}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(p.serve))
	t.Cleanup(p.Close)
	p.addRSA("k1", 2048)
	p.publish("k1")
	return p
}

func (p *confIDP) serve(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		p.discoveryHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": p.URL, "jwks_uri": p.URL + "/jwks"})
	case "/jwks":
		p.jwksHits.Add(1)
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.down {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		set := []map[string]any{}
		for _, kid := range p.published {
			set = append(set, jwkOf(p.keys[kid]))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": set})
	default:
		http.NotFound(w, r)
	}
}

func (p *confIDP) addRSA(kid string, bits int) {
	key, err := rsa.GenerateKey(rand.Reader, bits)
	require.NoError(p.t, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[kid] = &confKey{kid: kid, alg: "RS256", signer: key}
}

func (p *confIDP) addEC(kid string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(p.t, err)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys[kid] = &confKey{kid: kid, alg: "ES256", signer: key}
}

// publish sets the kids the JWKS serves.
func (p *confIDP) publish(kids ...string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = kids
}

func (p *confIDP) setDown(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.down = down
}

func (p *confIDP) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate().Raw}))
}

func jwkOf(k *confKey) map[string]any {
	b64 := base64.RawURLEncoding.EncodeToString
	switch pub := k.signer.Public().(type) {
	case *rsa.PublicKey:
		return map[string]any{"kty": "RSA", "use": "sig", "kid": k.kid, "alg": k.alg,
			"n": b64(pub.N.Bytes()), "e": b64(big.NewInt(int64(pub.E)).Bytes())}
	case *ecdsa.PublicKey:
		size := (pub.Curve.Params().BitSize + 7) / 8
		return map[string]any{"kty": "EC", "use": "sig", "kid": k.kid, "alg": k.alg, "crv": pub.Curve.Params().Name,
			"x": b64(pub.X.FillBytes(make([]byte, size))), "y": b64(pub.Y.FillBytes(make([]byte, size)))}
	}
	panic("unknown key type")
}

// claims are a valid token's claims for client-a of tenant-1, with over
// applied (a nil value deletes a claim).
func (p *confIDP) claims(over map[string]any) map[string]any {
	c := map[string]any{
		"iss": p.URL, "aud": confAudience, "tid": "tenant-1", "azp": "client-a", "env": "prod",
		"sub": "alice@example.test", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	}
	for k, v := range over {
		if v == nil {
			delete(c, k)
		} else {
			c[k] = v
		}
	}
	return c
}

// token is a valid token signed with k1, with claims over.
func (p *confIDP) token(over map[string]any) string { return p.sign("k1", "", over) }

// sign signs a token with key kid; alg overrides the key's algorithm (HS256
// signs with a shared secret, none leaves the signature empty).
func (p *confIDP) sign(kid, alg string, over map[string]any) string {
	p.t.Helper()
	p.mu.Lock()
	k := p.keys[kid]
	p.mu.Unlock()
	if alg == "" {
		require.NotNil(p.t, k, "no key %s", kid)
		alg = k.alg
	}
	b64 := base64.RawURLEncoding.EncodeToString
	hdr := map[string]any{"alg": alg, "typ": "JWT"}
	if kid != "" {
		hdr["kid"] = kid
	}
	h, _ := json.Marshal(hdr)
	c, _ := json.Marshal(p.claims(over))
	input := b64(h) + "." + b64(c)
	digest := sha256.Sum256([]byte(input))
	var sig []byte
	var err error
	switch alg {
	case "RS256":
		sig, err = rsa.SignPKCS1v15(rand.Reader, k.signer.(*rsa.PrivateKey), crypto.SHA256, digest[:])
	case "PS256":
		sig, err = rsa.SignPSS(rand.Reader, k.signer.(*rsa.PrivateKey), crypto.SHA256, digest[:], &rsa.PSSOptions{SaltLength: rsa.PSSSaltLengthEqualsHash})
	case "ES256":
		var r, s *big.Int
		r, s, err = ecdsa.Sign(rand.Reader, k.signer.(*ecdsa.PrivateKey), digest[:])
		if err == nil {
			sig = append(r.FillBytes(make([]byte, 32)), s.FillBytes(make([]byte, 32))...)
		}
	case "HS256":
		m := hmac.New(sha256.New, []byte("a-shared-secret"))
		m.Write([]byte(input))
		sig = m.Sum(nil)
	case "none":
	default:
		p.t.Fatalf("unsupported alg %s", alg)
	}
	require.NoError(p.t, err)
	return input + "." + b64(sig)
}

// confLog is a log sink safe for the gateway's goroutines.
type confLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *confLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *confLog) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines are the JSON log lines with field msg.
func (b *confLog) lines(msg string) []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(b.String(), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["message"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// confSpanSink is the package's span processor: it forwards to the current
// test's recorder, or nowhere.
type confSpanSink struct {
	mu sync.Mutex
	to sdktrace.SpanProcessor
}

func (c *confSpanSink) set(p sdktrace.SpanProcessor) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.to = p
}

func (c *confSpanSink) current() sdktrace.SpanProcessor {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.to
}

func (c *confSpanSink) OnStart(ctx context.Context, s sdktrace.ReadWriteSpan) {
	if p := c.current(); p != nil {
		p.OnStart(ctx, s)
	}
}

func (c *confSpanSink) OnEnd(s sdktrace.ReadOnlySpan) {
	if p := c.current(); p != nil {
		p.OnEnd(s)
	}
}

func (c *confSpanSink) Shutdown(context.Context) error   { return nil }
func (c *confSpanSink) ForceFlush(context.Context) error { return nil }

var (
	confSpansOnce sync.Once
	confSpans     confSpanSink
)

// sentTokens are the tokens a test sent, which the log may not hold; the
// timed subtests add to it in parallel.
type sentTokens struct {
	mu   sync.Mutex
	list []string
}

func (s *sentTokens) add(tok ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.list = append(s.list, tok...)
}

func (s *sentTokens) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.list...)
}

// pendingResolver is the hub's ProvisionTokenClient: client-pending's App
// awaits approval, any other client is refused.
type pendingResolver struct{ asked atomic.Int32 }

func (r *pendingResolver) ProvisionTokenClient(_ context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	r.asked.Add(1)
	if req.ClientId == "client-pending" {
		return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_PENDING, AppId: confPendingApp, Reason: "awaits approval"}, nil
	}
	return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "no mapping"}, nil
}

// confEdge is the assembled microgateway with token auth on every
// endpoint, and what it reaches.
type confEdge struct {
	baseURL  string
	db       *gorm.DB
	backend  *mockllm.MockLLMBackend
	toolHits atomic.Int32
	embeds   atomic.Int32
	logs     *confLog
	spans    *tracetest.SpanRecorder
	idps     map[uint32]*confIDP
	resolver *pendingResolver
	hub      *protoHub // the capture pulses, when capture is on
}

func newConfEdge(t *testing.T, capture bool) *confEdge {
	t.Helper()
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdPs and upstreams are on 127.0.0.1
	e := &confEdge{logs: &confLog{}, resolver: &pendingResolver{}, idps: map[uint32]*confIDP{}}

	// The gateway's log, in JSON (testLogs), and its spans. The tracer
	// provider is installed once and never written again, like the global
	// logger: gateway goroutines (a stream's completion) may still use them
	// after a test's server has shut down. Each test points them at its own
	// sinks.
	confSpansOnce.Do(func() {
		otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(&confSpans)))
	})
	prevLevel := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.InfoLevel)
	e.spans = tracetest.NewSpanRecorder()
	testLogs.set(e.logs)
	confSpans.set(e.spans)
	t.Cleanup(func() {
		testLogs.set(nil)
		confSpans.set(nil)
		zerolog.SetGlobalLevel(prevLevel)
	})

	for _, id := range []uint32{confIssuerMain, confIssuerRotation, confIssuerOutage, confIssuerDown} {
		e.idps[id] = newConfIDP(t)
	}
	e.idps[confIssuerDown].setDown(true)

	e.backend = mockllm.NewMockLLMBackend()
	t.Cleanup(e.backend.Close)
	toolSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.toolHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"forecast":"sunny"}`)
	}))
	t.Cleanup(toolSrv.Close)
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/embeddings") {
			http.NotFound(w, r)
			return
		}
		e.embeds.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1,0.2,0.3]}],"model":"text-embedding-3-small","usage":{"prompt_tokens":1,"total_tokens":1}}`)
	}))
	t.Cleanup(embedSrv.Close)

	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{
		Type: "sqlite", DSN: filepath.Join(t.TempDir(), "conformance.db"),
		MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, mgwdb.Migrate(db))
	e.db = db

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 30 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: lkgTrafficKey, JWTSecret: "test-secret-key"},
		Analytics:     config.AnalyticsConfig{Enabled: true, BufferSize: 1, FlushInterval: 100 * time.Millisecond},
		Observability: config.ObservabilityConfig{LogLevel: "info", LogFormat: "json", EnableMetrics: true, MetricsPath: "/metrics", MetricsAllowUnauthenticated: true},
	}
	container, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)
	enc := func(s string) string {
		v, err := container.Crypto.Encrypt(s)
		require.NoError(t, err)
		return v
	}

	on := &pb.EndpointTokenAuthConfig{Enabled: true} // every enabled issuer
	created := timestamppb.New(time.Now().Add(-time.Hour))
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Weather","version":"1.0.0"},"servers":[{"url":"%s"}],"paths":{"/forecast":{"get":{"operationId":"getForecast","responses":{"200":{"description":"ok"}}}}}}`, toolSrv.URL)
	semantic := fmt.Sprintf(`{"router_id":%d,"slug":"conf-sem","settings":{"allow_explicit_route":false,"judge":{"enabled":false},"affinity":{"enabled":false},"default_route":"chat"},"routes":[{"name":"chat","keywords":[{"pattern":"hello"}],"target":{"type":"llm","llm_id":%d,"model":"gpt-4"}}]}`, confSemanticID, confLLMID)
	issuer := func(id uint32, slug string, p *confIDP) *pb.TokenIssuerConfig {
		return &pb.TokenIssuerConfig{Id: id, Slug: slug, Name: slug, IssuerUrl: p.URL, Audience: confAudience,
			CaBundle: p.caPEM(), Enabled: true, AdditionalClaims: map[string]string{"env": "prod"}}
	}
	unusable := &pb.TokenIssuerConfig{Id: confIssuerUnusable, Slug: "unusable", Name: "unusable", IssuerUrl: "https://unusable.example.test",
		Audience: confAudience, Enabled: true, RequestHeadersEncrypted: map[string]string{"X-Api-Key": "not-encrypted"}}

	snapshot := &pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().Unix()), Checksum: "token-auth-conformance", SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{{
			Id: confLLMID, Name: "conf-llm", Slug: "conf-llm", Vendor: "openai", Endpoint: e.backend.URL,
			ApiKeyEncrypted: enc("mock-upstream-key"), DefaultModel: "gpt-4", IsActive: true, CreatedAt: created, UpdatedAt: created,
			TokenAuth: on,
		}},
		Tools: []*pb.ToolConfig{{
			Id: confToolID, Name: "Weather", Slug: "conf-tool", ToolType: "REST", IsActive: true,
			OasSpec: base64.StdEncoding.EncodeToString([]byte(spec)), AvailableOperations: "getForecast",
			AppIds: []uint32{confAppID}, CreatedAt: created, UpdatedAt: created, TokenAuth: on,
		}},
		Datasources: []*pb.DatasourceConfig{{
			Id: confDSID, Name: "conf-ds", IsActive: true, DbSourceType: "pgvector", DbName: "docs",
			EmbedVendor: "openai", EmbedUrl: embedSrv.URL + "/v1", EmbedModel: "text-embedding-3-small",
			EmbedApiKeyEncrypted: enc("embed-key"), AppIds: []uint32{confAppID},
			CreatedAt: created, UpdatedAt: created, TokenAuth: on,
		}},
		ModelRouters: []*pb.ModelRouterConfig{{
			Id: confRouterID, Name: "conf-router", Slug: "conf-router", ApiCompat: "openai", IsActive: true,
			Pools: []*pb.ModelPoolConfig{{Id: 1, Name: "all", ModelPattern: "*", SelectionAlgorithm: "round_robin", Priority: 1,
				Vendors: []*pb.PoolVendorConfig{{Id: 1, LlmId: confLLMID, LlmSlug: "conf-llm", Weight: 1, IsActive: true}}}},
			CreatedAt: created, UpdatedAt: created, TokenAuth: on,
		}},
		SemanticRouters: []*pb.SemanticRouterConfig{{
			Id: confSemanticID, Name: "conf-sem", Slug: "conf-sem", IsActive: true, ConfigJson: semantic,
			CreatedAt: created, UpdatedAt: created, TokenAuth: on,
		}},
		Apps: []*pb.AppConfig{
			{Id: confAppID, Name: "conformance", IsActive: true, LlmIds: []uint32{confLLMID}, ToolIds: []uint32{confToolID},
				DatasourceIds: []uint32{confDSID}, ModelRouterIds: []uint32{confRouterID}, SemanticRouterIds: []uint32{confSemanticID},
				CreatedAt: created, UpdatedAt: created},
			{Id: confInactiveApp, Name: "inactive", IsActive: false, LlmIds: []uint32{confLLMID}, CreatedAt: created, UpdatedAt: created},
			{Id: confPendingApp, Name: "Auto: pending [client-p]", IsActive: false, LlmIds: []uint32{confLLMID}, CreatedAt: created, UpdatedAt: created},
		},
		TokenIssuers: []*pb.TokenIssuerConfig{
			issuer(confIssuerMain, "main", e.idps[confIssuerMain]),
			issuer(confIssuerRotation, "rotation", e.idps[confIssuerRotation]),
			issuer(confIssuerOutage, "outage", e.idps[confIssuerOutage]),
			issuer(confIssuerDown, "down", e.idps[confIssuerDown]),
			unusable,
		},
		// The shortest JWKS lifetimes Studio accepts (models.TokenAuthSettings).
		TokenAuthSettings: &pb.TokenAuthSettingsConfig{JwksCacheTtlSeconds: 60, JwksMaxStaleSeconds: 60, TokenLeewaySeconds: 30,
			AutoProvisionEnabled: true, RequireApproval: true, ProvisionTimeoutSeconds: 5},
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
	// The container loaded the routers before the sync, as an edge's start
	// does before its first snapshot; a snapshot reloads them.
	require.NoError(t, container.ModelRouterService.LoadRouters(""))
	require.NoError(t, container.SemanticRouterService.LoadRouters(""))

	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	// The control plane's first message, without agents.
	t.Cleanup(services.ForgetAgents)
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
	bindings := []*pb.TokenBinding{{IssuerId: confIssuerMain, TenantId: "tenant-1", ClientId: "client-off", AppId: confInactiveApp}}
	for _, id := range []uint32{confIssuerMain, confIssuerRotation, confIssuerOutage, confIssuerDown, confIssuerUnusable} {
		bindings = append(bindings, &pb.TokenBinding{IssuerId: id, TenantId: "tenant-1", ClientId: "client-a", AppId: confAppID})
	}
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.FromProto(bindings))))
	container.TokenBindings = store
	container.TokenClients = e.resolver
	if capture {
		e.hub = enableConfCapture(t, container)
	}

	srv, err := server.New(cfg, container, "test", "test", "test")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("server exited: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	e.baseURL = fmt.Sprintf("http://127.0.0.1:%d", port)
	waitForHealthy(t, e.baseURL)
	return e
}

// enableConfCapture turns agent tracing capture on as newEdgeE2E does: the
// capture pulse goes to the returned hub.
func enableConfCapture(t *testing.T, sc *services.ServiceContainer) *protoHub {
	t.Helper()
	hub := &protoHub{}
	cfg := aiconfig.DefaultAgentTracingConfig()
	cfg.Key = "conformance-agent-tracing-root-key-0123456789"
	cfg.ContentDefaultMode = agenttrace.ContentRedacted
	cfg.ContentMaxRequestOverride = agenttrace.ContentRedacted
	k, err := keys.New(cfg)
	require.NoError(t, err)
	sc.PluginManager.SetEdgeClient(protoEdge{hub})
	require.NoError(t, sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
	}}))
	require.True(t, sc.PluginManager.EnableAgentTracingCapture(mgwplugins.CaptureSettings{
		MaxEvents: 1000, MaxBytes: 1 << 20, FlushInterval: 50 * time.Millisecond, FlushMaxEvents: 1,
	}))
	kid, key := k.EdgeKey()
	agenttrace.InstallEdgeKey(kid, key)
	globals := agenttrace.ContentGlobals{Ceiling: agenttrace.ContentRedacted, DefaultMode: agenttrace.ContentRedacted, MaxRequestOverride: agenttrace.ContentRedacted, StoreCap: agenttrace.ContentFull}
	p := agenttrace.NewContentProcessor(globals, func(uint, agenttrace.Resource) agenttrace.ContentOverrides { return agenttrace.ContentOverrides{} })
	require.NotNil(t, p, "the Enterprise content pipeline is registered")
	agenttrace.SetContentProcessor(p)
	agenttrace.SetGatewayNode(edgeE2EID)
	agenttrace.SetSink(analytics.CaptureSink())
	agenttrace.SetEnabled(true)
	t.Cleanup(func() {
		agenttrace.SetGatewayNode("")
		agenttrace.SetEnabled(false)
		agenttrace.SetSink(nil)
		agenttrace.SetFingerprinter(nil)
		agenttrace.SetContentProcessor(nil)
		agenttrace.SetSealer(nil)
		agenttrace.SetEdgeContentGlobals(nil)
	})
	return hub
}

// do sends a request with Authorization: Bearer token ("" sends none).
func (e *confEdge) do(t *testing.T, method, path, token, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, e.baseURL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, b
}

func (e *confEdge) chat(t *testing.T, token string) (int, []byte) {
	t.Helper()
	return e.do(t, http.MethodPost, "/llm/rest/conf-llm/v1/chat/completions", token, confChat)
}

// refusalLogged waits for the refusal log line with reason (after the
// lines seen before the request) and returns it.
func (e *confEdge) refusalLogged(t *testing.T, before int, reason string) map[string]any {
	t.Helper()
	var line map[string]any
	require.Eventually(t, func() bool {
		lines := e.logs.lines("Token auth refused the request")
		for _, l := range lines[min(before, len(lines)):] {
			if l["reason"] == reason {
				line = l
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "no refusal logged with reason %s", reason)
	return line
}

// notChecked asserts the answer to a token whose issuer's keys were never
// fetched or are too old.
func (e *confEdge) notChecked(t *testing.T, status int, body []byte) {
	t.Helper()
	assert.Equal(t, http.StatusServiceUnavailable, status, "%s", body)
	assert.Contains(t, string(body), `"code":"credential_check_unavailable"`)
	assert.NotContains(t, string(body), "keys", "no detail beyond this")
}

// authSpan waits for an ended auth span with reason (after the spans
// ended before the request) and returns its attributes.
func (e *confEdge) authSpan(t *testing.T, before int, reason string) map[string]string {
	t.Helper()
	var attrs map[string]string
	require.Eventually(t, func() bool {
		ended := e.spans.Ended()
		for _, s := range ended[min(before, len(ended)):] {
			if s.Name() != "aistudio.auth" {
				continue
			}
			a := map[string]string{}
			for _, kv := range s.Attributes() {
				a[string(kv.Key)] = kv.Value.Emit()
			}
			if a["aistudio.auth.reason"] == reason {
				attrs = a
				return true
			}
		}
		return false
	}, 2*time.Second, 10*time.Millisecond, "no auth span with reason %s", reason)
	return attrs
}

// TestTokenAuthConformance is TAS-51 criteria 2, 3, 4, 5 and 7 and the
// endpoint coverage on one edge.
func TestTokenAuthConformance(t *testing.T) {
	e := newConfEdge(t, false)
	defer func() {
		if t.Failed() {
			t.Logf("gateway log:\n%s", e.logs.String())
		}
	}()
	main := e.idps[confIssuerMain]
	valid := main.token(nil)
	var tokens sentTokens // every token sent, none may be logged

	t.Run("criterion 2: every refusal is a 401 with its reason logged, a 503 without the issuer's keys", func(t *testing.T) {
		main.addEC("ec1") // a key the JWKS does not serve
		tampered := valid[:len(valid)-6] + "AAAAAA"
		cases := []struct {
			name, reason, issuer, token string
		}{
			{"no credential", "missing_credential", "", ""},
			{"not a JWT", "malformed_token", "", "sk-not-a-jwt"},
			{"unknown issuer", "unknown_issuer", "", main.token(map[string]any{"iss": "https://other.example.test"})},
			{"bad signature", "bad_signature", "main", tampered},
			{"unknown key", "unknown_key", "main", main.sign("ec1", "", nil)},
			{"wrong audience", "wrong_audience", "", main.token(map[string]any{"aud": "api://other"})},
			{"expired", "expired", "main", main.token(map[string]any{"exp": time.Now().Add(-time.Hour).Unix(), "iat": time.Now().Add(-2 * time.Hour).Unix()})},
			{"expired beyond the 30 s leeway", "expired", "main", main.token(map[string]any{"exp": time.Now().Add(-45 * time.Second).Unix()})},
			{"not yet valid", "not_yet_valid", "main", main.token(map[string]any{"nbf": time.Now().Add(time.Hour).Unix()})},
			{"required claim differs", "claim_mismatch", "main", main.token(map[string]any{"env": "dev"})},
			// The subject is the client: no user subject (R12 answers a
			// verified user subject with subject_not_provisioned instead).
			{"unbound client", "unknown_client", "main", main.token(map[string]any{"azp": "client-z", "sub": "client-z"})},
			{"awaiting approval", "pending_approval", "main", main.token(map[string]any{"azp": "client-pending", "permissions": []string{"support"}})},
			{"inactive App", "app_inactive", "main", main.token(map[string]any{"azp": "client-off"})},
			{"JWKS unreachable, nothing cached", "jwks_unavailable", "down", e.idps[confIssuerDown].token(nil)},
			{"issuer unusable", "issuer_unusable", "unusable", main.token(map[string]any{"iss": "https://unusable.example.test"})},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				tokens.add(tc.token)
				before := len(e.logs.lines("Token auth refused the request"))
				spans := len(e.spans.Ended())
				upstream := e.backend.GetRequestCount()
				status, body := e.chat(t, tc.token)
				if tc.reason == "jwks_unavailable" { // not checked, so not refused
					e.notChecked(t, status, body)
					assert.Equal(t, upstream, e.backend.GetRequestCount(), "nothing went upstream")
					assert.Equal(t, "token", e.authSpan(t, spans, tc.reason)["aistudio.auth.method"])
					return
				}
				require.Equal(t, http.StatusUnauthorized, status, "%s", body)
				want := `{"status":401,"message":"invalid_token","error":"invalid_token"}`
				if tc.reason == "missing_credential" || tc.reason == "malformed_token" { // not a JWT
					want = `{"status":401,"message":"invalid credential"}`
				}
				assert.JSONEq(t, want, string(body), "no detail beyond this")
				assert.Equal(t, upstream, e.backend.GetRequestCount(), "nothing went upstream")
				line := e.refusalLogged(t, before, tc.reason)
				if tc.issuer != "" {
					assert.Equal(t, tc.issuer, line["issuer"])
				}
				assert.Equal(t, "llm", line["target_kind"])
				span := e.authSpan(t, spans, tc.reason)
				assert.Equal(t, "token", span["aistudio.auth.method"])
			})
		}
		t.Run("HS256 and alg none are refused", func(t *testing.T) {
			for _, tok := range []string{main.sign("k1", "HS256", nil), main.sign("k1", "none", nil), main.sign("", "none", nil)} {
				tokens.add(tok)
				status, body := e.chat(t, tok)
				assert.Equal(t, http.StatusUnauthorized, status, "%s", body)
			}
		})
		t.Run("refusals are counted by reason", func(t *testing.T) {
			status, body := e.do(t, http.MethodGet, "/metrics", "", "")
			require.Equal(t, http.StatusOK, status)
			for _, tc := range cases {
				assert.Regexp(t, `aistudio_token_auth_refusals_total\{[^}]*reason="`+tc.reason+`"[^}]*\} [1-9]`, string(body))
			}
		})
		assert.Equal(t, int32(1), e.resolver.asked.Load(), "the hub was asked about the pending client once")
		t.Run("a pending client is refused without asking the hub again", func(t *testing.T) {
			status, _ := e.chat(t, main.token(map[string]any{"azp": "client-pending", "permissions": []string{"support"}}))
			assert.Equal(t, http.StatusUnauthorized, status)
			assert.Equal(t, int32(1), e.resolver.asked.Load(), "held for 10 minutes")
		})
	})

	t.Run("every endpoint kind serves a real token and refuses a bad one", func(t *testing.T) {
		expired := main.token(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()})
		endpoints := []struct {
			name, method, path, body string
			reached                  func() int32
		}{
			{"LLM", http.MethodPost, "/llm/rest/conf-llm/v1/chat/completions", confChat, func() int32 { return int32(e.backend.GetRequestCount()) }},
			{"tool", http.MethodPost, "/tools/conf-tool", `{"operation_id":"getForecast"}`, e.toolHits.Load},
			{"datasource", http.MethodPost, "/datasource/conf-ds/embeddings", `{"texts":["hello"]}`, e.embeds.Load},
			{"Model Router", http.MethodPost, "/ai/conf-router/v1/chat/completions", confChat, func() int32 { return int32(e.backend.GetRequestCount()) }},
			{"Semantic Router", http.MethodPost, "/ai/conf-sem/v1/chat/completions", `{"model":"auto","messages":[{"role":"user","content":"hello"}]}`, func() int32 { return int32(e.backend.GetRequestCount()) }},
		}
		for _, ep := range endpoints {
			t.Run(ep.name, func(t *testing.T) {
				before := ep.reached()
				status, body := e.do(t, ep.method, ep.path, valid, ep.body)
				require.Equal(t, http.StatusOK, status, "%.300s", body)
				assert.Equal(t, before+1, ep.reached(), "the request reached the upstream")

				logged := len(e.logs.lines("Token auth refused the request"))
				status, body = e.do(t, ep.method, ep.path, expired, ep.body)
				assert.Equal(t, http.StatusUnauthorized, status, "%s", body)
				assert.Equal(t, before+1, ep.reached(), "a refused request goes nowhere")
				e.refusalLogged(t, logged, "expired")

				status, _ = e.do(t, ep.method, ep.path, "", ep.body)
				assert.Equal(t, http.StatusUnauthorized, status, "no credential")
			})
		}
		tokens.add(expired)
	})

	t.Run("criterion 5: a body over 4 MiB authenticates and is proxied", func(t *testing.T) {
		big := `{"model":"gpt-4","messages":[{"role":"user","content":"` + strings.Repeat("a", 5<<20) + `"}]}`
		before := e.backend.GetRequestCount()
		status, body := e.chat(t, valid)
		require.Equal(t, http.StatusOK, status, "%.200s", body)
		status, body = e.do(t, http.MethodPost, "/llm/rest/conf-llm/v1/chat/completions", valid, big)
		require.Equal(t, http.StatusOK, status, "%.200s", body)
		assert.Equal(t, before+2, e.backend.GetRequestCount())
	})

	t.Run("criterion 7: the identity is on the edge analytics and the auth span", func(t *testing.T) {
		for _, tc := range []struct {
			name, sub, actor string
			over             map[string]any
		}{
			{"azp is the acting agent", "svc-azp@example.test", "client-a", nil},
			{"act.sub wins over azp", "bob@example.test", "agent-x", map[string]any{"act": map[string]any{"sub": "agent-x"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				over := map[string]any{"sub": tc.sub}
				for k, v := range tc.over {
					over[k] = v
				}
				status, body := e.chat(t, main.token(over))
				require.Equal(t, http.StatusOK, status, "%s", body)
				ev := waitForIdentityEvent(t, e.db, tc.sub)
				assert.Equal(t, tc.actor, ev.ActingAgent)
				assert.EqualValues(t, confAppID, ev.AppID)
			})
		}
		var accepted map[string]string
		for _, s := range e.spans.Ended() {
			if s.Name() != "aistudio.auth" {
				continue
			}
			a := map[string]string{}
			for _, kv := range s.Attributes() {
				a[string(kv.Key)] = kv.Value.Emit()
			}
			if a["aistudio.auth.method"] == "token" && a["aistudio.auth.reason"] == "" {
				accepted = a
			}
		}
		require.NotNil(t, accepted, "an auth span for an accepted token")
		assert.Equal(t, "main", accepted["aistudio.auth.issuer"])
	})

	t.Run("criteria 3 and 4 (timed)", func(t *testing.T) {
		if testing.Short() {
			t.Skip("waits out the 60 s JWKS cache TTL")
		}
		t.Run("criterion 3: key rotation without restart", func(t *testing.T) {
			t.Parallel()
			rot := e.idps[confIssuerRotation]
			start := time.Now()
			status, body := e.chat(t, rot.token(nil))
			require.Equal(t, http.StatusOK, status, "%s", body)
			fetches := rot.jwksHits.Load()

			// The IdP adds k2 and signs with it.
			rot.addRSA("k2", 2048)
			rot.publish("k1", "k2")
			k2 := rot.sign("k2", "", nil)
			tokens.add(k2, rot.token(nil))
			status, _ = e.chat(t, k2)
			if status == http.StatusOK {
				t.Logf("rotation: new key k2 served at once (%s after the first fetch)", time.Since(start).Round(time.Millisecond))
			} else {
				// An unknown kid refetches at most once per 5 minutes: within
				// that, k2 waits for the TTL.
				require.Equal(t, http.StatusUnauthorized, status)
				require.Eventually(t, func() bool { s, _ := e.chat(t, k2); return s == http.StatusOK },
					75*time.Second, 500*time.Millisecond, "k2 is served within the JWKS cache TTL")
				t.Logf("rotation: new key k2 served %s after the first fetch (TTL 60 s)", time.Since(start).Round(time.Second))
			}
			assert.Equal(t, http.StatusOK, func() int { s, _ := e.chat(t, rot.token(nil)); return s }(), "k1 still served")

			// The IdP drops k1: refused once the TTL has passed.
			rot.publish("k2")
			dropped := time.Now()
			require.Eventually(t, func() bool { s, _ := e.chat(t, rot.token(nil)); return s == http.StatusUnauthorized },
				75*time.Second, 500*time.Millisecond, "removed k1 is refused within the TTL")
			t.Logf("rotation: removed key k1 refused %s after the IdP dropped it (TTL 60 s)", time.Since(dropped).Round(time.Second))
			status, _ = e.chat(t, rot.sign("k2", "", nil))
			assert.Equal(t, http.StatusOK, status, "k2 still served")
			t.Logf("rotation: %d JWKS fetches in %s", rot.jwksHits.Load()-fetches, time.Since(start).Round(time.Second))
			assert.LessOrEqual(t, rot.jwksHits.Load()-fetches, int32(4), "refetches are bounded")
		})
		t.Run("criterion 4: JWKS outage within the cache lifetime", func(t *testing.T) {
			t.Parallel()
			out := e.idps[confIssuerOutage]
			outToken := out.token(nil)
			tokens.add(outToken)
			status, body := e.chat(t, outToken)
			require.Equal(t, http.StatusOK, status, "%s", body)
			fetched := time.Now()
			out.setDown(true)

			// Past the TTL the refresh fails; cached keys keep serving, each
			// use logged, until TTL + max staleness (120 s).
			time.Sleep(time.Until(fetched.Add(65 * time.Second)))
			status, _ = e.chat(t, out.token(nil))
			require.Equal(t, http.StatusOK, status, "stale keys serve after the TTL")
			assert.NotEmpty(t, e.logs.lines("token auth: JWKS refresh failed"), "the failed refresh is logged")
			assert.NotEmpty(t, e.logs.lines("token auth: using a stale JWKS key, the JWKS could not be refreshed"), "each stale use is logged")
			spans := len(e.spans.Ended())
			require.Eventually(t, func() bool { status, body = e.chat(t, out.token(nil)); return status != http.StatusOK },
				70*time.Second, 500*time.Millisecond, "not served once TTL + max staleness has passed")
			e.notChecked(t, status, body)
			t.Logf("outage: cached keys served for %s after the last fetch (TTL 60 s + max stale 60 s)", time.Since(fetched).Round(time.Second))
			assert.GreaterOrEqual(t, time.Since(fetched), 119*time.Second)
			assert.Equal(t, "outage", e.authSpan(t, spans, "jwks_unavailable")["aistudio.auth.issuer"])

			// Back up: discovery and the JWKS are retried on the refresh
			// schedule (no sooner than 5 minutes after a failure); not waited
			// for here (validator unit test TestJWKSOutage).
			out.setDown(false)
		})
	})

	t.Run("no token is logged", func(t *testing.T) {
		logs := e.logs.String()
		for _, tok := range append(tokens.all(), valid) {
			if tok == "" {
				continue
			}
			parts := strings.Split(tok, ".")
			assert.NotContains(t, logs, tok)
			if len(parts) == 3 && parts[2] != "" {
				assert.NotContains(t, logs, parts[2], "a token's signature")
			}
		}
		assert.NotContains(t, logs, "not-encrypted", "a request header value")
	})
}

// Criterion 7 on agent traces: the calls a token client makes are captured
// with its identity (on_behalf_of, acting_agent) and its App, as the hub
// receives them in the capture pulse.
func TestTokenAuthConformance_AgentTraceIdentity(t *testing.T) {
	e := newConfEdge(t, true)
	main := e.idps[confIssuerMain]
	tok := main.token(map[string]any{"sub": "dana@example.test", "act": map[string]any{"sub": "agent-y"}})
	status, body := e.chat(t, tok)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = e.do(t, http.MethodPost, "/tools/conf-tool", tok, `{"operation_id":"getForecast"}`)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = e.do(t, http.MethodPost, "/ai/conf-router/v1/chat/completions", tok, confChat)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = e.do(t, http.MethodPost, "/ai/conf-sem/v1/chat/completions", tok, `{"model":"auto","messages":[{"role":"user","content":"hello"}]}`)
	require.Equal(t, http.StatusOK, status, "%s", body)
	status, body = e.do(t, http.MethodPost, "/datasource/conf-ds/embeddings", tok, `{"texts":["hello"]}`)
	require.Equal(t, http.StatusOK, status, "%s", body)

	// One event per call, plus the inner /ai/ hop of each router call.
	const want = 7
	require.Eventually(t, func() bool { return len(e.hub.received()) >= want }, 10*time.Second, 25*time.Millisecond,
		"the capture pulse carried the calls: %s", e.hub.summary())

	direct := 0
	for _, p := range e.hub.received() {
		ev := agenttrace.FromProto(p)
		kind := fmt.Sprintf("%s/%s (attempt %d)", ev.Kind, ev.Resource.Name, ev.Attempt)
		id := p.GetIdentity()
		require.NotNil(t, id, "%s has an identity", kind)
		assert.EqualValues(t, confAppID, id.AppId, "%s: the App the client is bound to", kind)
		direct++
		assert.Equal(t, "dana@example.test", id.OnBehalfOf, "%s: on_behalf_of is the token's subject", kind)
		assert.Equal(t, "agent-y", id.ActingAgent, "%s: acting_agent is act.sub", kind)
	}
	assert.Equal(t, want, direct, "every call, tool, datasource and both routers' outer and inner events, carries the identity")
}
