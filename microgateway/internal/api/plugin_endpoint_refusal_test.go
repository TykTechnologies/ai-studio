package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// tracedAppManagement answers GetApp with an App whose tracing settings are
// tracing, or with err.
type tracedAppManagement struct {
	services.ManagementServiceInterface
	tracing string
	err     error
}

func (m *tracedAppManagement) GetApp(id uint) (*database.App, error) {
	if m.err != nil {
		return nil, m.err
	}
	app := &database.App{IsActive: true, Tracing: []byte(m.tracing)}
	app.ID = id
	return app, nil
}

// An identity refusal on a custom endpoint carries the refusal on its span,
// unless its App switched tracing off or cannot be read (znqr.320).
func TestPluginEndpoint_IdentityRefusalTraced(t *testing.T) {
	gin.SetMode(gin.TestMode)
	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })

	forUser := proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7131, ForUserID: 42, IssuerSlug: "idp",
		Identity: &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}}}
	own := proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7132, IssuerSlug: "idp"}
	suspended := agentregistry.New([]*pb.AgentAppConfig{{AppId: 7132, Status: models.AgentStatusSuspended}})

	for _, tc := range []struct {
		name  string
		token proxy.TokenAuthResult
		code  string
	}{
		{"subject not entitled", forUser, authidentity.ErrSubjectNotEntitled},
		{"agent suspended", own, authidentity.ErrAgentSuspended},
	} {
		serve := func(mgmt services.ManagementServiceInterface) []*agenttrace.Event {
			sink := &endpointSink{}
			agenttrace.SetSink(sink)
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 36, PluginName: "ref-ep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm,
				Services:      &services.ServiceContainer{Management: mgmt},
				Agents:        func() *agentregistry.Registry { return suspended },
				TokenAuth:     func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult { return tc.token },
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/ref-ep/things", nil)
			req.Header.Set("Authorization", "Bearer "+testJWT)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			assert.JSONEq(t, `{"error":"`+tc.code+`"}`, rr.Body.String())
			assert.Nil(t, pm.got)
			return sink.events
		}
		t.Run(tc.name, func(t *testing.T) {
			evs := serve(&tracedAppManagement{})
			require.Len(t, evs, 1)
			ev := evs[0]
			require.Len(t, ev.GatewayEvents, 1)
			assert.Equal(t, agenttrace.GatewayEventAuth, ev.GatewayEvents[0].Type)
			assert.Equal(t, agenttrace.OutcomeBlock, ev.GatewayEvents[0].Outcome)
			assert.Equal(t, tc.code, ev.GatewayEvents[0].Name)
			assert.Equal(t, tc.token.AppID, ev.Identity.AppID)
			if tc.token.Identity != nil {
				require.NotNil(t, ev.Identity.Context)
				assert.Equal(t, "alice", ev.Identity.Context.Subject.ID)
			}

			assert.Empty(t, serve(&tracedAppManagement{tracing: `{"enabled":false}`}), "tracing off")
			assert.Empty(t, serve(&tracedAppManagement{err: errors.New("locked")}), "the App cannot be read")
		})
	}
}
