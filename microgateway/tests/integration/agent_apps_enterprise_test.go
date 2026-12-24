//go:build enterprise

// tests/integration/agent_apps_enterprise_test.go
//
// Agent Apps on the Microgateway (TAS-84 znqr.12) through the assembled
// gateway: the snapshot's agent registry, requests by an agent App's key and
// by a token client bound to an agent App, and suspension after the next
// sync.
package integration

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const agentAppKey = "1b2c3d4e5f6a7b8c9d0e1f2a3b4c5d6e7f8a9b0c1d2e3f4a5b6c7d8e9f0a1b2c"

func TestAgentApps_EndToEnd(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	agents := func(status7, status9 string, subjectBinding bool) []*pb.AgentAppConfig {
		a9 := &pb.AgentAppConfig{AppId: 9, Status: status9}
		if subjectBinding {
			a9.Bindings = []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "alice@example.test"}}
		}
		return []*pb.AgentAppConfig{
			{AppId: 7, AgentType: "support", Status: status7, Bindings: []*pb.AgentBindingConfig{
				{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"},
			}},
			a9,
		}
	}
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "agent-key-app", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = agents(models.AgentStatusActive, models.AgentStatusActive, false)
	})
	require.NoError(t, edge.db.Create(&mgwdb.APIToken{Token: agentAppKey, Name: "agent-key", AppID: 9, IsActive: true}).Error)
	resync := func(status7, status9 string, subjectBinding bool) {
		t.Helper()
		snap := proto.Clone(edge.snapshot).(*pb.ConfigurationSnapshot)
		snap.Version = fmt.Sprint(time.Now().UnixNano())
		snap.AgentApps = agents(status7, status9, subjectBinding)
		// As the hub sends them: a suspended or revoked agent App is
		// inactive, for edges without the agent registry.
		for _, app := range snap.Apps {
			switch app.Id {
			case 7:
				app.IsActive = status7 == models.AgentStatusActive
			case 9:
				app.IsActive = status9 == models.AgentStatusActive
			}
		}
		require.NoError(t, services.NewEdgeSyncService(edge.db, "").SyncConfiguration(snap))
	}
	const chat = `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`
	keysURL := edge.baseURL + "/llm/rest/tok-keys/v1/chat/completions"
	token := idp.token(t, nil) // alice, through client-a: App 7
	send := func(credential string) (int, string, int64) {
		before := edge.backend.GetRequestCount()
		status, body := gatewayPost(t, keysURL, credential, chat)
		return status, string(body), edge.backend.GetRequestCount() - before
	}

	// alice's token through client-a is App 7 acting for alice (TAS-84
	// znqr.25): refused until alice is linked to a user, then narrowed to
	// her entitlements.
	link := func(e *pb.UserEntitlements) {
		t.Helper()
		require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4,
			IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""), Subject: "alice@example.test", UserId: 42, Entitlements: e}}))
	}
	status, body, upstream := send(token)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "subject_not_provisioned", "an agent token for a user the edge has no link of")
	assert.Zero(t, upstream)
	link(&pb.UserEntitlements{LlmIds: []uint32{1}})
	status, body, upstream = send(token)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "subject_not_entitled", "the agent holds tok-keys, alice may not use it")
	assert.Zero(t, upstream)
	link(&pb.UserEntitlements{LlmIds: []uint32{1, 2}})

	status, body, upstream = send(agentAppKey)
	require.Equal(t, http.StatusOK, status, "the agent App's own key: %s", body)
	assert.EqualValues(t, 1, upstream)
	status, body, _ = send(token)
	require.Equal(t, http.StatusOK, status, "a token client bound to an agent App, acting for an entitled user: %s", body)

	// The analytics rows name the agent App each request was resolved to
	// (contract section 9 agent_id): the agent App's own key, and the token
	// client bound to agent App 7.
	keyEv := waitForAgentEvent(t, edge.db, 9)
	assert.Equal(t, "key", keyEv.Assurance)
	assert.Equal(t, "app_secret", keyEv.CredentialType)
	assert.Equal(t, "1", keyEv.IdentityContractVersion)
	tokEv := waitForAgentEvent(t, edge.db, 7)
	assert.Equal(t, "client-a", tokEv.ClientID)
	assert.Equal(t, "jwt", tokEv.CredentialType)
	assert.Equal(t, "alice@example.test", tokEv.OnBehalfOf)

	// Suspending App 9 reaches the edge with the next sync; App 7 is
	// unaffected.
	resync(models.AgentStatusActive, models.AgentStatusSuspended, false)
	status, body, upstream = send(agentAppKey)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "agent_suspended")
	assert.Zero(t, upstream, "a refused request does not reach the vendor")
	status, body, _ = send(token)
	assert.Equal(t, http.StatusOK, status, "other agents unaffected: %s", body)

	// The token client's agent App, suspended: refused on the edge even
	// while its client is still in the edge's binding table.
	resync(models.AgentStatusRevoked, models.AgentStatusActive, false)
	status, body, upstream = send(token)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "agent_suspended")
	assert.Zero(t, upstream)
	status, _, _ = send(agentAppKey)
	assert.Equal(t, http.StatusOK, status, "reactivated")

	// A human subject bound as an agent: a misconfiguration, refused as an
	// invalid token.
	resync(models.AgentStatusActive, models.AgentStatusActive, true)
	status, body, upstream = send(token)
	assert.Equal(t, http.StatusUnauthorized, status)
	assert.Contains(t, body, "invalid_token")
	assert.NotContains(t, body, "subject_is_agent", "the reason stays in the log")
	assert.Zero(t, upstream)
}

