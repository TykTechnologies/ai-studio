//go:build enterprise

package integration

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// The contract's rfc8693-delegated-nested token through the assembled gateway
// (TAS-84 znqr.308): its client is bound to no App and its actor is an agent.
// It is served as the agent acting for the user, with what both may use.
func TestAgentApps_ActorOfAnUnboundClient(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "support-bot", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = []*pb.AgentAppConfig{{AppId: 9, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "support-bot"}}}}
	})
	token := idp.token(t, map[string]any{"azp": "chat-ui", "act": map[string]any{"sub": "support-bot", "act": map[string]any{"sub": "triage-bot"}}})
	send := func(slug string) (int, string, int64) {
		t.Helper()
		before := edge.backend.GetRequestCount()
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/"+slug+"/v1/chat/completions", token, `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body), edge.backend.GetRequestCount() - before
	}

	status, body, _ := send("tok-keys")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "subject_not_provisioned", "alice is no user here")

	entitle := func(llms ...uint32) {
		t.Helper()
		require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
			Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: llms}}}))
	}
	entitle(1, 2)
	status, body, upstream := send("tok-keys")
	require.Equal(t, http.StatusOK, status, body)
	assert.EqualValues(t, 1, upstream)
	ev := waitForAgentEvent(t, edge.db, 9)
	assert.Equal(t, "alice@example.test", ev.OnBehalfOf)
	assert.Equal(t, "support-bot", ev.ActingAgent)
	assert.Equal(t, "chat-ui", ev.ClientID)

	status, _, upstream = send("tok-only")
	assert.Equal(t, http.StatusForbidden, status, "alice may use tok-only, her agent may not")
	assert.Zero(t, upstream)
	entitle(1)
	status, body, upstream = send("tok-keys")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "subject_not_entitled", "the agent may use tok-keys, alice may not")
	assert.Zero(t, upstream)
}

// Contract R2: the actor is (act.iss or iss, act.sub). An actor of the agent's
// name that another issuer names is no agent, registered here or not: the
// token's issuer does not speak for it. Nested actors never decide.
func TestAgentApps_ActorOfAnotherIssuer(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	const registered = "https://second-idp.example.test"
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "support-bot", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.TokenIssuers = append(s.TokenIssuers, &pb.TokenIssuerConfig{Id: 5, Slug: "second-idp", Name: "Second", IssuerUrl: registered,
			JwksUri: idp.URL + "/keys", Audience: "second", Enabled: true})
		s.AgentApps = []*pb.AgentAppConfig{{AppId: 9, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "support-bot"},
			{Kind: models.AppBindingTokenSubject, IssuerId: 5, TenantId: "tenant-1", Value: "support-bot"}}}}
	})
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
		Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}}}}))
	bot := func(more map[string]any) map[string]any {
		act := map[string]any{"sub": "support-bot"}
		for k, v := range more {
			act[k] = v
		}
		return act
	}
	for name, tc := range map[string]struct {
		act    map[string]any
		served bool
	}{
		"no iss":                         {bot(nil), true},
		"the token's issuer":             {bot(map[string]any{"iss": tokenAuthIssuerURL}), true},
		"no iss, a foreign nested actor": {bot(map[string]any{"act": map[string]any{"sub": "triage-bot", "iss": "https://unknown.example.test"}}), true},
		"an issuer not registered":       {bot(map[string]any{"iss": "https://unknown.example.test"}), false},
		"another registered issuer":      {bot(map[string]any{"iss": registered}), false},
		"the agent as a nested actor":    {map[string]any{"sub": "stranger", "act": bot(nil)}, false},
	} {
		t.Run(name, func(t *testing.T) {
			before := edge.backend.GetRequestCount()
			status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions", idp.token(t, map[string]any{"azp": "chat-ui", "act": tc.act}),
				`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
			if tc.served {
				require.Equal(t, http.StatusOK, status, string(body))
				return
			}
			assert.Equal(t, http.StatusForbidden, status)
			assert.Contains(t, string(body), "subject_not_provisioned")
			assert.Equal(t, before, edge.backend.GetRequestCount(), "nothing reaches the vendor")
		})
	}
}
