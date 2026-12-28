//go:build enterprise

package integration

import (
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// In subject mode auto (the default) a service token of Keycloak, Auth0 or
// Entra names no user (contract R4): the client is the actor, the assurance is jwt,
// and an agent's own token works as the agent. A token that lacks one of the
// marks is a person's: it meets the LLM's identity requirements, and through
// an agent it has the user's limits. Agent App A (7) has client-a, ordinary
// App P (10) has client-p. Auth0 is an issuer of its own (5), because its tokens
// have another issuer form, tenant and client claim.
func TestServiceTokens_NameNoUser(t *testing.T) {
	const agentA, appP, dave = 7, 10, 42
	const auth0Issuer = "https://auth0.example.test/"
	idp := newTestIDP(t)
	t.Cleanup(services.ForgetAgents) // process-wide
	created := timestamppb.New(time.Now().Add(-time.Hour))
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		plain := s.Llms[0]
		plain.TokenAuth.IssuerIds = []uint32{4, 5}
		s.TokenIssuers = append(s.TokenIssuers, &pb.TokenIssuerConfig{Id: 5, Slug: "auth0", Name: "Auth0", IssuerUrl: auth0Issuer, JwksUri: idp.URL + "/keys",
			Audience: tokenAuthAudience, CaBundle: idp.caPEM(), Enabled: true, TenantClaim: "iss", ClientIdClaim: "client_id"})
		for id, req := range map[uint32]*pb.IdentityRequirements{3: {MinAssurance: "delegated"}, 4: {RequireSubject: "verified"}} {
			slug := map[uint32]string{3: "min-delegated", 4: "needs-subject"}[id]
			s.Llms = append(s.Llms, &pb.LLMConfig{Id: id, Name: slug, Slug: slug, Vendor: plain.Vendor, Endpoint: plain.Endpoint,
				ApiKeyEncrypted: plain.ApiKeyEncrypted, DefaultModel: "gpt-4", IsActive: true, CreatedAt: created, UpdatedAt: created,
				TokenAuth: plain.TokenAuth, IdentityRequirements: req})
		}
		s.Apps[0].LlmIds = []uint32{1, 3, 4}
		s.Apps = append(s.Apps, &pb.AppConfig{Id: appP, Name: "app-p", IsActive: true, LlmIds: []uint32{1, 3, 4}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = []*pb.AgentAppConfig{{AppId: agentA, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"},
			{Kind: models.AppBindingTokenClient, IssuerId: 5, TenantId: auth0Issuer, Value: "client-a"}}}}
	})
	require.NoError(t, edge.store.Apply(tokenbinding.Full(tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-a", AppId: agentA},
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-p", AppId: appP},
		{IssuerId: 5, TenantId: auth0Issuer, ClientId: "client-a", AppId: agentA},
		{IssuerId: 5, TenantId: auth0Issuer, ClientId: "client-p", AppId: appP},
	}))))
	// dave may use LLM 3 only.
	link := func(issuer uint32, url string) *pb.TokenUserLink {
		return &pb.TokenUserLink{IssuerId: issuer, IssuerKey: models.TokenIssuerLinkKey(url, "", ""),
			Subject: "dave", UserId: dave, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{3}}}
	}
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{link(4, tokenAuthIssuerURL), link(5, auth0Issuer)}))

	call := func(claims map[string]any, slug string) (int, string) {
		t.Helper()
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/"+slug+"/v1/chat/completions", idp.token(t, claims),
			`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body)
	}
	keycloak := func(client string) map[string]any {
		return map[string]any{"azp": client, "client_id": client, "clientAddress": "172.17.0.1", "clientHost": "172.17.0.1",
			"preferred_username": "service-account-" + client, "acr": "1", "sub": "kc-" + client}
	}
	auth0 := func(client string) map[string]any { // the RFC 9068 profile
		return map[string]any{"iss": auth0Issuer, "tid": nil, "azp": nil, "client_id": client, "sub": client + "@clients"}
	}
	entra := func(client string) map[string]any {
		return map[string]any{"azp": client, "oid": "sp-" + client, "sub": "sp-" + client}
	}
	var last uint // the newest event seen
	for provider, shape := range map[string]func(string) map[string]any{"keycloak": keycloak, "auth0": auth0, "entra": entra} {
		for client, app := range map[string]uint{"client-a": agentA, "client-p": appP} {
			name, claims := provider+" "+client, shape(client)
			status, body := call(claims, "tok-only")
			require.Equal(t, http.StatusOK, status, "%s: %s", name, body)
			var ev mgwdb.AnalyticsEvent
			require.Eventually(t, func() bool {
				return edge.db.Where("id > ? AND app_id = ? AND acting_agent = ?", last, app, client).First(&ev).Error == nil
			}, 15*time.Second, 100*time.Millisecond, "%s: recorded with the client as the actor", name)
			last = ev.ID
			if app == agentA {
				if assert.NotNil(t, ev.AgentID, name) {
					assert.EqualValues(t, agentA, *ev.AgentID, name)
				}
			} else {
				assert.Nil(t, ev.AgentID, name)
			}
			assert.Empty(t, ev.OnBehalfOf, name)
			assert.Nil(t, ev.IdentityUserID, name)
			assert.Equal(t, "jwt", ev.Assurance, name)

			status, body = call(claims, "min-delegated")
			assert.Equal(t, http.StatusForbidden, status, name)
			assert.Contains(t, body, "insufficient_identity_assurance", name)
			status, body = call(claims, "needs-subject")
			assert.Equal(t, http.StatusForbidden, status, name)
			assert.Contains(t, body, "subject_required", name)
		}
	}

	// One mark is missing: a person.
	for name, tc := range map[string]struct {
		shape func(string) map[string]any
		over  map[string]any
	}{
		"keycloak without client_id":  {keycloak, map[string]any{"client_id": nil}},
		"keycloak without an address": {keycloak, map[string]any{"clientAddress": nil, "clientHost": nil}},
		"keycloak with another name":  {keycloak, map[string]any{"preferred_username": "dave"}},
		"auth0 with a person's sub":   {auth0, nil},
		"entra with scp":              {entra, map[string]any{"scp": "use"}},
		"entra with another oid":      {entra, map[string]any{"oid": "someone"}},
	} {
		person := func(client, sub string) map[string]any {
			c := tc.shape(client)
			if _, ok := c["oid"]; ok {
				c["oid"] = sub
			}
			c["sub"] = sub
			maps.Copy(c, tc.over)
			return c
		}
		// Through App P: the App's access, and both requirements are met.
		for _, slug := range []string{"min-delegated", "needs-subject"} {
			status, body := call(person("client-p", "dave"), slug)
			assert.Equal(t, http.StatusOK, status, "%s, %s: %s", name, slug, body)
		}
		// Through agent A: what dave may use, and no unknown user.
		status, body := call(person("client-a", "dave"), "min-delegated")
		assert.Equal(t, http.StatusOK, status, "%s: %s", name, body)
		status, body = call(person("client-a", "dave"), "tok-only")
		assert.Equal(t, http.StatusForbidden, status, name)
		assert.Contains(t, body, "subject_not_entitled", name)
		status, body = call(person("client-a", "carol"), "min-delegated")
		assert.Equal(t, http.StatusForbidden, status, name)
		assert.Contains(t, body, "subject_not_provisioned", name)
	}
}
