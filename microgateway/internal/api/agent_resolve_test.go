package api

import (
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// znqr.12: the gateway's ResolveAgent hook attributes a request to the agent
// App its key, token client, OAuth client or SPIFFE ID is bound to, and
// refuses a suspended one.
func TestResolveAgentHook(t *testing.T) {
	reg := agentregistry.New([]*pb.AgentAppConfig{
		{AppId: 20, AgentType: "support", Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"},
			{Kind: models.AppBindingSPIFFE, Value: "spiffe://example.org/bot"},
			{Kind: models.AppBindingOAuthClient, Value: "mcp-client"},
		}},
		{AppId: 21, Status: models.AgentStatusActive},
		{AppId: 22, Status: models.AgentStatusSuspended},
	})
	issuers := map[string]uint{"test-idp": 4}
	hook := newResolveAgentHook(func() *agentregistry.Registry { return reg }, func(slug string) uint { return issuers[slug] })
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
			id.Client = &authidentity.Client{ID: "client-a"}
		}), "20"},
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
			}
		})
	}

	t.Run("a suspended agent App is refused", func(t *testing.T) {
		id := identity(proxy.AuthMethodAppKey, 22, nil)
		err := hook(httptest.NewRequest("GET", "/", nil), id)
		var ie *authidentity.Error
		require.ErrorAs(t, err, &ie)
		assert.Equal(t, authidentity.ErrAgentSuspended, ie.Code)
		assert.Empty(t, id.AgentID)
	})
	t.Run("custom endpoints refuse a suspended agent App", func(t *testing.T) {
		ie := agentAppRefusal(reg, 22)
		require.NotNil(t, ie)
		assert.Equal(t, 403, ie.Status())
		assert.Nil(t, agentAppRefusal(reg, 21))
		assert.Nil(t, agentAppRefusal(reg, 5))
	})
}
