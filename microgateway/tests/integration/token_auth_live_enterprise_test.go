//go:build enterprise && live

// tests/integration/token_auth_live_enterprise_test.go
//
// TAS-51 criterion 1 against real identity providers: a client-credentials
// token from Auth0 or Microsoft Entra ID authenticates on an assembled
// microgateway with no plugins and resolves to the App its client is bound
// to, and the refusals a real token can produce are 401s with their reason
// logged.
//
// Credentials come from the environment, never the tree. Load them from
// test-secrets/vendors.env:
//
//	set -a; . <core checkout>/test-secrets/vendors.env; set +a
//	cd microgateway && GOWORK=off go test -tags "enterprise live" -count=1 -run TestTokenAuthLive -v ./tests/integration/
//
// Each IdP skips when its variables are missing.
package integration

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

const (
	liveIssuerID   = 21
	liveAppID      = 80
	liveInactiveID = 81
)

// liveIDP is a real identity provider's client-credentials app and how its
// tokens name the tenant and the client.
type liveIDP struct {
	slug, issuer, tokenURL, audience string
	clientID, clientSecret           string
	form                             map[string]string // extra token request fields
	tenantClaim, clientIDClaim       string
	tenant                           string // the tenant claim's value
}

// auth0IDP is the Auth0 M2M app (AUTH0_*). Auth0 access tokens (RFC 9068)
// carry no tenant claim and no azp: the issuer stands for the tenant and the
// client is in client_id.
func auth0IDP(t *testing.T) liveIDP {
	t.Helper()
	domain, id, secret, aud := os.Getenv("AUTH0_DOMAIN"), os.Getenv("AUTH0_CLIENT_ID"), os.Getenv("AUTH0_CLIENT_SECRET"), os.Getenv("AUTH0_AUDIENCE")
	if domain == "" || id == "" || secret == "" || aud == "" {
		t.Skip("AUTH0_DOMAIN, AUTH0_CLIENT_ID, AUTH0_CLIENT_SECRET and AUTH0_AUDIENCE must be set")
	}
	issuer := "https://" + domain + "/"
	return liveIDP{
		slug: "auth0", issuer: issuer, tokenURL: issuer + "oauth/token", audience: aud,
		clientID: id, clientSecret: secret, form: map[string]string{"audience": aud},
		tenantClaim: "iss", clientIDClaim: "client_id", tenant: issuer,
	}
}

// entraIDP is the Entra ID app registration (ENTRA_*). Its v2.0 tokens fit
// the default claims (tenant tid, client azp); aud is the API's bare app ID,
// so the audience is ENTRA_SCOPE (api://<app id>/.default) without its URI
// parts, which assumes the default App ID URI. ENTRA_TENANT_ID is the tenant
// GUID (the tid claim), not a domain.
func entraIDP(t *testing.T) liveIDP {
	t.Helper()
	tenant, id, secret, scope := os.Getenv("ENTRA_TENANT_ID"), os.Getenv("ENTRA_CLIENT_ID"), os.Getenv("ENTRA_CLIENT_SECRET"), os.Getenv("ENTRA_SCOPE")
	if tenant == "" || id == "" || secret == "" || scope == "" {
		t.Skip("ENTRA_TENANT_ID, ENTRA_CLIENT_ID, ENTRA_CLIENT_SECRET and ENTRA_SCOPE must be set")
	}
	base := "https://login.microsoftonline.com/" + tenant
	return liveIDP{
		slug: "entra", issuer: base + "/v2.0", tokenURL: base + "/oauth2/v2.0/token",
		audience: strings.TrimSuffix(strings.TrimPrefix(scope, "api://"), "/.default"),
		clientID: id, clientSecret: secret, form: map[string]string{"scope": scope},
		tenant: tenant,
	}
}

// token gets a client-credentials access token.
func (p liveIDP) token(t *testing.T) string {
	t.Helper()
	// Form-encoded (RFC 6749 4.4.2): Entra accepts nothing else.
	req := url.Values{"grant_type": {"client_credentials"}, "client_id": {p.clientID}, "client_secret": {p.clientSecret}}
	for k, v := range p.form {
		req.Set(k, v)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).PostForm(p.tokenURL, req)
	require.NoError(t, err)
	defer resp.Body.Close()
	// The error body is not logged: it can echo the request.
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s token request refused", p.slug)
	var out struct {
		AccessToken string `json:"access_token"`
	}
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	require.NotEmpty(t, out.AccessToken)
	return out.AccessToken
}

