package api

import (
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
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/authidentitypb"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The on-behalf-of hint on a custom endpoint and on an LLM route: the same
// answer and audit record, and the plugin of either gets the same identity
// (TAS-120, znqr.24).
func TestPluginEndpoint_OnBehalfOfHint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_hint_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	const app = 7731
	snapshot := func(version string, agents ...*pb.AgentAppConfig) {
		require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
			Version: version, Checksum: "plugin-endpoint-hint-" + version, SnapshotTime: timestamppb.Now(), AgentApps: agents,
			TokenIssuers: []*pb.TokenIssuerConfig{{Id: 6, Slug: "idp", IssuerUrl: "https://idp.example.test", Enabled: true}}}))
	}
	agent := func(id uint32, may bool, subject string) *pb.AgentAppConfig {
		return &pb.AgentAppConfig{AppId: id, Name: subject, AgentType: "claude_code", Status: models.AgentStatusActive, MayAssertSubject: may, AssertSubjectPattern: "*@acme.com",
			Bindings: []*pb.AgentBindingConfig{{Kind: models.AppBindingTokenSubject, IssuerId: 6, Value: subject}}}
	}
	snapshot("1", agent(7732, true, "may"), agent(7733, false, "may-not"))
	t.Cleanup(func() { snapshot("2") }) // process-wide
	llm := &database.LLM{Name: "Mock", Slug: "mock", Vendor: "openai", Endpoint: "http://127.0.0.1:1", DefaultModel: "gpt-4", IsActive: true}
	require.NoError(t, db.Create(llm).Error)
	for _, id := range []uint{app, 7732, 7733} {
		require.NoError(t, db.Create(&database.App{Model: gorm.Model{ID: id}, Name: "app", IsActive: true}).Error)
		require.NoError(t, db.Create(&database.AppLLM{AppID: id, LLMID: llm.ID, IsActive: true}).Error)
	}
	dropCachedApps(t, app, 7732, 7733)

	repo := database.NewRepository(db)
	gateway := services.NewDatabaseGatewayService(db, repo)
	management := services.NewManagementService(db, repo, nil)
	adapter := services.NewGatewayServiceAdapter(gateway, management, nil, services.NewCryptoService(strings.Repeat("k", 32)),
		services.NewFilterService(db, repo), services.NewPluginService(db, repo), nil, db).(*services.GatewayServiceAdapter)
	adapter.SetProjects(services.NewEdgeProjects(db, adapter.GetAppByCredentialID))
	p := proxy.New(adapter, nil, &proxy.Config{})
	require.NoError(t, p.Reload())

	type want struct{ id, how string }
	const ignore, reject = authidentity.HintIgnore, authidentity.HintReject
	for _, tc := range []struct {
		name, actor string
		verified    bool
		hint        string
		mode        authidentity.HintMode
		denied      bool
		want        want
	}{
		{"permitted", "may", false, "bob@acme.com", reject, false, want{"bob@acme.com", "asserted"}},
		{"permitted, verified subject", "may", true, "bob@acme.com", reject, false, want{"alice", "verified"}},
		{"outside the pattern, ignored", "may", false, "bob@evil.example", ignore, true, want{"bob@evil.example", "declared"}},
		{"not permitted, ignored", "may-not", false, "bob@acme.com", ignore, true, want{"bob@acme.com", "declared"}},
		{"not permitted, ignored, verified subject", "may-not", true, "bob@acme.com", ignore, true, want{"alice", "verified"}},
		{"not permitted, rejected", "may-not", false, "bob@acme.com", reject, true, want{}},
		{"not permitted, rejected, verified subject", "may-not", true, "bob@acme.com", reject, true, want{}},
		{"no hint", "may", false, "", reject, false, want{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tokenAuth := func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
				id := &authidentity.IdentityContext{Actor: &authidentity.Principal{ID: tc.actor, Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: "client"}}
				if tc.verified {
					id.Subject = &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}
				}
				return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: app, IssuerSlug: "idp", ClientID: "client", Identity: id}
			}
			var denied []identityaudit.Denial
			identityDenied := func(d identityaudit.Denial) { denied = append(denied, d) }
			var onLLM *pb.IdentityContextProto
			cv := proxy.NewCredentialValidator(adapter, p)
			cv.SetAuthHooks(&proxy.AuthHooks{TokenAuth: tokenAuth, IdentityDenied: identityDenied, OnBehalfOfHint: tc.mode,
				PostAuth: func(_ http.ResponseWriter, r *http.Request, _ uint) bool {
					onLLM = authidentitypb.ToProto(proxy.AuthIdentityFromContext(r.Context()).Context())
					return false
				},
				ResolveAgent: newResolveAgentHook(services.InstalledAgents, services.TokenIssuerID)})
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "hint-ep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, TokenAuth: tokenAuth, AppProjects: adapter, OnBehalfOfHint: tc.mode,
				Services: &services.ServiceContainer{DB: db, GatewayService: gateway, Management: management, IdentityDenied: identityDenied}}))

			refused := tc.denied && tc.mode == reject
			for route, h := range map[string]http.Handler{
				"/llm/rest/mock/v1/chat/completions": cv.Middleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })),
				"/plugins/hint-ep/things":            router,
			} {
				req := httptest.NewRequest(http.MethodPost, route, strings.NewReader(`{"model":"gpt-4","messages":[]}`))
				req.Header.Set("Authorization", testJWT)
				req.Header.Set("X-Tyk-Session-Id", "s-1")
				if tc.hint != "" {
					req.Header.Set("X-Tyk-User-Id", tc.hint)
				}
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, req)
				if refused {
					assert.Equal(t, http.StatusForbidden, rr.Code, route)
					assert.Equal(t, authidentity.ErrOnBehalfOfNotPermitted, refusalText(rr.Body.Bytes()), route)
				} else {
					assert.Equal(t, http.StatusOK, rr.Code, "%s: %s", route, rr.Body.String())
				}
			}

			if tc.denied {
				require.Len(t, denied, 2, "one record per request")
				resources := map[string]uint{}
				for i := range denied {
					resources[denied[i].ResourceType] = denied[i].ResourceID
					denied[i].ResourceType, denied[i].ResourceID, denied[i].RequestID = "", 0, ""
				}
				assert.Equal(t, denied[0], denied[1], "the same but for what was called")
				assert.Equal(t, tc.mode == ignore, denied[0].Ignored)
				assert.Equal(t, map[string]uint{proxy.AuthTargetPlugin: 44, proxy.AuthTargetLLM: llm.ID}, resources)
			} else {
				assert.Empty(t, denied)
			}
			if refused {
				assert.Nil(t, onLLM, "no plugin sees a refused request")
				assert.Nil(t, pm.got)
				return
			}
			require.NotNil(t, pm.got)
			got := pm.got.Context.GetIdentity()
			require.NotNil(t, got)
			assert.Equal(t, want{got.GetSubject().GetId(), got.GetSubject().GetVerification()}, tc.want)
			assert.Equal(t, tc.want.how == "asserted", got.SubjectAsserted)
			assert.Zero(t, got.UserId, "never resolved to a user")
			assert.Equal(t, "s-1", got.SessionId)
			assert.Equal(t, onLLM.String(), got.String(), "as on the LLM routes")
			assert.NotContains(t, got.String(), strings.TrimPrefix(testJWT, "Bearer "))
			assert.Empty(t, pm.got.Subject, "what an auth plugin returned, never the hint")
			assert.Equal(t, tc.hint, pm.got.Headers["X-Tyk-User-Id"], "the header stays as it came")
		})
	}

	t.Run("an endpoint without authentication has no identity", func(t *testing.T) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "hint-ep"}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, OnBehalfOfHint: reject}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/hint-ep/things", nil)
		req.Header.Set("X-Tyk-User-Id", "bob@acme.com")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusOK, rr.Code)
		require.NotNil(t, pm.got)
		assert.Nil(t, pm.got.Context.GetIdentity())
	})
}
