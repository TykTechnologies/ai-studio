//go:build enterprise

// tests/integration/agent_push_enterprise_test.go
//
// Agent Apps on the Microgateway before the configuration is pushed (TAS-84
// znqr.299), through the assembled gateway: the entries sent with the token
// binding table are enforced and recorded, and an agent App the edge has no
// entry for is refused with a retryable 503, never served as an ordinary
// App.
package integration

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestAgentAppsBeforeAPush(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	// The snapshot has the Apps and lists no agents: the last push is older
	// than both approvals. App 7 is reached through client-a's tokens, App 9
	// with its own key.
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "agent-key-app", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
	})
	t.Cleanup(services.ForgetAgents)
	require.NoError(t, edge.db.Create(&mgwdb.APIToken{Token: agentAppKey, Name: "agent-key", AppID: 9, IsActive: true}).Error)

	token := idp.token(t, map[string]any{"sub": "client-a"}) // the client acting as itself
	send := func(credential string) (int, string, http.Header) {
		t.Helper()
		before := edge.backend.GetRequestCount()
		req, err := http.NewRequest(http.MethodPost, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+credential)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		served := edge.backend.GetRequestCount() - before
		if resp.StatusCode == http.StatusOK {
			assert.EqualValues(t, 1, served)
		} else {
			assert.Zero(t, served, "a refused request does not reach the vendor")
		}
		return resp.StatusCode, string(body), resp.Header
	}
	credentials := map[string]string{"token client": token, "App key": agentAppKey}
	push := func(status, minAssurance string) {
		t.Helper()
		require.NoError(t, edge.store.ApplyAgentLists(&pb.TokenBindingTable{AgentsSet: true, Agents: []*pb.AgentAppConfig{
			{AppId: 7, Name: "token-agent", AgentType: "support", Status: status, MinAssurance: minAssurance, Bindings: []*pb.AgentBindingConfig{
				{Kind: models.AppBindingTokenClient, IssuerId: 4, TenantId: "tenant-1", Value: "client-a"},
			}},
			{AppId: 9, Name: "key-agent", Status: status, MinAssurance: minAssurance},
		}}))
	}

	// An older control plane sends no list: as before, the Apps are served.
	require.NoError(t, edge.store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
	for name, credential := range credentials {
		status, body, _ := send(credential)
		require.Equal(t, http.StatusOK, status, "%s: %s", name, body)
	}

	// Approved with a minimum assurance neither credential has.
	push(models.AgentStatusActive, "attested")
	for name, credential := range credentials {
		status, body, _ := send(credential)
		assert.Equal(t, http.StatusForbidden, status, name)
		assert.Contains(t, body, "insufficient_identity_assurance", name)
	}

	// And with none: served, and recorded as the agent.
	push(models.AgentStatusActive, "")
	for name, credential := range credentials {
		status, body, _ := send(credential)
		require.Equal(t, http.StatusOK, status, "%s: %s", name, body)
	}
	waitForAgentEvent(t, edge.db, 7)
	waitForAgentEvent(t, edge.db, 9)

	// Suspended.
	push(models.AgentStatusSuspended, "")
	for name, credential := range credentials {
		status, body, _ := send(credential)
		assert.Equal(t, http.StatusForbidden, status, name)
		assert.Contains(t, body, "agent_suspended", name)
	}

	// The edge restarts without its control plane, and never stored the
	// lists (it has no snapshot store here): they are gone, the
	// stored snapshot (which lists no agents) is applied again, and the
	// store is opened again.
	push(models.AgentStatusActive, "")
	edge.store.Close() // which Apps are agents is stored in the background
	services.ForgetAgents()
	snapshot := proto.Clone(edge.snapshot).(*pb.ConfigurationSnapshot)
	snapshot.Version = "restarted" // a process applies a snapshot once
	require.NoError(t, services.NewEdgeSyncService(edge.db, "").SyncConfiguration(snapshot))
	restarted, err := services.NewTokenBindingStore(edge.db)
	require.NoError(t, err)
	t.Cleanup(restarted.Close)
	for name, credential := range credentials {
		status, body, header := send(credential)
		assert.Equal(t, http.StatusServiceUnavailable, status, "%s: %s", name, body)
		assert.NotEmpty(t, header.Get("Retry-After"), name)
		assert.NotContains(t, body, "agent", "%s: no detail", name)
	}

	// The control plane is back.
	push(models.AgentStatusActive, "")
	for name, credential := range credentials {
		status, body, _ := send(credential)
		assert.Equal(t, http.StatusOK, status, "%s: %s", name, body)
	}
}
