package agentregistry

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func binding(kind string, issuer uint32, tenant, value string) *pb.AgentBindingConfig {
	return &pb.AgentBindingConfig{Kind: kind, IssuerId: issuer, TenantId: tenant, Value: value}
}

// Agents: 10 is bound as an issuer's token client and subject, 11 as an
// Entra agent and a SPIFFE ID, 12 as an OAuth client and a CIMD URL, 13 is
// suspended, 14 revoked, 15 an active agent with no bindings.
func testRegistry() *Registry {
	return New([]*pb.AgentAppConfig{
		{AppId: 10, Name: "Support bot", AgentType: "support", Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			binding(models.AppBindingTokenClient, 1, "t1", "client-10"),
			binding(models.AppBindingTokenSubject, 1, "t1", "sub-10"),
		}},
		{AppId: 11, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			binding(models.AppBindingEntraAgent, 1, "t1", "agent-oid-11"),
			binding(models.AppBindingSPIFFE, 0, "", "spiffe://example.org/bot"),
		}},
		{AppId: 12, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			binding(models.AppBindingOAuthClient, 0, "", "mcp-client"),
			binding(models.AppBindingCIMD, 0, "", "https://client.example/meta.json"),
		}},
		{AppId: 13, Status: models.AgentStatusSuspended, Bindings: []*pb.AgentBindingConfig{
			binding(models.AppBindingTokenClient, 1, "t1", "client-13"),
		}},
		{AppId: 14, Status: models.AgentStatusRevoked},
		{AppId: 15, Status: models.AgentStatusActive},
	})
}

// issuer is token issuer 1, which names the verified principals below.
const issuer = "https://idp.example"

func verified(id string) *authidentity.Principal {
	return &authidentity.Principal{Issuer: issuer, ID: id, Verification: authidentity.VerificationVerified}
}

func code(err error) string {
	var ie *authidentity.Error
	if errors.As(err, &ie) {
		return ie.Code
	}
	return ""
}

func TestResolve(t *testing.T) {
	r := testRegistry()
	assert.Equal(t, "Support bot", r.Agent(10).Name)
	cases := []struct {
		name   string
		req    Request
		agent  uint // 0: none
		refuse string
	}{
		{name: "client credentials: the client is the actor",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Actor: verified("client-10"), Client: &authidentity.Client{ID: "client-10"}}},
			agent: 10},
		{name: "an agent bound by its token subject acts as itself (subject mode not human)",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Actor: verified("sub-10")}},
			agent: 10},
		{name: "Entra agent actor",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Actor: verified("agent-oid-11"), Client: &authidentity.Client{ID: "client-10"}}},
			agent: 11},
		{name: "actor and client on different agents: the actor wins",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Subject: verified("alice"), Actor: verified("agent-oid-11"), Client: &authidentity.Client{ID: "client-10"}}},
			agent: 11},
		{name: "human subject with no actor: the Agent comes from the client",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Subject: verified("alice"), Client: &authidentity.Client{ID: "client-10"}}},
			agent: 10},
		{name: "a human subject bound as an agent is a misconfiguration",
			req:    Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Subject: verified("sub-10"), Client: &authidentity.Client{ID: "client-10"}}},
			refuse: authidentity.ErrInvalidToken},
		{name: "a human subject bound as an Entra agent too",
			req:    Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Subject: verified("agent-oid-11"), Client: &authidentity.Client{ID: "client-10"}}},
			refuse: authidentity.ErrInvalidToken},
		{name: "bindings are per issuer and tenant",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "other", Identity: &authidentity.IdentityContext{AppID: 99, Actor: verified("client-10"), Client: &authidentity.Client{ID: "client-10"}}},
			agent: 0},
		{name: "a declared actor resolves nothing",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Actor: &authidentity.Principal{ID: "agent-oid-11", Verification: authidentity.VerificationDeclared}}},
			agent: 0},
		{name: "SPIFFE ID",
			req:   Request{Identity: &authidentity.IdentityContext{AppID: 99, CredentialType: authidentity.CredentialSVIDJWT, Actor: verified("spiffe://example.org/bot")}},
			agent: 11},
		{name: "a SPIFFE binding needs a workload credential",
			req:   Request{Identity: &authidentity.IdentityContext{AppID: 99, CredentialType: authidentity.CredentialAPIKey, Actor: verified("spiffe://example.org/bot")}},
			agent: 0},
		{name: "Studio OAuth client",
			req:   Request{OAuthClient: true, Identity: &authidentity.IdentityContext{AppID: 99, Subject: verified("7"), Client: &authidentity.Client{ID: "mcp-client"}}},
			agent: 12},
		{name: "Studio OAuth client by metadata URL",
			req:   Request{OAuthClient: true, Identity: &authidentity.IdentityContext{AppID: 99, Subject: verified("7"), Client: &authidentity.Client{ID: "https://client.example/meta.json"}}},
			agent: 12},
		{name: "an OAuth client id is not a token client",
			req:   Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Subject: verified("alice"), Client: &authidentity.Client{ID: "mcp-client"}}},
			agent: 0},
		{name: "key: the agent App's own key",
			req:   Request{Identity: &authidentity.IdentityContext{AppID: 15, CredentialType: authidentity.CredentialAppSecret}},
			agent: 15},
		{name: "key: an App that is not an agent has none",
			req:   Request{Identity: &authidentity.IdentityContext{AppID: 99, CredentialType: authidentity.CredentialAppSecret}},
			agent: 0},
		{name: "suspended agent by key",
			req:    Request{Identity: &authidentity.IdentityContext{AppID: 13, CredentialType: authidentity.CredentialAppSecret}},
			refuse: authidentity.ErrAgentSuspended},
		{name: "revoked agent by key",
			req:    Request{Identity: &authidentity.IdentityContext{AppID: 14, CredentialType: authidentity.CredentialAppSecret}},
			refuse: authidentity.ErrAgentSuspended},
		{name: "suspended agent as the actor",
			req:    Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Actor: verified("client-13")}},
			refuse: authidentity.ErrAgentSuspended},
		{name: "an active actor does not unlock a suspended agent App",
			req:    Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 13, Actor: verified("agent-oid-11")}},
			refuse: authidentity.ErrAgentSuspended},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			agent, err := r.Resolve(c.req)
			if c.refuse != "" {
				require.Error(t, err)
				assert.Equal(t, c.refuse, code(err))
				assert.Nil(t, agent)
				return
			}
			require.NoError(t, err)
			if c.agent == 0 {
				assert.Nil(t, agent)
				return
			}
			require.NotNil(t, agent)
			assert.Equal(t, c.agent, agent.AppID)
		})
	}
}

