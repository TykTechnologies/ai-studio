package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenbinding"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// refusalText is the error code of a refusal in any of the routes' error
// envelopes, or its message when it has none.
func refusalText(body []byte) string {
	var env struct {
		Error   json.RawMessage `json:"error"`
		Message string          `json:"message"`
	}
	_ = json.Unmarshal(body, &env)
	var code string
	if json.Unmarshal(env.Error, &code) == nil && code != "" {
		return code
	}
	var obj struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(env.Error, &obj) == nil && obj.Code != "" {
		return obj.Code
	}
	return env.Message
}

// llmAndPluginRoutes sends one request to the LLM "mock" and to a custom
// endpoint of an edge over db, and checks that both answer it with status
// and, for a refusal, code; the plugin gets only a served request.
func llmAndPluginRoutes(t *testing.T, db *gorm.DB) func(t *testing.T, tokenAuth func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult, project string, status int, code string) {
	t.Helper()
	repo := database.NewRepository(db)
	gateway := services.NewDatabaseGatewayService(db, repo)
	management := services.NewManagementService(db, repo, nil)
	adapter := services.NewGatewayServiceAdapter(gateway, management, nil, services.NewCryptoService(strings.Repeat("k", 32)),
		services.NewFilterService(db, repo), services.NewPluginService(db, repo), nil, db).(*services.GatewayServiceAdapter)
	adapter.SetProjects(services.NewEdgeProjects(db, adapter.GetAppByCredentialID))
	p := proxy.New(adapter, nil, &proxy.Config{})
	require.NoError(t, p.Reload())

	return func(t *testing.T, tokenAuth func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult, project string, status int, code string) {
		t.Helper()
		var denied []identityaudit.Denial
		identityDenied := func(d identityaudit.Denial) { denied = append(denied, d) }
		recorded := identityaudit.Audited(code)
		hook := tokenAuth
		tokenAuth = func(r *http.Request, target proxy.AuthTarget, authorization string) proxy.TokenAuthResult {
			res := hook(r, target, authorization)
			var ie *authidentity.Error
			recorded = recorded || errors.As(res.Err, &ie) && identityaudit.Records(ie)
			return res
		}
		cv := proxy.NewCredentialValidator(adapter, p)
		cv.SetAuthHooks(&proxy.AuthHooks{TokenAuth: tokenAuth, IdentityDenied: identityDenied,
			// A Microgateway always has the policy point.
			PostAuth:     func(http.ResponseWriter, *http.Request, uint) bool { return false },
			ResolveAgent: newResolveAgentHook(services.InstalledAgents, services.TokenIssuer)})
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 43, PluginName: "parity-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, TokenAuth: tokenAuth, AppProjects: adapter,
			Services: &services.ServiceContainer{DB: db, GatewayService: gateway, Management: management, IdentityDenied: identityDenied}}))

		for route, h := range map[string]http.Handler{
			"/llm/rest/mock/v1/chat/completions": cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })),
			"/plugins/parity-ep/things":          router,
		} {
			req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"model":"gpt-4","messages":[]}`))
			req.Header.Set("Authorization", testJWT)
			if project != "" {
				req.Header.Set(projects.HeaderProject, project)
			}
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)
			assert.Equal(t, status, rr.Code, "%s: %s", route, rr.Body.String())
			if status != http.StatusOK {
				assert.Equal(t, code, refusalText(rr.Body.Bytes()), "%s: %s", route, rr.Body.String())
			}
		}
		if recorded {
			// Both tell the audit trail the same, but for what was called.
			require.Len(t, denied, 2)
			resources := map[string]uint{}
			for i := range denied {
				resources[denied[i].ResourceType] = denied[i].ResourceID
				denied[i].ResourceType, denied[i].ResourceID, denied[i].RequestID = "", 0, ""
			}
			assert.Equal(t, denied[0], denied[1])
			assert.Equal(t, code, denied[0].Code)
			assert.NotZero(t, denied[0].AppID)
			assert.Equal(t, uint(43), resources[proxy.AuthTargetPlugin])
			assert.NotZero(t, resources[proxy.AuthTargetLLM])
		} else {
			assert.Empty(t, denied)
		}
		assert.Equal(t, status == http.StatusOK, pm.got != nil, "the plugin is called only for a served request")
	}
}

// The same request to an LLM and to a custom endpoint gets the same status
// and refusal code, also when more than one check would refuse it: both
// routes check the App, the Agent, the project and the Agent's demands in
// the same order.
func TestPluginEndpoint_RefusesAsTheLLMRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_parity_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	const (
		app         = 7701 // the token client's, charged to PROJ-A
		inactiveApp = 7702
		missingApp  = 7703
	)
	agent := func(id uint32, status, minAssurance, subject string) *pb.AgentAppConfig {
		return &pb.AgentAppConfig{AppId: id, Status: status, MinAssurance: minAssurance, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenSubject, IssuerId: 6, Value: subject}}}
	}
	snapshot := func(version string, agents ...*pb.AgentAppConfig) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-parity-" + version, SnapshotTime: timestamppb.Now(), AgentApps: agents,
			TokenIssuers: []*pb.TokenIssuerConfig{{Id: 6, Slug: "idp", IssuerUrl: "https://idp.example.test", Enabled: true}}}))
	}
	snapshot("1", agent(7711, models.AgentStatusSuspended, "", "suspended"), agent(7712, models.AgentStatusActive, "attested", "strict"),
		agent(7713, models.AgentStatusActive, "", "good"), agent(7714, models.AgentStatusActive, "", "inactive"),
		agent(7715, models.AgentStatusActive, "", "missing"))
	t.Cleanup(func() { snapshot("2") }) // process-wide
	authidentity.RegisterRequirementsEnforcer(func(r authidentity.Requirements, c *authidentity.IdentityContext) *authidentity.Error {
		return r.Check(c)
	})
	t.Cleanup(func() { authidentity.RegisterRequirementsEnforcer(nil) })

	llm := &database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	for _, a := range []database.App{
		{Model: gorm.Model{ID: app}, Name: "app", IsActive: true, ProjectID: 51, ProjectCode: "PROJ-A"},
		{Model: gorm.Model{ID: inactiveApp}, Name: "inactive", ProjectID: 51, ProjectCode: "PROJ-A"},
		{Model: gorm.Model{ID: 7712}, Name: "strict", IsActive: true},
		{Model: gorm.Model{ID: 7713}, Name: "good", IsActive: true},
		{Model: gorm.Model{ID: 7714}, Name: "inactive agent"},
	} {
		active := a.IsActive
		require.NoError(t, db.Create(&a).Error)
		require.NoError(t, db.Model(&database.App{}).Where("id = ?", a.ID).Update("is_active", active).Error) // the column defaults to true
		require.NoError(t, db.Create(&database.AppLLM{AppID: a.ID, LLMID: llm.ID, IsActive: true}).Error)
	}
	dropCachedApps(t, app, inactiveApp, missingApp)

	onBoth := llmAndPluginRoutes(t, db)

	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{Issuer: "https://idp.example.test", ID: id, Verification: authidentity.VerificationVerified}
	}
	const inactiveText, unavailable = "app is inactive", "credential_check_unavailable"
	for _, tc := range []struct {
		name, actor, project string
		app                  uint
		status               int
		code                 string
	}{
		{"served", "good", "", app, 200, ""},
		{"served, own project named", "good", "PROJ-A", app, 200, ""},
		{"wrong project", "good", "OTHER", app, 403, "project_mismatch"},
		{"suspended agent", "suspended", "", app, 403, "agent_suspended"},
		{"suspended agent, wrong project", "suspended", "OTHER", app, 403, "agent_suspended"},
		{"below the assurance", "strict", "", app, 403, "insufficient_identity_assurance"},
		{"below the assurance, wrong project", "strict", "OTHER", app, 403, "project_mismatch"},
		{"inactive agent App", "inactive", "", app, 403, inactiveText},
		{"inactive agent App, wrong project", "inactive", "OTHER", app, 403, "project_mismatch"},
		{"agent App not here", "missing", "", app, 503, unavailable},
		{"inactive App, suspended agent", "suspended", "", inactiveApp, 401, "invalid_token"},
		{"App not here, suspended agent", "suspended", "OTHER", missingApp, 401, "invalid_token"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokenAuth := func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
				return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: tc.app, IssuerSlug: "idp", ClientID: "client",
					Identity: &authidentity.IdentityContext{Subject: verified("alice"), Actor: verified(tc.actor), Client: &authidentity.Client{ID: "client"}}}
			}
			onBoth(t, tokenAuth, tc.project, tc.status, tc.code)
		})
	}
}

// A refused token of an agent (Error.Audit) is answered with the generic
// invalid_token on both routes, and both tell the audit trail why, for the
// agent; the same refusal without an agent is not recorded.
func TestPluginEndpoint_AgentTokenRefusalIsRecorded(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_agent_refusal_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, db.Create(&database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}).Error)
	onBoth := llmAndPluginRoutes(t, db)
	for _, audit := range []bool{true, false} {
		ie := authidentity.NewError(authidentity.ErrInvalidToken, "agent_unproven: the token lacks xms_act_fct").ForApp(20)
		ie.Audit = audit
		onBoth(t, func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonAgentUnproven, IssuerSlug: "idp", ClientID: "client", AppID: 20, Err: ie}
		}, "", http.StatusUnauthorized, authidentity.ErrInvalidToken)
	}
}

// tokenOnEveryEndpoint is the gateway's own token authentication, on for
// every endpoint.
type tokenOnEveryEndpoint struct{ *services.TokenAuthenticator }

func (tokenOnEveryEndpoint) Endpoint(string, uint) (services.EndpointTokenAuthSetting, bool, error) {
	return services.EndpointTokenAuthSetting{}, true, nil
}

// fixedValidator verifies every token as res, which a test may change.
type fixedValidator struct{ res *tokenauth.Result }

func (*fixedValidator) Update(tokenauth.Config) {}
func (v *fixedValidator) Validate(context.Context, string, []uint) (*tokenauth.Result, error) {
	res := *v.res
	return &res, nil
}

// A token of a disabled user, or of a client or an actor whose App or agent
// is switched off, is refused by both routes with the same answer, and served
// again once it is back on.
func TestPluginEndpoint_RefusesSwitchedOffAsTheLLMRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openEdgeDB(t)
	const app, bot, issuerURL = 7721, 7722, "https://idp.example.test"
	llm := &database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	for _, id := range []uint{app, bot} {
		require.NoError(t, db.Create(&database.App{Model: gorm.Model{ID: id}, Name: fmt.Sprint(id), IsActive: true}).Error)
		require.NoError(t, db.Create(&database.AppLLM{AppID: id, LLMID: llm.ID, IsActive: true}).Error)
	}
	dropCachedApps(t, app, bot)
	version := 0
	snapshot := func(agents ...*pb.AgentAppConfig) {
		version++
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: fmt.Sprint(version), Checksum: fmt.Sprintf("plugin-endpoint-off-%d", version), SnapshotTime: timestamppb.Now(), AgentApps: agents,
			Apps:         []*pb.AppConfig{{Id: app, Name: "app", IsActive: true, LlmIds: []uint32{uint32(llm.ID)}}, {Id: bot, Name: "bot", IsActive: true, LlmIds: []uint32{uint32(llm.ID)}}},
			Llms:         []*pb.LLMConfig{{Id: uint32(llm.ID), Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}},
			TokenIssuers: []*pb.TokenIssuerConfig{{Id: 7, Slug: "idp", IssuerUrl: issuerURL, SubjectClaim: "sub", Adapter: "generic", Enabled: true}}}))
	}
	t.Cleanup(func() { snapshot() }) // process-wide
	store, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(store.Close)
	push := func(appOff, botOff, aliceOff bool) {
		status := models.AgentStatusActive
		if botOff {
			status = models.AgentStatusSuspended
		}
		snapshot(&pb.AgentAppConfig{AppId: bot, Status: status, Bindings: []*pb.AgentBindingConfig{
			{Kind: models.AppBindingTokenClient, IssuerId: 7, Value: "bot-client"}, {Kind: models.AppBindingTokenSubject, IssuerId: 7, Value: "bot"}}})
		require.NoError(t, store.Apply(tokenbinding.Full(tokenbinding.Table{
			{IssuerID: 7, ClientID: "app-client"}: {AppID: app, Off: appOff}, {IssuerID: 7, ClientID: "bot-client"}: {AppID: bot, Off: botOff}})))
		require.NoError(t, store.ApplyUserLinks(true, []*pb.TokenUserLink{{IssuerId: 7, Subject: "alice", UserId: 42, Disabled: aliceOff,
			IssuerKey: models.TokenIssuerLinkKey(issuerURL, "sub", "generic")}}))
	}
	push(false, false, false)
	onBoth := llmAndPluginRoutes(t, db)

	validator := &fixedValidator{}
	registered := tokenauth.New() // the enterprise one, for the tests after this one; nil in CE
	tokenauth.Register(func() tokenauth.Validator { return validator })
	t.Cleanup(func() {
		if registered == nil {
			tokenauth.Register(nil)
			return
		}
		tokenauth.Register(func() tokenauth.Validator { return registered })
	})
	principal := func(id string) *authidentity.Principal {
		if id == "" {
			return nil
		}
		return &authidentity.Principal{Issuer: issuerURL, ID: id, Verification: authidentity.VerificationVerified}
	}
	type token struct{ subject, actor, client string }
	send := func(t *testing.T, tok token, status int, code string) {
		t.Helper()
		validator.res = &tokenauth.Result{IssuerID: 7, IssuerSlug: "idp", ClientID: tok.client, Subject: tok.subject, Actor: tok.actor,
			Identity: &authidentity.IdentityContext{Subject: principal(tok.subject), Actor: principal(tok.actor), Client: &authidentity.Client{ID: tok.client}}}
		a := services.NewTokenAuthenticator(db, func(s string) (string, error) { return s, nil }, store)
		onBoth(t, newTokenAuthHook(tokenOnEveryEndpoint{a}), "", status, code)
	}
	for _, tc := range []struct {
		name                     string
		tok                      token
		appOff, botOff, aliceOff bool
		status                   int
		code                     string
	}{
		{"disabled user", token{subject: "alice", client: "app-client"}, false, false, true, 403, authidentity.ErrSubjectNotProvisioned},
		{"switched-off App", token{actor: "app-client", client: "app-client"}, true, false, false, 401, "invalid_token"},
		{"switched-off agent", token{actor: "bot-client", client: "bot-client"}, false, true, false, 403, authidentity.ErrAgentSuspended},
		{"switched-off agent as the actor", token{actor: "bot", client: "app-client"}, false, true, false, 403, authidentity.ErrAgentSuspended},
	} {
		t.Run(tc.name, func(t *testing.T) {
			push(false, false, false)
			send(t, tc.tok, http.StatusOK, "")
			push(tc.appOff, tc.botOff, tc.aliceOff)
			send(t, tc.tok, tc.status, tc.code)
			push(false, false, false)
			send(t, tc.tok, http.StatusOK, "")
		})
	}
}