// A token issued to one agent's client, with another agent as its actor
// (TAS-84 znqr.307): it runs as the client's App 7 and reaches only what
// App 7, the acting agent 9 and the user may all use.
func TestAgentApps_ActorWithAnotherAppsClient(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "acting-agent", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = []*pb.AgentAppConfig{
			{AppId: 7, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"}}},
			{AppId: 9, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "agent-x"}}},
		}
	})
	entitle := func(llms ...uint32) {
		t.Helper()
		require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
			Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: llms}}}))
	}
	entitle(1, 2)
	byActor := idp.token(t, map[string]any{"act": map[string]any{"sub": "agent-x"}})
	byClient := idp.token(t, nil)
	send := func(token, path, model string) (int, string, int64) {
		t.Helper()
		before := edge.backend.GetRequestCount()
		status, body := gatewayPost(t, edge.baseURL+path, token, `{"model":"`+model+`","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body), edge.backend.GetRequestCount() - before
	}
	for _, tc := range []struct{ path, model string }{
		{"/llm/rest/%s/v1/chat/completions", "gpt-4"},
		{"/ai/%s/v1/chat/completions", "gpt-4"},
		{"/v1/chat/completions", "%s/gpt-4"},
	} {
		at := func(token, slug string) (int, string, int64) {
			return send(token, strings.ReplaceAll(tc.path, "%s", slug), strings.ReplaceAll(tc.model, "%s", slug))
		}
		status, body, upstream := at(byActor, "tok-only")
		assert.Equal(t, http.StatusForbidden, status, "%s: App 7 and alice may use tok-only, agent 9 may not: %s", tc.path, body)
		assert.Zero(t, upstream, tc.path)
		status, body, _ = at(byActor, "tok-keys")
		assert.Equal(t, http.StatusOK, status, "%s: all three may use tok-keys: %s", tc.path, body)
		status, body, _ = at(byClient, "tok-only")
		assert.Equal(t, http.StatusOK, status, "%s: App 7 acting for itself: %s", tc.path, body)
	}

	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool { return edge.db.Where("agent_id = ?", 9).First(&ev).Error == nil }, 15*time.Second, 100*time.Millisecond)
	assert.EqualValues(t, 7, ev.AppID, "it is App 7's request, with App 7's budget")

	entitle(1)
	status, body, upstream := send(byActor, "/llm/rest/tok-keys/v1/chat/completions", "gpt-4")
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "subject_not_entitled")
	assert.Zero(t, upstream)
}

// waitForAgentEvent polls the edge analytics for an event recorded for the
// agent App agentID.
func waitForAgentEvent(t *testing.T, db *gorm.DB, agentID uint) mgwdb.AnalyticsEvent {
	t.Helper()
	var ev mgwdb.AnalyticsEvent
	require.Eventually(t, func() bool {
		return db.Where("agent_id = ?", agentID).First(&ev).Error == nil
	}, 15*time.Second, 100*time.Millisecond, "no analytics event for agent App %d", agentID)
	require.NotNil(t, ev.AgentID)
	assert.Equal(t, agentID, *ev.AgentID)
	assert.Equal(t, agentID, ev.AppID)
	return ev
}