func TestResolve_RefusalStatuses(t *testing.T) {
	r := testRegistry()
	_, err := r.Resolve(Request{Identity: &authidentity.IdentityContext{AppID: 13}})
	var ie *authidentity.Error
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, 403, ie.Status())
	_, err = r.Resolve(Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 10, Subject: verified("sub-10")}})
	require.ErrorAs(t, err, &ie)
	assert.Equal(t, 401, ie.Status())
	assert.Equal(t, ReasonSubjectIsAgent, ie.Detail, "the reason is for the log")
}

// A binding the hub somehow sent for two agents resolves to neither.
func TestNew_RepeatedBindingResolvesNothing(t *testing.T) {
	r := New([]*pb.AgentAppConfig{
		{AppId: 1, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingSPIFFE, 0, "", "spiffe://x/y")}},
		{AppId: 2, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingSPIFFE, 0, "", "spiffe://x/y")}},
		nil, {AppId: 0},
	})
	assert.Nil(t, r.Bound(Key{Kind: models.AppBindingSPIFFE, Value: "spiffe://x/y"}))
	assert.NotNil(t, r.Agent(1))
	assert.NotNil(t, r.Agent(2))
}

func TestNilRegistryResolvesNothing(t *testing.T) {
	var r *Registry
	agent, err := r.Resolve(Request{Identity: &authidentity.IdentityContext{AppID: 1}})
	assert.NoError(t, err)
	assert.Nil(t, agent)
	agent, err = New(nil).Resolve(Request{Identity: &authidentity.IdentityContext{AppID: 1}})
	assert.NoError(t, err)
	assert.Nil(t, agent)
}

