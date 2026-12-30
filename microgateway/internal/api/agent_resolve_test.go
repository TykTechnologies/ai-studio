package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// znqr.12: the gateway's ResolveAgent hook attributes a request to the agent
// App its key, token client, OAuth client or SPIFFE ID is bound to, and
// refuses a suspended one.
func TestResolveAgentHook(t *testing.T) {
	reg := agentregistry.New([]*pb.AgentAppConfig{
		{AppId: 20, Name: "Support bot", AgentType: "support", Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"},
			{Kind: models.AppBindingSPIFFE, Value: "spiffe://example.org/bot"},
			{Kind: models.AppBindingOAuthClient, Value: "mcp-client"},
		}},
		{AppId: 21, Status: models.AgentStatusActive},
		{AppId: 22, Status: models.AgentStatusSuspended},
	})
	issuer := func(slug string) (uint, string) {
		if slug == "test-idp" {
			return 4, "https://idp.example"
		}
		return 0, ""
	}
	hook := newResolveAgentHook(func() *agentregistry.Registry { return reg }, issuer)
	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{ID: id, Verification: authidentity.VerificationVerified}
	}
	identity := func(method string, appID uint, set func(*proxy.AuthIdentity)) *proxy.AuthIdentity {
		id := &proxy.AuthIdentity{Method: method}
		id.AppID = appID
		if set != nil {
			set(id)
		}
		return id
	}

	cases := map[string]struct {
		id    *proxy.AuthIdentity
		agent string
	}{
		"the agent App's own key": {identity(proxy.AuthMethodAppKey, 21, nil), "21"},
		"an ordinary App's key":   {identity(proxy.AuthMethodAppKey, 5, nil), ""},
		"a bound token client": {identity(proxy.AuthMethodToken, 5, func(id *proxy.AuthIdentity) {
			id.Claims = map[string]string{proxy.ClaimTokenIssuer: "test-idp", proxy.ClaimTokenTenantID: "tenant-1"}
			id.Actor = verified("client-a")
			id.Actor.Issuer = "https://idp.example/"
			id.Client = &authidentity.Client{ID: "client-a"}
		}), "20"},
		"an actor of the same name that another issuer names": {identity(proxy.AuthMethodToken, 5, func(id *proxy.AuthIdentity) {
			id.Claims = map[string]string{proxy.ClaimTokenIssuer: "test-idp", proxy.ClaimTokenTenantID: "tenant-1"}
			id.Actor = verified("client-a")
			id.Actor.Issuer = "https://other.example"
		}), ""},
		"the same client under another issuer": {identity(proxy.AuthMethodToken, 5, func(id *proxy.AuthIdentity) {
			id.Claims = map[string]string{proxy.ClaimTokenIssuer: "other-idp", proxy.ClaimTokenTenantID: "tenant-1"}
			id.Actor = verified("client-a")
		}), ""},
		"a bound Studio OAuth client": {identity(proxy.AuthMethodOAuth, 5, func(id *proxy.AuthIdentity) {
			id.Subject = verified("7")
			id.Client = &authidentity.Client{ID: "mcp-client"}
		}), "20"},
		"a bound SPIFFE ID": {identity(proxy.AuthMethodPlugin, 5, func(id *proxy.AuthIdentity) {
			id.CredentialType = authidentity.CredentialSVIDX509
			id.Actor = verified("spiffe://example.org/bot")
		}), "20"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, hook(httptest.NewRequest("GET", "/", nil), c.id))
			assert.Equal(t, c.agent, c.id.AgentID)
			if c.agent == "20" {
				require.NotNil(t, c.id.AgentType)
				assert.Equal(t, authidentity.AgentType{ID: "support", Source: authidentity.AgentTypeRegistry}, *c.id.AgentType)
				assert.Equal(t, "Support bot", c.id.AgentName)
			}
		})
	}

	t.Run("a declared agent type that differs is a conflict", func(t *testing.T) {
		id := identity(proxy.AuthMethodOAuth, 5, func(id *proxy.AuthIdentity) {
			id.Subject = verified("7")
			id.Client = &authidentity.Client{ID: "mcp-client"}
			id.AgentType = &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeDeclared}
		})
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(authidentity.HeaderAgentType, "claude_code")
		require.NoError(t, hook(r, id))
		assert.Equal(t, authidentity.AgentType{ID: "support", Source: authidentity.AgentTypeRegistry}, *id.AgentType, "the registry wins")
		assert.True(t, id.AgentTypeConflict)
	})

	// R7: the agent is the verified actor of its own key, and nobody its
	// subject, whatever the App was stored as.
	t.Run("the agent App's own key names the agent", func(t *testing.T) {
		id := identity(proxy.AuthMethodAppKey, 21, func(id *proxy.AuthIdentity) {
			id.CredentialType = authidentity.CredentialAppSecret
			id.UserID, id.Subject = 7, verified("7")
		})
		require.NoError(t, hook(httptest.NewRequest("GET", "/", nil), id))
		assert.Nil(t, id.Subject)
		assert.Zero(t, id.UserID)
		assert.Equal(t, verified("21"), id.Actor)
	})
	t.Run("a member App's key keeps its user", func(t *testing.T) {
		id := identity(proxy.AuthMethodAppKey, 5, func(id *proxy.AuthIdentity) {
			id.CredentialType = authidentity.CredentialAppSecret
			id.UserID, id.Subject = 7, verified("7")
		})
		require.NoError(t, hook(httptest.NewRequest("GET", "/", nil), id))
		assert.Equal(t, verified("7"), id.Subject)
		assert.Nil(t, id.Actor)
	})
	t.Run("a bound token keeps its subject and actor", func(t *testing.T) {
		id := identity(proxy.AuthMethodOAuth, 20, func(id *proxy.AuthIdentity) {
			id.Subject, id.UserID = verified("7"), 7
			id.Client = &authidentity.Client{ID: "mcp-client"}
		})
		require.NoError(t, hook(httptest.NewRequest("GET", "/", nil), id))
		assert.Equal(t, verified("7"), id.Subject)
		assert.Nil(t, id.Actor)
	})

	t.Run("a suspended agent App is refused", func(t *testing.T) {
		id := identity(proxy.AuthMethodAppKey, 22, nil)
		err := hook(httptest.NewRequest("GET", "/", nil), id)
		var ie *authidentity.Error
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, authidentity.ErrAgentSuspended, ie.Code)
		assert.Empty(t, id.AgentID)
	})
}

