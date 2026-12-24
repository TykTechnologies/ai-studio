//go:build enterprise

package api

import (
	"bytes"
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
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"

	// The token validator, as the enterprise microgateway main registers it.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/edge"
)

// groupsHubDown is a control plane that cannot update a user's groups. It
// takes the reports that follow: a failed one is logged in the background,
// while the test replaces the logger.
type groupsHubDown struct{}

func (groupsHubDown) SyncTokenUser(_ context.Context, req *pb.SyncTokenUserRequest) (*pb.SyncTokenUserResponse, error) {
	if req.Report {
		return &pb.SyncTokenUserResponse{Status: pb.SyncTokenUserResponse_SYNCED}, nil
	}
	return nil, errors.New("not connected")
}

// A custom endpoint whose plugin has token auth on, with real JWTs (TAS-51
// [12/14]): the enterprise validator against an IdP's JWKS over TLS, the
// issuer installed from a snapshot, the client looked up in the binding
// table and its App in the edge database. A valid token reaches the
// endpoint plugin with its subject and actor; a refused one is a 401 with
// no detail, or a 403 with the code of a project or identity refusal, and
// never reaches it.
func TestPluginEndpoint_TokenAuthRealTokens(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	const issuerURL, audience = "https://idp.example.test/plugin-endpoint", "api://plugin"

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	b64 := base64.RawURLEncoding.EncodeToString
	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]any{{
			"kty": "RSA", "use": "sig", "kid": "k1", "alg": "RS256",
			"n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes()),
		}}})
	}))
	t.Cleanup(idp.Close)
	token := func(over map[string]any) string {
		claims := map[string]any{"iss": issuerURL, "aud": audience, "tid": "t", "azp": "client-a", "sub": "alice@example.test",
			"exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()}
		for k, v := range over {
			claims[k] = v
		}
		h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
		c, _ := json.Marshal(claims)
		input := b64(h) + "." + b64(c)
		d := sha256.Sum256([]byte(input))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, d[:])
		require.NoError(t, err)
		return "Bearer " + input + "." + b64(sig)
	}

	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_token_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, database.Migrate(db))
	created := timestamppb.New(time.Now().Add(-time.Hour))
	issuer := &pb.TokenIssuerConfig{Id: 4, Slug: "idp", Name: "IdP", IssuerUrl: issuerURL, JwksUri: idp.URL + "/keys", Audience: audience,
		CaBundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})), Enabled: true}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: "1", Checksum: "plugin-endpoint-token-auth", SnapshotTime: timestamppb.Now(),
		Apps: []*pb.AppConfig{
			{Id: 7301, Name: "active", IsActive: true, CreatedAt: created, UpdatedAt: created},
			{Id: 7302, Name: "inactive", IsActive: false, CreatedAt: created, UpdatedAt: created},
		},
		TokenIssuers: []*pb.TokenIssuerConfig{issuer},
	}))
	// The plugin's token auth, as the snapshot's PluginConfig.token_auth
	// lands (the plugin row itself needs its binary).
	require.NoError(t, db.Create(&database.EndpointTokenAuth{ObjectType: proxy.AuthTargetPlugin, ObjectID: 34}).Error)
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: 4, TenantId: "t", ClientId: "client-a", AppId: 7301},
		{IssuerId: 4, TenantId: "t", ClientId: "client-off", AppId: 7302},
	}))))
	hook := newTokenAuthHook(services.NewTokenAuthenticator(db, func(string) (string, error) { return "", fmt.Errorf("no headers") }, store))
	pluginCalls := 0
	pluginAuth := func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
		pluginCalls++
		return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: 7301}, nil
	}

	project, repeat := "", 1 // X-Tyk-Project, and how often serve sends the request
	serve := func(authorization string) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 34, PluginName: "tok-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm, PluginAuth: pluginAuth, TokenAuth: hook,
			Services: &services.ServiceContainer{Management: services.NewManagementService(db, database.NewRepository(db), nil)},
		}))
		var rr *httptest.ResponseRecorder
		for range max(repeat, 1) {
			req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
			if authorization != "" {
				req.Header.Set("Authorization", authorization)
			}
			if project != "" {
				req.Header.Set(projects.HeaderProject, project)
			}
			rr = httptest.NewRecorder()
			router.ServeHTTP(rr, req)
		}
		return rr, pm
	}

	t.Run("a valid token reaches the endpoint as its client's App", func(t *testing.T) {
		rr, pm := serve(token(map[string]any{"act": map[string]any{"sub": "agent-x"}}))
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NotNil(t, pm.got)
		assert.EqualValues(t, 7301, pm.got.App.GetId())
		assert.Equal(t, "alice@example.test", pm.got.Subject)
		assert.Equal(t, "agent-x", pm.got.Claims["auth_actor"])
		assert.Equal(t, "idp", pm.got.Claims[proxy.ClaimTokenIssuer])
		assert.Equal(t, "client-a", pm.got.Claims[proxy.ClaimTokenClientID])
	})
	for name, authorization := range map[string]string{
		"expired":        token(map[string]any{"exp": time.Now().Add(-time.Hour).Unix()}),
		"wrong audience": token(map[string]any{"aud": "api://other"}),
		"inactive App":   token(map[string]any{"azp": "client-off"}),
		"no credential":  "",
		"an App key":     "Bearer sk-app-key",
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			rr, pm := serve(authorization)
			require.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
			want, challenge := `{"error":"invalid credential"}`, ""
			if tokenauth.LooksLikeJWT(authorization) {
				want = `{"error":"invalid_token"}`
				challenge = proxy.IdentityChallenge(authidentity.NewError(authidentity.ErrInvalidToken, ""))
			}
			assert.JSONEq(t, want, rr.Body.String())
			assert.Equal(t, challenge, rr.Header().Get("WWW-Authenticate"))
			assert.Nil(t, pm.got)
		})
	}
	t.Run("refused with its code: an unbound client's user nobody linked", func(t *testing.T) {
		rr, pm := serve(token(map[string]any{"azp": "client-z"}))
		require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"error":"subject_not_provisioned"}`, rr.Body.String())
		assert.Nil(t, pm.got)
	})
	assert.Zero(t, pluginCalls, "auth plugins are never asked: native token auth decides")

	// A token acting as its user (TAS-84 znqr.313), through the hooks the
	// Microgateway builds (CreateAuthHooks): the edge's credential list
	// says whether it can serve one. The user's entitlements name no plugin
	// endpoints, so a user it can serve is refused as such.
	syncUser := func(version string) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-user-tokens-" + version, SnapshotTime: timestamppb.Now(),
			Apps: []*pb.AppConfig{{Id: 7303, Name: "member", IsActive: true, CreatedAt: created, UpdatedAt: created,
				UserId: 42, ProjectId: 1, ProjectCode: "PROJ-A", ManagedByProject: true}},
			ProjectSettings: &pb.ProjectSettingsConfig{PersonalKeysEnabled: true},
			TokenIssuers:    []*pb.TokenIssuerConfig{issuer},
		}))
	}
	syncUser("2")
	require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, Subject: "alice@example.test", UserId: 42, DefaultProjectId: 1, HasMemberApp: true,
		IssuerKey: models.TokenIssuerLinkKey(issuerURL, issuer.SubjectClaim, issuer.Adapter), Entitlements: &pb.UserEntitlements{}}}))
	hasher, err := credhash.New("0123456789abcdef0123456789abcdef")
	require.NoError(t, err)
	hybrid := services.NewHybridGatewayService(db, database.NewRepository(db), "", config.HubSpokeConfig{}, hasher)
	t.Cleanup(hybrid.Stop)
	var users services.TokenUserSyncer
	asUser := func() *httptest.ResponseRecorder {
		hook = CreateAuthHooks(&services.ServiceContainer{DB: db, TokenBindings: store, GatewayService: hybrid, TokenUsers: users}, nil).TokenAuth
		rr, pm := serve(token(map[string]any{"azp": "client-z"}))
		assert.Nil(t, pm.got)
		return rr
	}
	rr := asUser()
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"user_tokens_unavailable"}`, rr.Body.String(), "no full credential sync")

	list, err := services.NewCredentialSync(db, time.Hour)
	require.NoError(t, err)
	hybrid.SetCredentialSync(list)
	rr = asUser()
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, "the list has not synced yet: %s", rr.Body.String())
	assert.Equal(t, "5", rr.Header().Get("Retry-After"))
	assert.Contains(t, rr.Body.String(), `"code":"credential_check_unavailable"`, "the body of the other routes")

	require.NoError(t, list.Sync(context.Background(), memberCredential{}))
	rr = asUser()
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"subject_not_entitled"}`, rr.Body.String(), "a current list: the user is served, narrowed")

	// An issuer that decides the groups: the control plane is asked, and
	// while it cannot say, the client is told to retry (TAS-84 znqr.312).
	// The reason is logged where it is known, not with the warning that other
	// failing checks share.
	users, issuer.GroupsClaim = groupsHubDown{}, "groups"
	syncUser("2-groups")
	var groupsLog bytes.Buffer
	unlogged := log.Logger
	log.Logger = zerolog.New(&groupsLog)
	rr = asUser()
	log.Logger = unlogged
	assert.Contains(t, groupsLog.String(), "not connected")
	assert.NotContains(t, groupsLog.String(), "answering 503")
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Equal(t, "5", rr.Header().Get("Retry-After"))
	assert.Contains(t, rr.Body.String(), `"code":"credential_check_unavailable"`)
	users, issuer.GroupsClaim = nil, ""
	syncUser("2-again")

	// Every project refusal keeps its status and code, as on the other
	// routes, and a refusal every request repeats is logged once.
	project = "PROJ-OTHER"
	rr = asUser()
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"project_not_allowed"}`, rr.Body.String())
	project = ""
	require.NoError(t, db.Model(&database.SyncedCredential{}).Where("app_id = ?", 7303).Update("active", false).Error)
	var logs bytes.Buffer
	prev := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = prev })
	repeat = 3
	rr = asUser()
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"membership_suspended"}`, rr.Body.String())
	assert.Equal(t, 1, strings.Count(logs.String(), `"message":"project refusal"`), logs.String())

	logs.Reset()
	list, err = services.NewCredentialSync(db, time.Nanosecond) // past its max age at once
	require.NoError(t, err)
	hybrid.SetCredentialSync(list)
	rr = asUser()
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
	assert.Equal(t, 1, strings.Count(logs.String(), "answering 503 on the plugin endpoint"), logs.String())

	// Identity refusals keep their code too: the client of a suspended
	// agent, and a verified user this edge does not know.
	agents := func(version string, list ...*pb.AgentAppConfig) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-agents-" + version, SnapshotTime: timestamppb.Now(),
			TokenIssuers: []*pb.TokenIssuerConfig{issuer}, AgentApps: list,
		}))
	}
	agents("3", &pb.AgentAppConfig{AppId: 7301, Status: models.AgentStatusSuspended,
		Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "t", Value: "client-a"}}})
	t.Cleanup(func() { agents("4") }) // the registry is process-wide
	logs.Reset()
	rr, pm := serve(token(nil))
	assert.Nil(t, pm.got)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"agent_suspended"}`, rr.Body.String())
	assert.Equal(t, 1, strings.Count(logs.String(), `"message":"identity refusal"`), logs.String())
	rr, pm = serve(token(map[string]any{"azp": "client-z", "sub": "carol@example.test"}))
	assert.Nil(t, pm.got)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.JSONEq(t, `{"error":"subject_not_provisioned"}`, rr.Body.String())
}

// memberCredential syncs the live key of member App 7303.
type memberCredential struct{}

func (memberCredential) SyncCredentials(_ context.Context, _ uint64, apply func(*services.CredentialSyncPage) error) error {
	return apply(&services.CredentialSyncPage{Full: true, Last: true, Watermark: 1, Credentials: []services.SyncedCredentialUpdate{
		{CredentialID: 1, SecretHash: "h", AppID: 7303, Active: true, UpdatedAt: time.Now()}}})
}