func TestApply(t *testing.T) {
	id := &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AppID: 99}}
	Apply(id, &Agent{AppID: 10, Name: "Support bot", AgentType: "support"}, nil)
	assert.Equal(t, "10", id.AgentID)
	assert.Equal(t, "Support bot", id.AgentName)
	require.NotNil(t, id.AgentType)
	assert.Equal(t, "support", id.AgentType.ID)
	assert.Equal(t, authidentity.AgentTypeRegistry, id.AgentType.Source)
	assert.True(t, id.AgentType.Verified())
	assert.False(t, id.AgentTypeConflict)

	// The registry's type goes through authidentity.Sources: it replaces a
	// declared one, and a declared header that differs is a conflict.
	id = &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AgentType: &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeDeclared}}}
	Apply(id, &Agent{AppID: 12, AgentType: "support"}, http.Header{authidentity.HeaderAgentType: {"claude_code"}})
	assert.Equal(t, "support", id.AgentType.ID)
	assert.Equal(t, authidentity.AgentTypeRegistry, id.AgentType.Source)
	assert.True(t, id.AgentTypeConflict, "declared claude_code, registry support")

	id = &authidentity.Identity{IdentityContext: authidentity.IdentityContext{AgentType: &authidentity.AgentType{ID: "claude_code", Source: authidentity.AgentTypeDeclared}}}
	Apply(id, &Agent{AppID: 15}, nil)
	assert.Equal(t, "15", id.AgentID)
	assert.Equal(t, "claude_code", id.AgentType.ID, "an agent without a type leaves the declared one")

	Apply(id, nil, nil)
	assert.Equal(t, "15", id.AgentID)
}

// .299: an App known to be an agent whose entry is missing is neither
// resolved nor passed as an ordinary App; a refusal of the request's actor
// comes first, and an App nobody calls an agent is served as before.
func TestNewKnowing_Unresolved(t *testing.T) {
	r := NewKnowing([]*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusActive},
		{AppId: 13, Status: models.AgentStatusSuspended, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingSPIFFE, 0, "", "spiffe://x/off")}},
		{AppId: 14, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingSPIFFE, 0, "", "spiffe://x/on")}},
	}, map[uint32]bool{10: true, 20: true})

	assert.True(t, r.IsAgent(10))
	assert.False(t, r.Unresolved(10), "it has an entry")
	assert.True(t, r.IsAgent(20))
	assert.True(t, r.Unresolved(20))
	assert.False(t, r.IsAgent(99))

	resolve := func(app uint, actor string) (*Agent, error) {
		id := &authidentity.IdentityContext{AppID: app, CredentialType: authidentity.CredentialSVIDJWT}
		if actor != "" {
			id.Actor = verified(actor)
		}
		return r.Resolve(Request{Identity: id})
	}
	agent, err := resolve(20, "")
	assert.Nil(t, agent)
	assert.ErrorIs(t, err, ErrUnresolved)
	_, err = resolve(20, "spiffe://x/on")
	assert.ErrorIs(t, err, ErrUnresolved, "a resolved actor does not stand in for the App's own entry")
	_, err = resolve(20, "spiffe://x/off")
	assert.Equal(t, authidentity.ErrAgentSuspended, code(err), "a suspended actor is refused as such")
	agent, err = resolve(10, "")
	require.NoError(t, err)
	assert.EqualValues(t, 10, agent.AppID)
	agent, err = resolve(99, "")
	assert.NoError(t, err)
	assert.Nil(t, agent)

	var none *Registry
	assert.False(t, none.IsAgent(20))
	assert.False(t, none.Unresolved(20))
}

func TestNewUntold(t *testing.T) {
	r := NewUntold([]*pb.AgentAppConfig{{AppId: 10, Status: models.AgentStatusActive}}, map[uint32]bool{10: true, 20: true})
	assert.True(t, r.Untold())
	assert.False(t, r.Unchecked())
	assert.False(t, r.Unresolved(10), "the snapshot's agents are served")
	assert.True(t, r.Unresolved(20))
	assert.False(t, New(nil).Untold(), "told of no agents")
	assert.False(t, NewUnchecked(nil, nil).Untold())
	assert.True(t, (*Registry)(nil).Untold())
}