// zcgh: the AgentApp hook says which Apps the agent registry holds,
// whatever their status, so a sign-in token is refused on them.
func TestAgentAppHook(t *testing.T) {
	reg := agentregistry.New([]*pb.AgentAppConfig{
		{AppId: 20, Status: models.AgentStatusActive},
		{AppId: 22, Status: models.AgentStatusSuspended},
	})
	hook := newAgentAppHook(func() *agentregistry.Registry { return reg })
	assert.True(t, hook(20))
	assert.True(t, hook(22))
	assert.False(t, hook(5))
	assert.False(t, newAgentAppHook(func() *agentregistry.Registry { return nil })(20), "no snapshot applied yet")
}

// The gateway's auth hooks carry the AgentApp hook (zcgh): without it the
// shared credential validator never learns an App is an agent's.
func TestCreateAuthHooks_SetsAgentApp(t *testing.T) {
	hooks := CreateAuthHooks(&services.ServiceContainer{}, nil)
	require.NotNil(t, hooks.AgentApp)
}

// The gateway's auth hooks report refusals to the container's
// IdentityDenied (TAS-119): without it edges report none.
func TestCreateAuthHooks_ReportsIdentityDenials(t *testing.T) {
	var got []identityaudit.Denial
	hooks := CreateAuthHooks(&services.ServiceContainer{IdentityDenied: func(d identityaudit.Denial) { got = append(got, d) }}, nil)
	require.NotNil(t, hooks.IdentityDenied)
	hooks.IdentityDenied(identityaudit.Denial{AppID: 7})
	assert.Equal(t, []identityaudit.Denial{{AppID: 7}}, got)

	assert.Nil(t, CreateAuthHooks(&services.ServiceContainer{}, nil).IdentityDenied, "without a reporter there is nothing to call")
}