// jwtClaims decodes a token's payload (not verified: the edge does that).
func jwtClaims(t *testing.T, tok string) map[string]any {
	t.Helper()
	parts := strings.Split(tok, ".")
	require.Len(t, parts, 3)
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	require.NoError(t, err)
	var c map[string]any
	require.NoError(t, json.Unmarshal(payload, &c))
	return c
}

// liveEdgeOpts vary the edge's issuer and bindings per scenario.
type liveEdgeOpts struct {
	issuerURL, audience        string
	tenantClaim, clientIDClaim string // "" keeps the defaults (tid, azp)
	tenant, client             string // bound to the active App
	inactive                   bool   // bind the client to an inactive App instead
	subjectMode                string // "" keeps the default (auto)
}

// newLiveEdge starts a microgateway with no plugins: one LLM on a mock
// upstream with token auth on, the issuer, and the client binding.
func newLiveEdge(t *testing.T, o liveEdgeOpts) *confEdge {
	t.Helper()
	t.Setenv(netguard.EnvAllowInternal, "true") // the mock upstream is on 127.0.0.1
	e := &confEdge{logs: &confLog{}, resolver: &pendingResolver{}}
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

	e.backend = mockllm.NewMockLLMBackend()
	t.Cleanup(e.backend.Close)

	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{
		Type: "sqlite", DSN: filepath.Join(t.TempDir(), "live.db"),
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
	upstreamKey, err := container.Crypto.Encrypt("mock-upstream-key")
	require.NoError(t, err)

	created := timestamppb.New(time.Now().Add(-time.Hour))
	snapshot := &pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().Unix()), Checksum: "token-auth-live", SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{{
			Id: confLLMID, Name: "conf-llm", Slug: "conf-llm", Vendor: "openai", Endpoint: e.backend.URL,
			ApiKeyEncrypted: upstreamKey, DefaultModel: "gpt-4", IsActive: true, CreatedAt: created, UpdatedAt: created,
			TokenAuth: &pb.EndpointTokenAuthConfig{Enabled: true},
		}},
		Apps: []*pb.AppConfig{
			{Id: liveAppID, Name: "live", IsActive: true, LlmIds: []uint32{confLLMID}, CreatedAt: created, UpdatedAt: created},
			{Id: liveInactiveID, Name: "live-inactive", IsActive: false, LlmIds: []uint32{confLLMID}, CreatedAt: created, UpdatedAt: created},
		},
		TokenIssuers: []*pb.TokenIssuerConfig{{
			Id: liveIssuerID, Slug: "live", Name: "live", IssuerUrl: o.issuerURL, Audience: o.audience,
			TenantClaim: o.tenantClaim, ClientIdClaim: o.clientIDClaim, Enabled: true,
			SubjectMode: o.subjectMode,
		}},
		TokenAuthSettings: &pb.TokenAuthSettingsConfig{JwksCacheTtlSeconds: 3600, JwksMaxStaleSeconds: 86400, TokenLeewaySeconds: 30},
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snapshot))

	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	// The control plane's first message, without agents.
	t.Cleanup(services.ForgetAgents)
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
	app := uint32(liveAppID)
	if o.inactive {
		app = liveInactiveID
	}
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: liveIssuerID, TenantId: o.tenant, ClientId: o.client, AppId: app},
	}))))
	container.TokenBindings = store
	container.TokenClients = e.resolver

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

// TestTokenAuthLive is criterion 1 for each IdP with credentials set.
func TestTokenAuthLive(t *testing.T) {
	for _, tc := range []struct {
		name string
		get  func(*testing.T) liveIDP
	}{{"auth0", auth0IDP}, {"entra", entraIDP}} {
		t.Run(tc.name, func(t *testing.T) { runLiveIDP(t, tc.get(t)) })
	}
}