// v8zi: a gateway that could not read the agents it last held vouches for
// no agent and for no actor; a suspension it does know is refused as such.
func TestNewUnchecked(t *testing.T) {
	r := NewUnchecked([]*pb.AgentAppConfig{
		{AppId: 10, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingTokenClient, 1, "t1", "client-10")}},
		{AppId: 13, Status: models.AgentStatusSuspended},
	}, map[uint32]bool{20: true})
	assert.True(t, r.Unresolved(10))
	assert.True(t, r.Unresolved(20))
	assert.False(t, r.Unresolved(99))
	assert.True(t, r.Unchecked())
	assert.False(t, New(nil).Unchecked())
	assert.False(t, (*Registry)(nil).Unchecked())
	for name, tc := range map[string]struct {
		id   authidentity.IdentityContext
		want error
		code string
	}{
		"an agent App's own":       {id: authidentity.IdentityContext{AppID: 10}, want: ErrUnresolved},
		"an agent's client":        {id: authidentity.IdentityContext{AppID: 99, Client: &authidentity.Client{ID: "client-10"}}, want: ErrUnresolved},
		"an unknown actor":         {id: authidentity.IdentityContext{AppID: 99, Actor: verified("someone")}, want: ErrUnresolved},
		"a declared actor":         {id: authidentity.IdentityContext{AppID: 99, Actor: &authidentity.Principal{ID: "x", Verification: authidentity.VerificationDeclared}}},
		"an ordinary App":          {id: authidentity.IdentityContext{AppID: 99}},
		"an agent known suspended": {id: authidentity.IdentityContext{AppID: 13}, code: authidentity.ErrAgentSuspended},
	} {
		_, err := r.Resolve(Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &tc.id})
		switch {
		case tc.want != nil:
			assert.ErrorIs(t, err, tc.want, name)
		case tc.code != "":
			assert.Equal(t, tc.code, code(err), name)
		default:
			assert.NoError(t, err, name)
		}
	}
}

func TestActorAgent(t *testing.T) {
	r := testRegistry()
	for _, tc := range []struct {
		name  string
		actor *authidentity.Principal
		app   uint
		kind  string
	}{
		{"token subject", verified("sub-10"), 10, models.AppBindingTokenSubject},
		{"entra agent", verified("agent-oid-11"), 11, models.AppBindingEntraAgent},
		{"client", verified("client-10"), 10, models.AppBindingTokenClient},
		{"suspended agent is returned", verified("client-13"), 13, models.AppBindingTokenClient},
		{"no agent", verified("stranger"), 0, ""},
		{"asserted actor", &authidentity.Principal{ID: "sub-10", Verification: authidentity.VerificationAsserted}, 0, ""},
		{"no actor", nil, 0, ""},
	} {
		agent, kind := r.ActorAgent(Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{
			Actor: tc.actor, Client: &authidentity.Client{ID: "client-10"}}})
		assert.Equal(t, tc.kind, kind, tc.name)
		if tc.app == 0 {
			assert.Nil(t, agent, tc.name)
		} else if assert.NotNil(t, agent, tc.name) {
			assert.Equal(t, tc.app, agent.AppID, tc.name)
		}
	}
	// Contract R2: the actor is (act.iss or iss, act.sub). The token's issuer
	// speaks for its own actors only.
	for _, id := range []string{"sub-10", "agent-oid-11", "client-10", "client-13"} {
		for iss, own := range map[string]bool{issuer: true, issuer + "/": true, "https://other.example": false, "HTTPS://IDP.EXAMPLE": false,
			issuer + "/realm": false, "": false} {
			actor := verified(id)
			actor.Issuer = iss
			req := Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Actor: actor}}
			agent, kind := r.ActorAgent(req)
			resolved, err := r.Resolve(req)
			assert.Equal(t, own, agent != nil, "%s of %q", id, iss)
			assert.Equal(t, own, kind != "", "%s of %q", id, iss)
			switch {
			case !own:
				assert.NoError(t, err, "%s of %q", id, iss)
				assert.Nil(t, resolved, "%s of %q: Resolve agrees", id, iss)
			case !agent.Usable():
				var refused *authidentity.Error
				require.ErrorAs(t, err, &refused, "%s of %q", id, iss)
				assert.Equal(t, authidentity.ErrAgentSuspended, refused.Code, "%s of %q", id, iss)
			default:
				require.NoError(t, err, "%s of %q", id, iss)
				assert.Same(t, agent, resolved, "%s of %q: Resolve agrees", id, iss)
			}
		}
	}
	// Nobody can say whose the actor is when the issuer's URL is not known:
	// refused, never served as if no agent acted.
	gone := Request{IssuerID: 1, TenantID: "t1", Identity: &authidentity.IdentityContext{AppID: 99, Actor: verified("sub-10")}}
	agent, _ := r.ActorAgent(gone)
	assert.Nil(t, agent)
	assert.True(t, gone.IssuerUnknown())
	_, err := r.Resolve(gone)
	assert.ErrorIs(t, err, ErrUnresolved)
	gone.Identity = &authidentity.IdentityContext{AppID: 99, Client: &authidentity.Client{ID: "client-10"}}
	assert.False(t, gone.IssuerUnknown(), "no actor")
	own, err := r.Resolve(gone)
	require.NoError(t, err)
	assert.EqualValues(t, 10, own.AppID, "the client is bound by the issuer's id")
	// A workload's SPIFFE ID is no subject of the token beside its certificate.
	workload := verified("spiffe://example.org/bot")
	workload.Issuer = "spiffe://example.org"
	agent, kind := r.ActorAgent(Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1",
		Identity: &authidentity.IdentityContext{CredentialType: authidentity.CredentialSVIDX509, Actor: workload}})
	require.NotNil(t, agent)
	assert.Equal(t, models.AppBindingSPIFFE, kind)

	agent, _ = r.ActorAgent(Request{IssuerID: 1, IssuerURL: issuer, TenantID: "t1"})
	assert.Nil(t, agent, "no identity")
	agent, _ = (*Registry)(nil).ActorAgent(Request{})
	assert.Nil(t, agent, "no registry")
}

