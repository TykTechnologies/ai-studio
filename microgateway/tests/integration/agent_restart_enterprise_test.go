//go:build enterprise

// tests/integration/agent_restart_enterprise_test.go
//
// An edge restarted without its control plane goes by the agents that
// control plane last sent (TAS-84 v8zi), through the assembled gateway: a
// suspended agent stays refused on every way in, its raised minimum
// assurance holds, and lists that cannot be read refuse agents with a
// retryable 503.
package integration

import (
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func TestSuspendedAgentsAfterARestartWithoutTheHub(t *testing.T) {
	idp := newTestIDP(t)
	toolSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) }))
	t.Cleanup(toolSrv.Close)
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Weather","version":"1.0.0"},"servers":[{"url":%q}],"paths":{"/forecast":{"get":{"operationId":"getForecast","responses":{"200":{"description":"ok"}}}}}}`, toolSrv.URL)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	bound := func(id uint32, kind, value string) *pb.AgentAppConfig {
		c := &pb.AgentAppConfig{AppId: id, Name: "agent", Status: models.AgentStatusActive}
		if kind != "" {
			b := &pb.AgentBindingConfig{Kind: kind, Value: value}
			if kind != models.AppBindingOAuthClient {
				b.IssuerId, b.TenantId = 4, "tenant-1"
			}
			c.Bindings = []*pb.AgentBindingConfig{b}
		}
		return c
	}
	inSnapshot := []*pb.AgentAppConfig{
		bound(9, "", ""), // its own key
		bound(10, models.AppBindingTokenClient, "client-b"),
		bound(11, models.AppBindingTokenSubject, "subject-agent"),
		bound(12, models.AppBindingEntraAgent, "entra-agent"),
		bound(13, models.AppBindingOAuthClient, "mcp-client"),
	}
	// Bound after the last push of the configuration: only the list the hub
	// sends with the token bindings has it as an agent.
	agents := append(inSnapshot[:len(inSnapshot):len(inSnapshot)], bound(14, models.AppBindingTokenSubject, "late-agent"))

	const consented, idJAG = "tyk_at_consented", "tyk_at_id_jag"
	const identity = `{"subject":{"iss":"idp","id":"alice@example.test","verification":"verified"},"actor":{"iss":"idp","id":"bot","verification":"verified"}}`
	token := func(id uint32, raw, grant, identity string) *pb.AccessTokenConfig {
		return &pb.AccessTokenConfig{Id: id, TokenHash: edgeTokenHash(raw), TokenEncrypted: "x", ClientId: "mcp-client", UserId: 5, AppId: 13, Scope: "mcp",
			ExpiresAt: timestamppb.New(time.Now().Add(time.Hour)), Grant: grant, Identity: identity, CreatedAt: created, UpdatedAt: created}
	}

	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		for id, llms := range map[uint32][]uint32{9: {2}, 10: {2}, 11: {2}, 12: {2}, 13: nil, 14: {2}} {
			s.Apps = append(s.Apps, &pb.AppConfig{Id: id, Name: "agent", UserId: 5, IsActive: true, LlmIds: llms, CreatedAt: created, UpdatedAt: created})
		}
		for _, a := range s.Apps {
			if a.Id == 13 {
				a.ToolIds = []uint32{62}
			}
		}
		s.Tools = []*pb.ToolConfig{{Id: 62, Name: "Weather", Slug: "weather", ToolType: "REST", IsActive: true,
			OasSpec: base64.StdEncoding.EncodeToString([]byte(spec)), AvailableOperations: "getForecast", CreatedAt: created, UpdatedAt: created}}
		s.OauthClients = []*pb.OAuthClientConfig{{Id: 1, ClientId: "mcp-client", ClientSecretHash: "x", ClientName: "MCP", UserId: 5, Scope: "mcp", CreatedAt: created, UpdatedAt: created}}
		s.AccessTokens = []*pb.AccessTokenConfig{token(1, consented, "", ""), token(2, idJAG, models.AccessTokenGrantIDJAG, identity)}
		s.AgentApps = inSnapshot
	})
	t.Cleanup(services.ForgetAgents)
	db := edge.db
	require.NoError(t, db.Create(&mgwdb.APIToken{Token: agentAppKey, Name: "agent-key", AppID: 9, IsActive: true}).Error)
	require.NoError(t, services.PersistAppliedSnapshots(db, lkgTrafficKey))

	var store *services.TokenBindingStore
	restart := func() {
		t.Helper()
		if store != nil {
			store.Close() // stores the latest lists, as an edge that stops
		}
		services.ForgetAgents()
		// Another version: a process applies a snapshot once.
		snapshot := proto.Clone(edge.snapshot).(*pb.ConfigurationSnapshot)
		snapshot.Version = fmt.Sprint(time.Now().UnixNano())
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snapshot))
		var err error
		store, err = services.NewTokenBindingStore(db)
		require.NoError(t, err)
		t.Cleanup(store.Close)
	}
	restart()
	require.NoError(t, edge.store.Apply(tokenbinding.Full(tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-a", AppId: 7},
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-b", AppId: 10},
	}))))
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
		Subject: "alice@example.test", UserId: 5, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}, ToolIds: []uint32{62}}}}))
	edge.store.Close() // both are stored now, for the stores restart opens

	act := func(id string) string { return idp.token(t, map[string]any{"act": map[string]any{"sub": id}}) }
	// The client is bound to no App: the actor's agent serves the request.
	unbound := func(id string) string {
		return idp.token(t, map[string]any{"azp": "client-unbound", "act": map[string]any{"sub": id}})
	}
	const llm, tool = "/llm/rest/tok-keys/v1/chat/completions", "/tools/weather/mcp"
	ways := map[string]struct{ credential, path string }{
		"own key":                          {agentAppKey, llm},
		"token client":                     {idp.token(t, map[string]any{"azp": "client-b", "sub": "client-b"}), llm},
		"token_subject actor":              {act("subject-agent"), llm},
		"entra_agent actor":                {act("entra-agent"), llm},
		"actor bound after the last push":  {act("late-agent"), llm},
		"the same, unbound client":         {unbound("late-agent"), llm},
		"token_subject, unbound client":    {unbound("subject-agent"), llm},
		"entra_agent, unbound client":      {unbound("entra-agent"), llm},
		"stored OAuth token (consented)":   {consented, tool},
		"stored OAuth token (from ID-JAG)": {idJAG, tool},
	}
	send := func(credential, path string) (int, string, string) {
		t.Helper()
		body := `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`
		if path == tool {
			body = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`
		}
		req, err := http.NewRequest(http.MethodPost, edge.baseURL+path, strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Authorization", "Bearer "+credential)
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		require.NoError(t, err)
		return resp.StatusCode, string(b), resp.Header.Get("Retry-After")
	}
	expect := func(when string, want int, code string) {
		t.Helper()
		for name, w := range ways {
			status, body, retry := send(w.credential, w.path)
			assert.Equal(t, want, status, "%s: %s: %s", when, name, body)
			assert.Contains(t, body, code, "%s: %s", when, name)
			assert.Equal(t, want == http.StatusServiceUnavailable, retry != "", "%s: %s: Retry-After", when, name)
		}
		status, body, _ := send(tokenAuthAppKey, llm)
		assert.Equal(t, http.StatusOK, status, "%s: an ordinary App's key: %s", when, body)
	}
	push := func(status string) {
		t.Helper()
		list, suspended := make([]*pb.AgentAppConfig, 0, len(agents)), []uint32{}
		for _, a := range agents {
			a = proto.Clone(a).(*pb.AgentAppConfig)
			a.Status = status
			list = append(list, a)
			if status != models.AgentStatusActive {
				suspended = append(suspended, a.AppId)
			}
		}
		require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{SuspendedAgentApps: suspended, AgentStatusSet: true, Agents: list, AgentsSet: true}))
	}

	push(models.AgentStatusActive)
	expect("active", http.StatusOK, "")
	push(models.AgentStatusSuspended)
	expect("suspended", http.StatusForbidden, "agent_suspended")
	restart()
	expect("restarted without the hub", http.StatusForbidden, "agent_suspended")

	// A hub too old to send the lists clears nothing, now or on disk.
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Full: true}))
	expect("an older hub", http.StatusForbidden, "agent_suspended")
	restart()
	expect("an older hub, then a restart", http.StatusForbidden, "agent_suspended")

	// Resumed, which outlives a restart too.
	push(models.AgentStatusActive)
	expect("resumed", http.StatusOK, "")
	restart()
	expect("resumed, then a restart", http.StatusOK, "")

	// Lists that cannot be read: nobody knows who is suspended, until the
	// hub's next lists.
	require.NoError(t, db.Model(&mgwdb.HubList{}).Where("1 = 1").Update("data", []byte("damaged")).Error)
	restart()
	expect("unreadable", http.StatusServiceUnavailable, "")
	push(models.AgentStatusActive)
	expect("the hub is back", http.StatusOK, "")
	restart()
	expect("the hub is back, then a restart", http.StatusOK, "")

	// A minimum assurance raised after the last push of the configuration.
	raised := bound(9, "", "")
	raised.MinAssurance = "jwt"
	require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{Agents: []*pb.AgentAppConfig{raised}, AgentsSet: true}))
	restart()
	status, body, _ := send(agentAppKey, llm)
	assert.Equal(t, http.StatusForbidden, status)
	assert.Contains(t, body, "insufficient_identity_assurance")

	// Switched off: the hub's lists have the agent as suspended, and the
	// snapshot, read before or after them, does not have its App.
	off := bound(11, models.AppBindingTokenSubject, "subject-agent")
	off.Status = models.AgentStatusSuspended
	edge.snapshot.Apps = slices.DeleteFunc(edge.snapshot.Apps, func(a *pb.AppConfig) bool { return a.Id == off.AppId })
	edge.snapshot.AgentApps = slices.DeleteFunc(slices.Clone(edge.snapshot.AgentApps), func(a *pb.AgentAppConfig) bool { return a.AppId == off.AppId })
	listsRead := time.Now()
	for when, snapshotRead := range map[string]time.Time{"snapshot before the lists": listsRead.Add(-time.Minute), "snapshot after the lists": listsRead.Add(time.Minute)} {
		edge.snapshot.ReadAt = timestamppb.New(snapshotRead)
		require.NoError(t, store.ApplyAgentLists(&pb.TokenBindingTable{SuspendedAgentApps: []uint32{11}, AgentStatusSet: true,
			Agents: []*pb.AgentAppConfig{off}, AgentsSet: true, ReadAt: timestamppb.New(listsRead)}))
		restart()
		status, body, _ = send(act("subject-agent"), llm)
		assert.Equal(t, http.StatusForbidden, status, "%s: as actor", when)
		assert.Contains(t, body, "agent_suspended", "%s: as actor", when)
		status, body, _ = send(idp.token(t, map[string]any{"sub": "subject-agent"}), llm)
		assert.Equal(t, http.StatusUnauthorized, status, "%s: as subject: %s", when, body)
	}
}
