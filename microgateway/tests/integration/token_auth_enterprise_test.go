//go:build enterprise

// tests/integration/token_auth_enterprise_test.go
//
// Native token auth (TAS-51) through the assembled microgateway: the
// enterprise validator (registered in TestMain), issuers and endpoint
// settings installed from a configuration snapshot, the client bound to an
// App in the binding table, an identity provider serving its JWKS over TLS,
// and a mock OpenAI-compatible upstream.
package integration

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	tokenAuthIssuerURL = "https://idp.example.test/tenant-1/v2.0"
	tokenAuthAudience  = "api://gateway"
	tokenAuthAppKey    = "9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0b9c8d7e6f5a4b3c2d1e0f9a8b"
)

// testIDP is an identity provider serving one RSA key as a JWKS over TLS.
type testIDP struct {
	*httptest.Server
	key *rsa.PrivateKey
}

func newTestIDP(t *testing.T) *testIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	p := &testIDP{key: key}
	p.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/keys" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": b64url(key.N.Bytes()), "e": b64url(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(p.Close)
	return p
}

func b64url(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (p *testIDP) caPEM() string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: p.Certificate().Raw}))
}

// token signs claims (valid ones for client-a, with overrides; a nil value
// deletes a claim) with RS256.
func (p *testIDP) token(t *testing.T, over map[string]any) string {
	t.Helper()
	claims := map[string]any{
		"iss": tokenAuthIssuerURL, "aud": tokenAuthAudience, "tid": "tenant-1", "azp": "client-a",
		"sub": "alice@example.test", "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix(),
	}
	for k, v := range over {
		if v == nil {
			delete(claims, k)
		} else {
			claims[k] = v
		}
	}
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(claims)
	input := b64url(h) + "." + b64url(c)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, digest[:])
	require.NoError(t, err)
	return input + "." + b64url(sig)
}

type tokenAuthEdge struct {
	baseURL  string
	db       *gorm.DB
	backend  *mockllm.MockLLMBackend
	snapshot *pb.ConfigurationSnapshot   // the snapshot the edge booted from
	store    *services.TokenBindingStore // the binding table and token user links
}

// setupTokenAuthEdge boots the microgateway from a snapshot with two LLMs:
// "tok-only" (token auth on, tokens only) and "tok-keys" (token auth on,
// App keys accepted too), both granted to App 7, which client-a of the
// issuer is bound to. App 7 also has an App key. extend, when given,
// changes the snapshot before it is applied.
func setupTokenAuthEdge(t *testing.T, idp *testIDP, extend ...func(*pb.ConfigurationSnapshot)) *tokenAuthEdge {
	t.Helper()
	return setupTokenAuthEdgeWith(t, idp, nil, extend...)
}

// setupTokenAuthEdgeWith is setupTokenAuthEdge with the gateway's
// configuration and services changed by prepare before it is built.
func setupTokenAuthEdgeWith(t *testing.T, idp *testIDP, prepare func(*config.Config, *services.ServiceContainer), extend ...func(*pb.ConfigurationSnapshot)) *tokenAuthEdge {
	t.Helper()
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	backend := mockllm.NewMockLLMBackend()
	t.Cleanup(backend.Close)

	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{
		Type: "sqlite", DSN: filepath.Join(t.TempDir(), "tokenauth.db"),
		MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil {
			_ = sqlDB.Close()
		}
	})
	require.NoError(t, mgwdb.Migrate(db))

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
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
	}
	container, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)
	apiKey, err := container.Crypto.Encrypt("mock-upstream-key")
	require.NoError(t, err)

	created := timestamppb.New(time.Now().Add(-time.Hour))
	llm := func(id uint32, slug string, allowKeys bool) *pb.LLMConfig {
		return &pb.LLMConfig{
			Id: id, Name: slug, Slug: slug, Vendor: "openai", Endpoint: backend.URL,
			ApiKeyEncrypted: apiKey, DefaultModel: "gpt-4", IsActive: true, CreatedAt: created, UpdatedAt: created,
			TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true, IssuerIds: []uint32{4}, AllowAppKeys: allowKeys},
		}
	}
	snapshot := &pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().Unix()), Checksum: "token-auth", SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{llm(1, "tok-only", false), llm(2, "tok-keys", true)},
		Apps: []*pb.AppConfig{
			{Id: 7, Name: "token-app", IsActive: true, LlmIds: []uint32{1, 2}, CreatedAt: created, UpdatedAt: created},
			{Id: 8, Name: "inactive-app", IsActive: false, LlmIds: []uint32{1}, CreatedAt: created, UpdatedAt: created},
		},
		TokenIssuers: []*pb.TokenIssuerConfig{{
			Id: 4, Slug: "test-idp", Name: "Test IdP", IssuerUrl: tokenAuthIssuerURL, JwksUri: idp.URL + "/keys",
			Audience: tokenAuthAudience, CaBundle: idp.caPEM(), Enabled: true,
		}},
	}
	for _, f := range extend {
		f(snapshot)
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
	require.NoError(t, db.Create(&mgwdb.APIToken{Token: tokenAuthAppKey, Name: "token-app-key", AppID: 7, IsActive: true}).Error)

	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	// The control plane's first message, without agents.
	t.Cleanup(services.ForgetAgents)
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
	table := tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-a", AppId: 7},
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-off", AppId: 8},
	})
	require.NoError(t, store.Apply(tokenbinding.Full(table)))
	container.TokenBindings = store
	if prepare != nil {
		prepare(cfg, container)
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
	edge := &tokenAuthEdge{baseURL: fmt.Sprintf("http://127.0.0.1:%d", port), db: db, backend: backend, snapshot: snapshot, store: store}
	waitForHealthy(t, edge.baseURL)
	return edge
}