// An Entra agent is found by issuer and value, whatever tenant its binding
// names, and never under another issuer.
func TestEntraAgent(t *testing.T) {
	r := New([]*pb.AgentAppConfig{
		{AppId: 1, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "t1", "bot"), binding(models.AppBindingTokenClient, 1, "t1", "cli")}},
		{AppId: 2, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 2, "t1", "bot"), binding(models.AppBindingEntraAgent, 1, "", "no-tenant")}},
		{AppId: 3, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "t1", "twice")}},
		{AppId: 4, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "t1", "twice")}},
	})
	for _, tc := range []struct {
		issuer uint
		value  string
		want   uint
	}{{1, "bot", 1}, {2, "bot", 2}, {3, "bot", 0}, {1, "no-tenant", 2}, {2, "no-tenant", 0}, {1, "cli", 0}, {1, "", 0}, {1, "twice", 3}} {
		var got uint
		if a := r.EntraAgent(tc.issuer, tc.value); a != nil {
			got = a.AppID
		}
		assert.Equal(t, tc.want, got, "%d %q", tc.issuer, tc.value)
	}
	assert.Nil(t, (*Registry)(nil).EntraAgent(1, "bot"))
}

// OtherTenant finds the agent of a token only when no binding has the token's
// tenant, under the token's issuer, for an actor that this issuer names.
func TestOtherTenant(t *testing.T) {
	r := New([]*pb.AgentAppConfig{
		{AppId: 1, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "", "none"), binding(models.AppBindingTokenSubject, 1, "t2", "other")}},
		{AppId: 2, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "t2", "twice"), binding(models.AppBindingTokenSubject, 1, "t1", "twice")}},
		{AppId: 3, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingEntraAgent, 1, "t2", "client"), binding(models.AppBindingTokenClient, 1, "t1", "client")}},
		{AppId: 4, Bindings: []*pb.AgentBindingConfig{binding(models.AppBindingTokenClient, 1, "t2", "only-client"), binding(models.AppBindingEntraAgent, 2, "t2", "elsewhere")}},
	})
	foreign := verified("none")
	foreign.Issuer = "https://other.example"
	declared := verified("none")
	declared.Verification = authidentity.VerificationDeclared
	for name, tc := range map[string]struct {
		actor, subject *authidentity.Principal
		issuer         uint
		want           uint
	}{
		"no tenant":                       {actor: verified("none"), want: 1},
		"another tenant":                  {actor: verified("other"), want: 1},
		"as the subject":                  {subject: verified("other"), want: 1},
		"a subject beside its actor":      {subject: verified("other"), actor: verified("twice"), want: 1},
		"one of two has the tenant":       {actor: verified("twice")},
		"that one as the subject":         {subject: verified("twice")},
		"its token client has the tenant": {actor: verified("client")},
		"a token client":                  {actor: verified("only-client")},
		"nobody's":                        {actor: verified("stranger"), subject: verified("alice")},
		"bound under another issuer":      {actor: verified("elsewhere")},
		"under that issuer":               {actor: verified("elsewhere"), issuer: 2, want: 4},
		"an actor of another issuer":      {actor: foreign},
		"a declared actor":                {actor: declared},
		"no principals":                   {},
	} {
		req := Request{Identity: &authidentity.IdentityContext{Actor: tc.actor, Subject: tc.subject}, IssuerID: 1, IssuerURL: issuer, TenantID: "t1"}
		if tc.issuer != 0 {
			req.IssuerID = tc.issuer
		}
		var got uint
		if a := r.OtherTenant(req); a != nil {
			got = a.AppID
		}
		assert.Equal(t, tc.want, got, name)
	}
	assert.Nil(t, r.OtherTenant(Request{IssuerID: 1}))
	assert.Nil(t, (*Registry)(nil).OtherTenant(Request{}))
}
