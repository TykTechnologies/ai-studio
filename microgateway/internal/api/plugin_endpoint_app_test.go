package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/proxy"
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
