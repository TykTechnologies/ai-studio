package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// endpointAppManagement serves GetApp for the plugin endpoint's App lookup.
type endpointAppManagement struct {
	services.ManagementServiceInterface
	app *database.App
}

func (m *endpointAppManagement) GetApp(uint) (*database.App, error) { return m.app, nil }

// A custom endpoint's plugin sees the App's budget and its period as stored
// on the gateway (TAS-46); "" is unset (monthly).
func TestPluginEndpoint_AppBudgetPeriod(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for id, period := range map[uint]string{7201: "weekly", 7202: ""} {
		app := &database.App{Name: "budgeted", IsActive: true, MonthlyBudget: 25, BudgetPeriod: period}
		app.ID = id
		pluginAuth := func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
			return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: id}, nil
		}
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 33, PluginName: "my-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm, PluginAuth: pluginAuth,
			Services: &services.ServiceContainer{Management: &endpointAppManagement{app: app}},
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/my-ep/things", nil)
		req.Header.Set("Authorization", "Bearer jwt")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())

		require.NotNil(t, pm.got.App, "the App is fetched from the gateway's store")
		assert.Equal(t, 25.0, pm.got.App.MonthlyBudget)
		assert.Equal(t, period, pm.got.App.BudgetPeriod)
	}
}

// personalKeyGateway validates every key as user 42's personal key.
type personalKeyGateway struct {
	services.GatewayServiceInterface
}

func (personalKeyGateway) ValidateAPIToken(string) (*services.TokenValidationResult, error) {
	return &services.TokenValidationResult{TokenID: 1, PersonalUserID: 42}, nil
}

// memberAppProjects resolves every personal key to one App.
type memberAppProjects struct {
	projects.Service
	app uint
}

func (p memberAppProjects) ResolveRequest(context.Context, *models.Credential, *models.App, string) (*projects.Resolution, error) {
	return &projects.Resolution{App: &models.App{ID: p.app, IsActive: true}}, nil
}

// Whatever the credential, the plugin never gets a request whose App cannot be
// read (503 with Retry-After), does not exist or is inactive.
func TestPluginEndpoint_NeedsItsApp(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const id = 7801
	dropCachedApps(t, id)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_needs_app_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	app := func(active bool) *database.App { return &database.App{Model: gorm.Model{ID: id}, IsActive: active} }

	credentials := map[string]*RouterConfig{
		"App key": {Services: &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: id}}},
		"personal key": {Services: &services.ServiceContainer{GatewayService: personalKeyGateway{}},
			AppProjects: &edgeAppProjects{db: db, ps: memberAppProjects{app: id}}},
		"token": {Services: &services.ServiceContainer{}, TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: id, IssuerSlug: "idp"}
		}},
		"auth plugin": {Services: &services.ServiceContainer{}, PluginAuth: func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
			return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: id}, nil
		}},
	}
	for name, cfg := range credentials {
		inactive := http.StatusForbidden
		if name == "token" {
			inactive = http.StatusUnauthorized
		}
		for _, tc := range []struct {
			name   string
			store  services.ManagementServiceInterface
			status int
		}{
			{"served", &endpointAppManagement{app: app(true)}, http.StatusOK},
			{"not readable", &failingAppManagement{err: errors.New("database is locked")}, http.StatusServiceUnavailable},
			{"no App store", nil, http.StatusServiceUnavailable},
			{"plugin resources not readable", &endpointAppManagement{app: &database.App{Model: gorm.Model{ID: id}, IsActive: true, PluginResourcesJSON: []byte("{")}}, http.StatusServiceUnavailable},
			{"null plugin resource", &endpointAppManagement{app: &database.App{Model: gorm.Model{ID: id}, IsActive: true, PluginResourcesJSON: []byte("[null]")}}, http.StatusServiceUnavailable},
			{"null instance", &endpointAppManagement{app: &database.App{Model: gorm.Model{ID: id}, IsActive: true, PluginResourcesJSON: []byte(`[{"plugin_id":1,"instances":[null]}]`)}}, http.StatusServiceUnavailable},
			{"not there", services.NewManagementService(db, database.NewRepository(db), nil), http.StatusUnauthorized},
			{"inactive", &endpointAppManagement{app: app(false)}, inactive},
		} {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				dropCachedApps(t, id)
				pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "app-ep", RequireAuth: true}}
				cfg := *cfg
				cfg.PluginManager = pm
				cfg.Services = &services.ServiceContainer{GatewayService: cfg.Services.GatewayService, Management: tc.store}
				router := gin.New()
				router.Any("/plugins/*path", handlePluginEndpoint(&cfg))
				req := httptest.NewRequest(http.MethodGet, "/plugins/app-ep/things", nil)
				req.Header.Set("Authorization", "Bearer credential")
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, req)
				require.Equal(t, tc.status, rr.Code, rr.Body.String())
				assert.Equal(t, tc.status == http.StatusOK, pm.got != nil, "only a served request reaches the plugin")
				if tc.status == http.StatusServiceUnavailable {
					assert.NotEmpty(t, rr.Header().Get("Retry-After"))
					assert.Equal(t, "credential_check_unavailable", refusalText(rr.Body.Bytes()))
				}
			})
		}
	}

	// The App can't be read and its agent is suspended: as on the LLM routes,
	// a token and an auth plugin's credential get the App's 503, an App key the
	// agent's refusal.
	reg := agentregistry.NewKnowing([]*pb.AgentAppConfig{{AppId: id, Status: models.AgentStatusSuspended}}, nil)
	for name, want := range map[string]int{"App key": http.StatusForbidden, "token": http.StatusServiceUnavailable, "auth plugin": http.StatusServiceUnavailable} {
		t.Run(name+"/not readable, agent suspended", func(t *testing.T) {
			dropCachedApps(t, id)
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "app-ep", RequireAuth: true}}
			cfg := *credentials[name]
			cfg.PluginManager = pm
			cfg.Agents = func() *agentregistry.Registry { return reg }
			cfg.Services = &services.ServiceContainer{GatewayService: cfg.Services.GatewayService, Management: &failingAppManagement{err: errors.New("database is locked")}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&cfg))
			req := httptest.NewRequest(http.MethodGet, "/plugins/app-ep/things", nil)
			req.Header.Set("Authorization", "Bearer credential")
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			assert.Equal(t, want, rr.Code, rr.Body.String())
			assert.Nil(t, pm.got)
		})
	}

	// The App is still in the endpoint cache, but its row is gone: its project
	// cannot be checked.
	t.Run("deleted while cached", func(t *testing.T) {
		dropCachedApps(t, id)
		endpointAppCache.set(id, &pb.App{Id: id, IsActive: true})
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "app-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, Services: &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: id}},
			AppProjects: &edgeAppProjects{db: db, ps: services.NewEdgeProjects(db, nil)}}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/app-ep/things", nil)
		req.Header.Set("Authorization", "Bearer credential")
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
		assert.Nil(t, pm.got)
	})
}