func runLiveIDP(t *testing.T, idp liveIDP) {
	tok := idp.token(t)
	tokens := []string{tok}
	mapped := liveEdgeOpts{
		issuerURL: idp.issuer, audience: idp.audience,
		tenantClaim: idp.tenantClaim, clientIDClaim: idp.clientIDClaim,
		tenant: idp.tenant, client: idp.clientID,
	}

	// refused sends tok to an edge built with o and expects a 401 with reason.
	refused := func(t *testing.T, o liveEdgeOpts, tok, reason string) {
		t.Helper()
		e := newLiveEdge(t, o)
		status, body := e.chat(t, tok)
		require.Equal(t, http.StatusUnauthorized, status, "%s", body)
		want := `{"status":401,"message":"invalid_token","error":"invalid_token"}`
		if tok == "" {
			want = `{"status":401,"message":"invalid credential"}`
		}
		assert.JSONEq(t, want, string(body))
		assert.Zero(t, e.backend.GetRequestCount(), "nothing went upstream")
		e.refusalLogged(t, 0, reason)
		for _, s := range tokens {
			assert.NotContains(t, e.logs.String(), s, "a token in the log")
		}
	}

	t.Run("the token resolves to the bound App and is served", func(t *testing.T) {
		e := newLiveEdge(t, mapped)
		start := time.Now()
		status, body := e.chat(t, tok)
		require.Equal(t, http.StatusOK, status, "%s", body)
		t.Logf("first request (discovery + JWKS + upstream): %s", time.Since(start).Round(time.Millisecond))
		assert.EqualValues(t, 1, e.backend.GetRequestCount(), "served upstream")
		assert.Empty(t, e.logs.lines("Token auth refused the request"))

		// The analytics record names the bound App and the token's identity.
		claims := jwtClaims(t, tok)
		sub, _ := claims["sub"].(string)
		require.NotEmpty(t, sub)
		ev := waitForIdentityEvent(t, e.db, sub)
		assert.EqualValues(t, liveAppID, ev.AppID, "the App the client is bound to")
		assert.Equal(t, idp.clientID, ev.ActingAgent, "the acting agent is the client")

		accepted := e.authSpan(t, 0, "")
		assert.Equal(t, "token", accepted["aistudio.auth.method"])
		assert.Equal(t, "live", accepted["aistudio.auth.issuer"])
		assert.NotContains(t, e.logs.String(), tok, "the token in the log")

		start = time.Now()
		status, body = e.chat(t, tok)
		require.Equal(t, http.StatusOK, status, "%s", body)
		t.Logf("second request (cached keys): %s", time.Since(start).Round(time.Millisecond))
	})

	t.Run("refusals", func(t *testing.T) {
		parts := strings.Split(tok, ".")
		require.Len(t, parts, 3)
		tampered := parts[0] + "." + parts[1] + "." + strings.Repeat("A", len(parts[2]))
		tokens = append(tokens, tampered)

		t.Run("no credential", func(t *testing.T) { refused(t, mapped, "", "missing_credential") })
		t.Run("bad signature", func(t *testing.T) { refused(t, mapped, tampered, "bad_signature") })
		t.Run("unknown issuer", func(t *testing.T) {
			o := mapped
			o.issuerURL = "https://other-issuer.example.test/"
			refused(t, o, tok, "unknown_issuer")
		})
		t.Run("wrong audience", func(t *testing.T) {
			o := mapped
			o.audience = "api://not-this-api"
			refused(t, o, tok, "wrong_audience")
		})
		// These tokens' sub differs from the client ID, so in subject mode
		// auto an unbound client's is taken for a person's.
		service := mapped
		service.subjectMode = tokenauth.SubjectModeNever
		t.Run("unbound client", func(t *testing.T) {
			o := service
			o.client = "some-other-client"
			refused(t, o, tok, "unknown_client")
		})
		t.Run("client bound in another tenant", func(t *testing.T) {
			o := service
			o.tenant = "some-other-tenant"
			refused(t, o, tok, "unknown_client")
		})
		t.Run("inactive App", func(t *testing.T) {
			o := mapped
			o.inactive = true
			refused(t, o, tok, "app_inactive")
		})
		if idp.tenantClaim != "" || idp.clientIDClaim != "" {
			// The issuer must name the IdP's claims: with the defaults (tid,
			// azp) its tokens carry neither.
			t.Run("default claim names", func(t *testing.T) {
				o := mapped
				o.tenantClaim, o.clientIDClaim = "", ""
				refused(t, o, tok, "claim_mismatch")
			})
		}
	})
}
