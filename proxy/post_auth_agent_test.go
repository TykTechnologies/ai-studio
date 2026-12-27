package proxy

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

// The post_auth hook sees the request's Agent and agent type as the rest of
// the request does (the response hooks among it), whatever the credential,
// and is not asked about a suspended Agent (TAS-84 znqr.322).
func TestPostAuth_SeesTheAgent(t *testing.T) {
	const agentClient = "agent-cli"
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	app := strconv.FormatUint(uint64(h.app.ID), 10)

	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{Issuer: "https://idp.example", ID: id, Verification: authidentity.VerificationVerified}
	}
	tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
	tokens.appKeys = true
	tokens.results["Bearer delegated"] = TokenAuthResult{Outcome: TokenAuthAccepted, AppID: h.app.ID, IssuerSlug: "idp",
		Identity: &authidentity.IdentityContext{Subject: verified("alice"), Actor: verified(agentClient)}}

	agent := func(id uint, status string) *pb.AgentAppConfig {
		return &pb.AgentAppConfig{AppId: uint32(id), Name: "bot", Status: status, AgentType: "research",
			Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenClient, IssuerId: 7, Value: agentClient}}}
	}
	const other = 9001 // an agent App that is not the credential's
	require.NoError(t, h.db.Create(&models.App{ID: other, Name: "bot", IsActive: true, LLMs: []models.LLM{*h.primary}}).Error)
	ownKey := agentregistry.New([]*pb.AgentAppConfig{agent(h.app.ID, models.AgentStatusActive)})
	untyped := agentregistry.New([]*pb.AgentAppConfig{{AppId: uint32(h.app.ID), Name: "bot", Status: models.AgentStatusActive}})
	suspended := agentregistry.New([]*pb.AgentAppConfig{agent(h.app.ID, models.AgentStatusSuspended)})
	actor := agentregistry.New([]*pb.AgentAppConfig{agent(other, models.AgentStatusActive)})
	actorSuspended := agentregistry.New([]*pb.AgentAppConfig{agent(other, models.AgentStatusSuspended)})
	unknown := agentregistry.NewKnowing(nil, map[uint32]bool{uint32(h.app.ID): true})

	for _, tc := range []struct {
		name    string
		reg     *agentregistry.Registry
		path    string
		headers []string
		agentID string
		typ     *authidentity.AgentType
		status  int
	}{
		{name: "App key", reg: actor, headers: []string{"Authorization", "Bearer " + h.apiKey}, status: 200},
		{name: "App key, detected harness", reg: actor, headers: []string{"Authorization", "Bearer " + h.apiKey, "User-Agent", "claude-cli/2.1.0"},
			typ: &authidentity.AgentType{ID: "claude_code", Version: "2.1.0", Source: authidentity.AgentTypeDetected}, status: 200},
		{name: "agent key", reg: ownKey, headers: []string{"Authorization", "Bearer " + h.apiKey}, agentID: app,
			typ: &authidentity.AgentType{ID: "research", Source: authidentity.AgentTypeRegistry}, status: 200},
		{name: "agent key, other declared type", reg: ownKey, headers: []string{"Authorization", "Bearer " + h.apiKey, authidentity.HeaderAgentType, "codex"},
			agentID: app, typ: &authidentity.AgentType{ID: "research", Source: authidentity.AgentTypeRegistry}, status: 200},
		{name: "agent key, no registered type", reg: untyped, headers: []string{"Authorization", "Bearer " + h.apiKey, authidentity.HeaderAgentType, "codex"},
			agentID: app, typ: &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeDeclared}, status: 200},
		{name: "agent key without Bearer", reg: ownKey, path: "/ai/primary/v1/chat/completions", headers: []string{"Authorization", h.apiKey}, agentID: app,
			typ: &authidentity.AgentType{ID: "research", Source: authidentity.AgentTypeRegistry}, status: 200},
		{name: "token with an actor", reg: actor, headers: []string{"Authorization", "Bearer delegated"}, agentID: "9001",
			typ: &authidentity.AgentType{ID: "research", Source: authidentity.AgentTypeRegistry}, status: 200},
		{name: "suspended agent key", reg: suspended, headers: []string{"Authorization", "Bearer " + h.apiKey}, status: 403},
		{name: "suspended actor", reg: actorSuspended, headers: []string{"Authorization", "Bearer delegated"}, status: 403},
		{name: "agent without details here", reg: unknown, headers: []string{"Authorization", "Bearer " + h.apiKey}, status: 503},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hook, served *AuthIdentity
			h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook,
				PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
					id := *AuthIdentityFromContext(r.Context())
					hook = &id
					return false
				},
				ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
					req := agentregistry.Request{Identity: &id.IdentityContext}
					if id.Method == AuthMethodToken {
						req.IssuerID, req.IssuerURL = 7, "https://idp.example"
					}
					a, err := tc.reg.Resolve(req)
					if err != nil {
						return err
					}
					agentregistry.Apply(id, a, r.Header)
					return nil
				}})
			path := "/llm/rest/primary/v1/chat/completions"
			if tc.path != "" {
				path = tc.path
			}
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(failoverChatBody))
			for i := 0; i < len(tc.headers); i += 2 {
				req.Header.Set(tc.headers[i], tc.headers[i+1])
			}
			rr := httptest.NewRecorder()
			h.proxy.credValidator.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				served = AuthIdentityFromContext(r.Context())
			})).ServeHTTP(rr, req)

			require.Equal(t, tc.status, rr.Code, rr.Body.String())
			if tc.status != 200 {
				assert.Nil(t, hook, "the hook is not asked")
				assert.Nil(t, served)
				if tc.status == 403 {
					assert.Contains(t, rr.Body.String(), authidentity.ErrAgentSuspended)
				}
				return
			}
			require.NotNil(t, hook)
			require.NotNil(t, served)
			assert.Equal(t, tc.agentID, hook.AgentID)
			assert.Equal(t, tc.typ, hook.AgentType)
			assert.Equal(t, served.AgentID, hook.AgentID)
			assert.Equal(t, served.AgentType, hook.AgentType)
			assert.Equal(t, served.AgentTypeConflict, hook.AgentTypeConflict)
		})
	}
}

// What a post_auth plugin sets on the request counts afterwards, as before:
// the identity is resolved again from the headers it leaves.
func TestPostAuth_PluginHeadersCount(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	h.proxy.SetAuthHooks(&AuthHooks{PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
		assert.Equal(t, "from-client", AuthIdentityFromContext(r.Context()).SessionID)
		r.Header.Set(authidentity.HeaderSessionID, "from-plugin")
		r.Header.Set(authidentity.HeaderAgentType, "billing")
		return false
	}})
	req := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
	req.Header.Set("Authorization", "Bearer "+h.apiKey)
	req.Header.Set(authidentity.HeaderSessionID, "from-client")
	var served *AuthIdentity
	h.proxy.credValidator.Middleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		served = AuthIdentityFromContext(r.Context())
	})).ServeHTTP(httptest.NewRecorder(), req)
	require.NotNil(t, served)
	assert.Equal(t, "from-plugin", served.SessionID)
	assert.Equal(t, "billing", served.AgentType.ID)
}
