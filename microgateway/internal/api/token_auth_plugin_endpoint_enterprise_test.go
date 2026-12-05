//go:build enterprise

package api

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"

	// The token validator, as the enterprise microgateway main registers it.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/edge"
)

// A custom endpoint whose plugin has token auth on, with real JWTs (TAS-51
// [12/14]): the enterprise validator against an IdP's JWKS over TLS, the
// issuer installed from a snapshot, the client looked up in the binding
// table and its App in the edge database. A valid token reaches the
// endpoint plugin with its subject and actor; a refused one is a 401 with
// no detail and never reaches it.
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
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: "1", Checksum: "plugin-endpoint-token-auth", SnapshotTime: timestamppb.Now(),
		Apps: []*pb.AppConfig{
			{Id: 7301, Name: "active", IsActive: true, CreatedAt: created, UpdatedAt: created},
			{Id: 7302, Name: "inactive", IsActive: false, CreatedAt: created, UpdatedAt: created},
		},
		TokenIssuers: []*pb.TokenIssuerConfig{{Id: 4, Slug: "idp", Name: "IdP", IssuerUrl: issuerURL, JwksUri: idp.URL + "/keys", Audience: audience,
			CaBundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.Certificate().Raw})), Enabled: true}},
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

	serve := func(authorization string) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 34, PluginName: "tok-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm, PluginAuth: pluginAuth, TokenAuth: hook,
			Services: &services.ServiceContainer{Management: services.NewManagementService(db, database.NewRepository(db), nil)},
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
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
		"unbound client": token(map[string]any{"azp": "client-z"}),
		"inactive App":   token(map[string]any{"azp": "client-off"}),
		"no credential":  "",
		"an App key":     "Bearer sk-app-key",
	} {
		t.Run("refused: "+name, func(t *testing.T) {
			rr, pm := serve(authorization)
			require.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
			assert.JSONEq(t, `{"error":"invalid credential"}`, rr.Body.String())
			assert.Nil(t, pm.got)
		})
	}
	assert.Zero(t, pluginCalls, "auth plugins are never asked: native token auth decides")
}
