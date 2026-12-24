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
