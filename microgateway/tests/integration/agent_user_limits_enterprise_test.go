//go:build enterprise

package integration

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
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

// An agent acting for a user reaches only what the client's App, the agent
// and the user may all use, whichever kind of client the token was issued to
// (contract section 5, TAS-84 znqr.431), on LLM and tool routes. Agent App A
// (7) and ordinary App P (10) hold LLMs and tools 1, 2 and 3, acting agent B
// (9) holds 1 and 3, and dave is entitled to 1 and 2.
func TestAgentApps_TheUsersLimitsThroughEveryClient(t *testing.T) {
	const agentA, agentB, appP, dave = 7, 9, 10, 42
	idp := newTestIDP(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"ok":true}`)
	}))
	t.Cleanup(upstream.Close)
	t.Cleanup(services.ForgetAgents) // process-wide
	spec := base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"T","version":"1"},"servers":[{"url":"` + upstream.URL + `"}],
		"paths":{"/run":{"get":{"operationId":"run","responses":{"200":{"description":"ok"}}}}}}`))
	created := timestamppb.New(time.Now().Add(-time.Hour))
	on := &pb.EndpointTokenAuthConfig{Enabled: true, IssuerIds: []uint32{4}}
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		third := s.Llms[0]
		s.Llms = append(s.Llms, &pb.LLMConfig{Id: 3, Name: "third", Slug: "third", Vendor: third.Vendor, Endpoint: third.Endpoint,
			ApiKeyEncrypted: third.ApiKeyEncrypted, DefaultModel: "gpt-4", IsActive: true, CreatedAt: created, UpdatedAt: created, TokenAuth: on})
		s.Apps[0].LlmIds, s.Apps[0].ToolIds = []uint32{1, 2, 3}, []uint32{1, 2, 3}
		s.Apps = append(s.Apps,
			&pb.AppConfig{Id: agentB, Name: "agent-b", IsActive: true, LlmIds: []uint32{1, 3}, ToolIds: []uint32{1, 3}, CreatedAt: created, UpdatedAt: created},
			&pb.AppConfig{Id: appP, Name: "app-p", IsActive: true, LlmIds: []uint32{1, 2, 3}, ToolIds: []uint32{1, 2, 3}, CreatedAt: created, UpdatedAt: created})
		for id := uint32(1); id <= 3; id++ {
			slug := fmt.Sprintf("tool-%d", id)
			s.Tools = append(s.Tools, &pb.ToolConfig{Id: id, Name: slug, Slug: slug, ToolType: "REST", IsActive: true, OasSpec: spec,
				AvailableOperations: "run", CreatedAt: created, UpdatedAt: created, TokenAuth: on})
		}
		binding := func(kind, value string) []*pb.AgentBindingConfig {
			return []*pb.AgentBindingConfig{{Kind: kind, IssuerId: 4, TenantId: "tenant-1", Value: value}}
		}
		s.AgentApps = []*pb.AgentAppConfig{
			{AppId: agentA, Status: models.AgentStatusActive, Bindings: binding(models.AppBindingTokenClient, "client-a")},
			{AppId: agentB, Status: models.AgentStatusActive, Bindings: binding(models.AppBindingTokenSubject, "agent-b")},
		}
	})
	require.NoError(t, edge.store.Apply(tokenbinding.Full(tokenbinding.FromProto([]*pb.TokenBinding{
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-a", AppId: agentA},
		{IssuerId: 4, TenantId: "tenant-1", ClientId: "client-p", AppId: appP},
	}))))
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
		Subject: "dave", UserId: dave, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}, ToolIds: []uint32{1, 2}}}}))

	llms := map[int]string{1: "tok-only", 2: "tok-keys", 3: "third"}
	call := func(token, kind string, n int) (int, string) {
		t.Helper()
		if kind == "tool" {
			status, body := gatewayPost(t, fmt.Sprintf("%s/tools/tool-%d", edge.baseURL, n), token, `{"operation_id":"run"}`)
			return status, string(body)
		}
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/"+llms[n]+"/v1/chat/completions", token, `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body)
	}
	delegated := func(subject, client string) string {
		return idp.token(t, map[string]any{"sub": subject, "azp": client, "act": map[string]any{"sub": "agent-b"}})
	}
	// An App without the grant: 403 on an LLM route, 401 on a tool's.
	noGrant := map[string]int{"LLM": http.StatusForbidden, "tool": http.StatusUnauthorized}
	for client, app := range map[string]uint{"client-a": agentA, "unbound": agentB, "client-p": appP} {
		forDave, forCarol := delegated("dave", client), delegated("carol", client)
		for _, kind := range []string{"LLM", "tool"} {
			name := client + " " + kind
			status, body := call(forDave, kind, 1)
			assert.Equal(t, http.StatusOK, status, "%s 1: all may use it: %s", name, body)
			status, body = call(forDave, kind, 2)
			assert.Equal(t, noGrant[kind], status, "%s 2: agent B may not use it: %s", name, body)
			status, body = call(forDave, kind, 3)
			assert.Equal(t, http.StatusForbidden, status, "%s 3: dave may not use it", name)
			assert.Contains(t, body, "subject_not_entitled", "%s 3", name)
			status, body = call(forCarol, kind, 1)
			assert.Equal(t, http.StatusForbidden, status, "%s: carol is no user", name)
			assert.Contains(t, body, "subject_not_provisioned", name)
		}
		var ev mgwdb.AnalyticsEvent
		require.Eventually(t, func() bool {
			return edge.db.Where("app_id = ? AND agent_id = ? AND on_behalf_of = ?", app, agentB, "dave").First(&ev).Error == nil
		}, 15*time.Second, 100*time.Millisecond, "%s: recorded as App %d's usage", client, app)
		if assert.NotNil(t, ev.IdentityUserID, client) {
			assert.EqualValues(t, dave, *ev.IdentityUserID, client)
		}
	}

	// No agent acting: App P's own access, the person recorded only.
	for _, subject := range []string{"dave", "carol"} {
		token := idp.token(t, map[string]any{"sub": subject, "azp": "client-p"})
		for _, kind := range []string{"LLM", "tool"} {
			status, body := call(token, kind, 3)
			assert.Equal(t, http.StatusOK, status, "%s, %s: %s", subject, kind, body)
		}
	}
}