// znqr.39: the OAuthClientAgent hook names the Agent App an oauth_client
// binding of the registry names, so an ID-JAG token is valid for that App
// only; an unbound client has none.
func TestOAuthClientAgentHook(t *testing.T) {
	reg := agentregistry.New([]*pb.AgentAppConfig{
		{AppId: 20, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingOAuthClient, Value: "mcp-client"},
			{Kind: models.AppBindingTokenClient, IssuerId: 4, Value: "token-client"},
		}},
	})
	hook := newOAuthClientAgentHook(func() *agentregistry.Registry { return reg })
	appID, ok := hook("mcp-client")
	assert.True(t, ok)
	assert.EqualValues(t, 20, appID)
	_, ok = hook("token-client")
	assert.False(t, ok, "a token client binding is not an OAuth client binding")
	_, ok = hook("unbound")
	assert.False(t, ok)
}

// TAS-154: without a token binding table WAG tokens have no hook, and are
// refused; an issuer id that does not fit the table's is no other issuer's.
func TestTokenClientAppHook(t *testing.T) {
	assert.Nil(t, CreateAuthHooks(&services.ServiceContainer{}, nil).TokenClientApp)

	hook := newTokenClientAppHook(&services.TokenBindingStore{})
	require.NotNil(t, hook)
	_, ok, err := hook(4, "acme", "agent-1")
	require.NoError(t, err)
	assert.False(t, ok)
	_, ok, err = hook(1<<32+4, "acme", "agent-1")
	require.NoError(t, err)
	assert.False(t, ok)
}

// endpointKeyGateway validates every App key as appID.
type endpointKeyGateway struct {
	services.GatewayServiceInterface
	appID uint
}

func (g *endpointKeyGateway) ValidateAPIToken(string) (*services.TokenValidationResult, error) {
	return &services.TokenValidationResult{AppID: g.appID}, nil
}

// .103: a custom endpoint refuses a suspended agent App by its id, before
// (and whether or not) its App row can be read: here there is no
// management service, so the App is never loaded.
func TestPluginEndpoint_SuspendedAgentAppRefusedWithoutItsRow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reg := agentregistry.NewKnowing([]*pb.AgentAppConfig{
		{AppId: 7301, Status: models.AgentStatusSuspended},
		{AppId: 7302, Status: models.AgentStatusActive},
	}, map[uint32]bool{7303: true})
	serve := func(appID uint) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 33, PluginName: "my-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm,
			Services:      &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: appID}},
			Agents:        func() *agentregistry.Registry { return reg },
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/my-ep/things", nil)
		req.Header.Set("Authorization", "Bearer app-key")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}

	rr, pm := serve(7301)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.Contains(t, rr.Body.String(), authidentity.ErrAgentSuspended)
	assert.Nil(t, pm.got, "the plugin is not called")

	// Without its row an active agent App is not served either.
	rr, pm = serve(7302)
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	assert.Nil(t, pm.got, "the plugin is not called")
	dropCachedApps(t, 7302)
	endpointAppCache.set(7302, &pb.App{Id: 7302, IsActive: true})
	rr, pm = serve(7302)
	assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.NotNil(t, pm.got, "an active agent App is served")

	// .299: an agent this gateway has no entry for cannot be checked.
	rr, pm = serve(7303)
	assert.Equal(t, http.StatusServiceUnavailable, rr.Code)
	assert.NotEmpty(t, rr.Header().Get("Retry-After"))
	assert.Nil(t, pm.got, "the plugin is not called")
}