// waitForIdentityEvent polls the edge analytics for an event recorded for
// whom.
func waitForIdentityEvent(t *testing.T, db *gorm.DB, whom string) mgwdb.AnalyticsEvent {
	t.Helper()
	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		return db.Where("on_behalf_of = ?", whom).First(&ev).Error == nil
	}, 15*time.Second, 100*time.Millisecond, "no analytics event on behalf of %s", whom)
	return ev
}

func TestTokenAuth_EndToEnd(t *testing.T) {
	idp := newTestIDP(t)
	edge := setupTokenAuthEdge(t, idp)
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`
	valid := idp.token(t, nil)

	for name, tc := range map[string]struct{ path, body string }{
		"native /llm/rest": {"/llm/rest/tok-only/v1/chat/completions", chat},
		"per-route /ai":    {"/ai/tok-only/v1/chat/completions", chat},
		"unified /v1":      {"/v1/chat/completions", `{"model":"tok-only/gpt-4","messages":[{"role":"user","content":"hello"}]}`},
	} {
		t.Run(name+" serves a valid token", func(t *testing.T) {
			before := edge.backend.GetRequestCount()
			status, body := gatewayPost(t, edge.baseURL+tc.path, valid, tc.body)
			require.Equal(t, http.StatusOK, status, "%s", body)
			assert.Equal(t, before+1, edge.backend.GetRequestCount(), "the request reached the upstream")
		})
	}

	t.Run("the identity is recorded", func(t *testing.T) {
		ev := waitForIdentityEvent(t, edge.db, "alice@example.test")
		assert.Equal(t, "client-a", ev.ActingAgent, "azp is the acting agent")
		assert.EqualValues(t, 7, ev.AppID, "the App the client is bound to")
	})

	t.Run("a delegated token records its actor", func(t *testing.T) {
		tok := idp.token(t, map[string]any{"sub": "bob@example.test", "act": map[string]any{"sub": "agent-x"}})
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-only/v1/chat/completions", tok, chat)
		require.Equal(t, http.StatusOK, status, "%s", body)
		assert.Equal(t, "agent-x", waitForIdentityEvent(t, edge.db, "bob@example.test").ActingAgent)
	})

	t.Run("a large body is not read by token auth", func(t *testing.T) {
		big := `{"model":"gpt-4","messages":[{"role":"user","content":"` + strings.Repeat("a", 6<<20) + `"}]}`
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-only/v1/chat/completions", valid, big)
		require.Equal(t, http.StatusOK, status, "%.200s", body)
	})

	refused := map[string]string{
		"expired":        idp.token(t, map[string]any{"exp": time.Now().Add(-time.Hour).Unix(), "iat": time.Now().Add(-2 * time.Hour).Unix()}),
		"wrong audience": idp.token(t, map[string]any{"aud": "api://other"}),
		// The subject is the client: no user subject, so unknown_client
		// (a verified user subject is subject_not_provisioned, R12).
		"unbound client": idp.token(t, map[string]any{"azp": "client-z", "sub": "client-z"}),
		"inactive App":   idp.token(t, map[string]any{"azp": "client-off"}),
		"tampered":       valid[:len(valid)-4] + "AAAA",
		"App key":        tokenAuthAppKey,
		"no credential":  "",
	}
	for name, credential := range refused {
		t.Run("refuses: "+name, func(t *testing.T) {
			before := edge.backend.GetRequestCount()
			status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-only/v1/chat/completions", credential, chat)
			assert.Equal(t, http.StatusUnauthorized, status, "%s", body)
			want := `{"status":401,"message":"invalid_token","error":"invalid_token"}`
			if credential == "" || credential == tokenAuthAppKey {
				want = `{"status":401,"message":"invalid credential"}`
			}
			assert.JSONEq(t, want, string(body), "no detail beyond this")
			assert.Equal(t, before, edge.backend.GetRequestCount(), "nothing went upstream")
		})
	}

	// Contract R12 (znqr.27): an unbound client whose token has a verified
	// user subject with no user on the edge is refused as not provisioned.
	t.Run("refuses: unbound client, unlinked user subject", func(t *testing.T) {
		before := edge.backend.GetRequestCount()
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-only/v1/chat/completions", idp.token(t, map[string]any{"azp": "client-z"}), chat)
		assert.Equal(t, http.StatusForbidden, status, "%s", body)
		assert.Contains(t, string(body), "subject_not_provisioned")
		assert.Equal(t, before, edge.backend.GetRequestCount(), "nothing went upstream")
	})

	t.Run("an endpoint that accepts App keys serves both", func(t *testing.T) {
		for _, credential := range []string{tokenAuthAppKey, valid} {
			status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions", credential, chat)
			assert.Equal(t, http.StatusOK, status, "%s", body)
		}
		expired := refused["expired"]
		status, _ := gatewayPost(t, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions", expired, chat)
		assert.Equal(t, http.StatusUnauthorized, status, "a JWT never falls back to App keys")
	})
}
