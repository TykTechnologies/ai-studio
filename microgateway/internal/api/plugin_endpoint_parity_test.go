package api

import (
	"encoding/json"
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

	repo := database.NewRepository(db)
	gateway := services.NewDatabaseGatewayService(db, repo)
	management := services.NewManagementService(db, repo, nil)
	adapter := services.NewGatewayServiceAdapter(gateway, management, nil, services.NewCryptoService(strings.Repeat("k", 32)),
		services.NewFilterService(db, repo), services.NewPluginService(db, repo), nil, db).(*services.GatewayServiceAdapter)
	adapter.SetProjects(services.NewEdgeProjects(db, adapter.GetAppByCredentialID))
	p := proxy.New(adapter, nil, &proxy.Config{})
	require.NoError(t, p.Reload())

	verified := func(id string) *authidentity.Principal {
		return &authidentity.Principal{ID: id, Verification: authidentity.VerificationVerified}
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
			cv := proxy.NewCredentialValidator(adapter, p)
			cv.SetAuthHooks(&proxy.AuthHooks{TokenAuth: tokenAuth,
				// A Microgateway always has the policy point.
				PostAuth:     func(http.ResponseWriter, *http.Request, uint) bool { return false },
				ResolveAgent: newResolveAgentHook(services.InstalledAgents, services.TokenIssuerID)})
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 43, PluginName: "parity-ep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, TokenAuth: tokenAuth, AppProjects: adapter,
				Services: &services.ServiceContainer{DB: db, GatewayService: gateway, Management: management}}))

			for route, h := range map[string]http.Handler{
				"/llm/rest/mock/v1/chat/completions": cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })),
				"/plugins/parity-ep/things":          router,
			} {
				req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"model":"gpt-4","messages":[]}`))
				req.Header.Set("Authorization", testJWT)
				if tc.project != "" {
					req.Header.Set(projects.HeaderProject, tc.project)
				}
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, req)
				assert.Equal(t, tc.status, rr.Code, "%s: %s", route, rr.Body.String())
				if tc.status != http.StatusOK {
					assert.Equal(t, tc.code, refusalText(rr.Body.Bytes()), "%s: %s", route, rr.Body.String())
				}
			}
			assert.Equal(t, tc.status == http.StatusOK, pm.got != nil, "the plugin is called only for a served request")
		})
	}
}
