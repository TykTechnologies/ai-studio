//go:build enterprise

package integration

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/credhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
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

// Malformed identity claims in a delegated token are refused with
// invalid_token.
func TestAgentApps_MalformedIdentityClaims(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "support-bot", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = []*pb.AgentAppConfig{{AppId: 9, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "support-bot"}}}}
	})
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
		Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}}}}))
	send := func(t *testing.T, claims map[string]any) (int, string) {
		claims["azp"] = "chat-ui"
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions", idp.token(t, claims),
			`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body)
	}
	status, body := send(t, map[string]any{"act": map[string]any{"sub": "support-bot"}})
	require.Equal(t, http.StatusOK, status, body)
	served := edge.backend.GetRequestCount()

	for name, claims := range map[string]map[string]any{
		"act.iss a number":        {"act": map[string]any{"sub": "support-bot", "iss": 7}},
		"act.iss an object":       {"act": map[string]any{"sub": "support-bot", "iss": map[string]any{"a": 1}}},
		"act.iss empty":           {"act": map[string]any{"sub": "support-bot", "iss": ""}},
		"act.iss null":            {"act": map[string]any{"sub": "support-bot", "iss": nil}},
		"nested act.iss a number": {"act": map[string]any{"sub": "support-bot", "act": map[string]any{"sub": "triage-bot", "iss": 7}}},
		"sub an object":           {"sub": map[string]any{"a": 1}, "act": map[string]any{"sub": "support-bot"}},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := send(t, claims)
			assert.Equal(t, http.StatusUnauthorized, status)
			assert.Contains(t, body, "invalid_token")
		})
	}
	assert.Equal(t, served, edge.backend.GetRequestCount(), "nothing reaches the vendor")
}

// activeCredentials is a control plane whose list holds one active key of
// each App.
type activeCredentials []uint

func (apps activeCredentials) SyncCredentials(_ context.Context, _ uint64, apply func(*services.CredentialSyncPage) error) error {
	page := &services.CredentialSyncPage{Full: true, Last: true, Watermark: 1}
	for _, app := range apps {
		page.Credentials = append(page.Credentials, services.SyncedCredentialUpdate{CredentialID: app, SecretHash: "h", AppID: app, Active: true, UpdatedAt: time.Now()})
	}
	return apply(page)
}

// What a request with an actor of an agent's name that another issuer names
// gets, and how it is recorded, with each kind of client and user: as with
// any actor that is no agent. The agent may use tok-keys only and the others
// tok-only only, so an answer tells whose access and limits it was.
func TestAgentApps_ActorOfAnotherIssuerAccessAndRecords(t *testing.T) {
	const agent, member, foreign = 9, 10, "https://unknown.example.test"
	created := timestamppb.New(time.Now().Add(-time.Hour))
	for name, tc := range map[string]struct {
		client string
		linked bool
		app    uint // whose access it is; 0: refused
		user   uint
	}{
		"a client bound to an App":                 {"client-a", true, 7, 0},
		"an unbound client, a user with a project": {"chat-ui", true, member, 42},
		"an unbound client, no user":               {"chat-ui", false, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var denied []identityaudit.Denial
			idp := newTestIDP(t)
			edge := setupTokenAuthEdgeWith(t, idp, func(cfg *config.Config, c *services.ServiceContainer) {
				cfg.Gateway.OnBehalfOfHint = "ignore"
				c.IdentityDenied = func(d identityaudit.Denial) {
					mu.Lock()
					defer mu.Unlock()
					denied = append(denied, d)
				}
				hasher, err := credhash.New("0123456789abcdef0123456789abcdef")
				require.NoError(t, err)
				hybrid := services.NewHybridGatewayService(c.DB, mgwdb.NewRepository(c.DB), "", config.HubSpokeConfig{}, hasher)
				t.Cleanup(hybrid.Stop)
				list, err := services.NewCredentialSync(c.DB, time.Hour)
				require.NoError(t, err)
				require.NoError(t, list.Sync(context.Background(), activeCredentials{member}))
				hybrid.SetCredentialSync(list)
				c.GatewayService = hybrid
			}, func(s *pb.ConfigurationSnapshot) {
				s.Apps[0].LlmIds = []uint32{1}
				s.Apps = append(s.Apps,
					&pb.AppConfig{Id: agent, Name: "support-bot", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created},
					&pb.AppConfig{Id: member, Name: "alice in PROJ-A", IsActive: true, LlmIds: []uint32{1}, CreatedAt: created, UpdatedAt: created,
						UserId: 42, ProjectId: 1, ProjectCode: "PROJ-A", ManagedByProject: true})
				s.ProjectSettings = &pb.ProjectSettingsConfig{PersonalKeysEnabled: true}
				s.AgentApps = []*pb.AgentAppConfig{{AppId: agent, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
					{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "support-bot"}}}}
			})
			if tc.linked {
				require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
					Subject: "alice@example.test", UserId: 42, DefaultProjectId: 1, HasMemberApp: true, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1}}}}))
			}
			token := idp.token(t, map[string]any{"azp": tc.client, "act": map[string]any{"sub": "support-bot", "iss": foreign}})
			send := func(slug string) (int, string) {
				t.Helper()
				req, err := http.NewRequest(http.MethodPost, edge.baseURL+"/llm/rest/"+slug+"/v1/chat/completions",
					strings.NewReader(`{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+token)
				req.Header.Set("X-Tyk-User-Id", "bob@example.test") // not permitted: what the audit trail is told of
				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				b, err := io.ReadAll(resp.Body)
				require.NoError(t, err)
				return resp.StatusCode, string(b)
			}

			status, body := send("tok-only")
			if tc.app == 0 {
				assert.Equal(t, http.StatusForbidden, status)
				assert.Contains(t, body, "subject_not_provisioned")
			} else {
				require.Equal(t, http.StatusOK, status, body)
				ev := waitForIdentityEvent(t, edge.db, "alice@example.test")
				assert.Equal(t, tc.app, ev.AppID)
				assert.Nil(t, ev.AgentID, "no agent's request")
				assert.Equal(t, []string{"support-bot", foreign}, []string{ev.ActingAgent, ev.ActingAgentIssuer}, "the actor, with the issuer that names it")
				if tc.user != 0 {
					require.NotNil(t, ev.IdentityUserID)
					assert.Equal(t, tc.user, *ev.IdentityUserID)
				}
				mu.Lock()
				require.Len(t, denied, 1)
				d := denied[0]
				mu.Unlock()
				assert.Equal(t, tc.app, d.AppID)
				assert.Zero(t, d.AgentID)
				assert.Equal(t, []string{"support-bot", foreign}, []string{d.ActorID, d.ActorIssuer})
			}
			before := edge.backend.GetRequestCount()
			status, _ = send("tok-keys")
			assert.Equal(t, http.StatusForbidden, status, "only the agent may use it")
			assert.Equal(t, before, edge.backend.GetRequestCount(), "nothing reaches the vendor")
			var asAgent int64
			require.NoError(t, edge.db.Model(&mgwdb.AnalyticsEvent{}).Where("agent_id = ? OR app_id = ?", agent, agent).Count(&asAgent).Error)
			assert.Zero(t, asAgent, "nothing is recorded as the agent's")
		})
	}
}

