package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/api"
	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// endpointPlugins serves one custom endpoint, counting the requests that
// reach it.
type endpointPlugins struct {
	api.PluginManagerInterface
	served int
}

func (p *endpointPlugins) GetEndpointRoute(string, string, string) *api.EndpointRouteInfo {
	return &api.EndpointRouteInfo{PluginID: 34, PluginName: "tok-ep", RequireAuth: true}
}

func (p *endpointPlugins) HandleEndpointRequest(context.Context, uint, *pb.EndpointRequest) (*pb.EndpointResponse, error) {
	p.served++
	return &pb.EndpointResponse{StatusCode: http.StatusOK, Body: []byte("ok")}, nil
}

// activeApps answers every App as active.
type activeApps struct {
	services.ManagementServiceInterface
}

func (activeApps) GetApp(id uint) (*database.App, error) {
	app := &database.App{Name: "app", IsActive: true}
	app.ID = id
	return app, nil
}

// Rebuilding the router for the reload coordinator (control mode) keeps
// its hooks: a custom endpoint with token auth on still refuses what token
// auth refuses, instead of letting an auth plugin (or an App key) in.
// (Visor on #1272)
func TestSetReloadCoordinatorKeepsTokenAuth(t *testing.T) {
	plugins := &endpointPlugins{}
	s := &Server{
		config: &config.Config{},
		server: &http.Server{},
		routerConfig: &api.RouterConfig{
			Services:             &services.ServiceContainer{Management: activeApps{}},
			PluginManager:        plugins,
			DisableManagementAPI: true,
			TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
				return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonUnknownIssuer}
			},
			PluginAuth: func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
				return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: 9301}, nil
			},
		},
	}
	s.router = api.SetupRouter(s.routerConfig)

	s.SetReloadCoordinator(nil)
	require.NotNil(t, s.routerConfig.TokenAuth)
	assert.NotNil(t, s.routerConfig.PluginAuth)

	req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
	req.Header.Set("Authorization", "Bearer not-a-token")
	rr := httptest.NewRecorder()
	s.server.Handler.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
	assert.Zero(t, plugins.served, "refused by token auth, not let in by the auth plugin")
}