// The agent checks apply to every way of sending an App key to a plugin
// endpoint.
func TestPluginEndpoint_AgentChecksEveryKeyForm(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const id = 7191
	for _, form := range []struct{ name, header, query string }{
		{"Bearer", "Bearer credential", ""},
		{"Authorization", "credential", ""},
		{"query", "", "?token=credential"},
	} {
		for _, tc := range []struct {
			name   string
			agents []*pb.AgentAppConfig
			status int
			code   string
		}{
			{"ordinary App", nil, http.StatusOK, ""},
			{"suspended agent", []*pb.AgentAppConfig{{AppId: id, Status: models.AgentStatusSuspended}}, http.StatusForbidden, authidentity.ErrAgentSuspended},
			{"below the minimum assurance", []*pb.AgentAppConfig{{AppId: id, Status: models.AgentStatusActive, MinAssurance: "attested"}}, http.StatusForbidden, authidentity.ErrInsufficientIdentityAssurance},
		} {
			t.Run(form.name+"/"+tc.name, func(t *testing.T) {
				dropCachedApps(t, id)
				endpointAppCache.set(id, &pb.App{Id: id, IsActive: true})
				reg := agentregistry.New(tc.agents)
				pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 44, PluginName: "app-ep", RequireAuth: true}}
				router := gin.New()
				router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, Agents: func() *agentregistry.Registry { return reg },
					Services: &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: id}}}))
				req := httptest.NewRequest(http.MethodGet, "/plugins/app-ep/things"+form.query, nil)
				if form.header != "" {
					req.Header.Set("Authorization", form.header)
				}
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, req)
				assert.Equal(t, tc.status, rr.Code, rr.Body.String())
				assert.Equal(t, tc.status == http.StatusOK, pm.got != nil)
				if tc.code != "" {
					assert.Contains(t, rr.Body.String(), tc.code)
				}
			})
		}
	}
}

// The acting agent's App is read with one query for what the checks need.
func TestManagementService_GetAppGrants(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:app_grants_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	require.NoError(t, db.Create(&database.App{Model: gorm.Model{ID: 5}, Name: "agent", IsActive: true, PluginResourcesJSON: []byte(`[]`)}).Error)
	queries := 0
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:count", func(*gorm.DB) { queries++ }))
	m := services.NewManagementService(db, database.NewRepository(db), nil)
	app, err := m.GetAppGrants(5)
	require.NoError(t, err)
	assert.Equal(t, 1, queries)
	assert.EqualValues(t, 5, app.ID)
	assert.True(t, app.IsActive)
	assert.JSONEq(t, `[]`, string(app.PluginResourcesJSON))
	assert.Empty(t, app.Name, "not read")
	_, err = m.GetAppGrants(6)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// The configuration provider's App has no plugin resources: a management
// service on it says so, and does not answer that the App holds none.
func TestProviderAwareManagementService_GetAppGrants(t *testing.T) {
	_, err := services.NewProviderAwareManagementService(nil, nil).GetAppGrants(5)
	assert.Error(t, err)
}