// Once an issuer's removal has reached the gateway, its tokens get the normal
// refusal, not the retryable answer of a removal during validation.
func TestAgentApps_ActorOfARemovedIssuer(t *testing.T) {
	idp := newTestIDP(t)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	edge := setupTokenAuthEdge(t, idp, func(s *pb.ConfigurationSnapshot) {
		s.Apps = append(s.Apps, &pb.AppConfig{Id: 9, Name: "support-bot", IsActive: true, LlmIds: []uint32{2}, CreatedAt: created, UpdatedAt: created})
		s.AgentApps = []*pb.AgentAppConfig{{AppId: 9, Status: models.AgentStatusActive, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenSubject, IssuerId: 4, TenantId: "tenant-1", Value: "support-bot"}}}}
	})
	require.NoError(t, edge.store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 4, IssuerKey: models.TokenIssuerLinkKey(tokenAuthIssuerURL, "", ""),
		Subject: "alice@example.test", UserId: 42, Entitlements: &pb.UserEntitlements{LlmIds: []uint32{1, 2}}}}))
	tokens := map[string]string{}
	for _, client := range []string{"client-a", "chat-ui"} {
		tokens[client] = idp.token(t, map[string]any{"azp": client, "act": map[string]any{"sub": "support-bot"}})
	}
	send := func(client string) (int, string) {
		t.Helper()
		status, body := gatewayPost(t, edge.baseURL+"/llm/rest/tok-keys/v1/chat/completions", tokens[client], `{"model":"gpt-4","messages":[{"role":"user","content":"hello"}]}`)
		return status, string(body)
	}
	for client := range tokens {
		status, body := send(client)
		require.Equal(t, http.StatusOK, status, "%s: %s", client, body)
	}

	edge.snapshot.TokenIssuers = nil
	edge.snapshot.Version, edge.snapshot.Checksum = edge.snapshot.Version+"-removed", "issuer-removed"
	require.NoError(t, services.NewEdgeSyncService(edge.db, "").SyncConfiguration(edge.snapshot))
	for client := range tokens {
		for range 2 {
			status, body := send(client)
			assert.Equal(t, http.StatusUnauthorized, status, "%s: %s", client, body)
		}
	}
}
