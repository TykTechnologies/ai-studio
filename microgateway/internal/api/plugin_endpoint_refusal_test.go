package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
)

// tracedAppManagement answers GetApp with an App whose tracing settings are
// tracing, or with err.
type tracedAppManagement struct {
	services.ManagementServiceInterface
	tracing string
	err     error
	reads   int
}

func (m *tracedAppManagement) GetApp(id uint) (*database.App, error) {
	m.reads++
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
	own := proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7132, IssuerSlug: "idp",
		Identity: &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}}}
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
			require.NotNil(t, ev.Identity.Context)
			assert.Equal(t, "alice", ev.Identity.Context.Subject.ID)
			assert.Equal(t, tc.token.AppID, ev.Identity.Context.AppID)

			assert.Empty(t, serve(&tracedAppManagement{tracing: `{"enabled":false}`}), "tracing off")
			assert.Empty(t, serve(&tracedAppManagement{err: errors.New("locked")}), "the App cannot be read")
		})
	}
}

// An identity refusal found while the token is validated is on the span too,
// and counts as a token refusal, under its own reason, only when it has one
// (a refused JWT-SVID; znqr.320).
func TestPluginEndpoint_TokenIdentityRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	scrape := metrics.Init()
	require.NotNil(t, scrape)
	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })
	// counted is the refusal counter's series of one issuer.
	counted := func(issuer string) []string {
		rr := httptest.NewRecorder()
		scrape.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		var out []string
		for _, line := range strings.Split(rr.Body.String(), "\n") {
			if strings.HasPrefix(line, "aistudio_token_auth_refusals_total{") && strings.Contains(line, `issuer="`+issuer+`"`) {
				out = append(out, line)
			}
		}
		return out
	}

	who := &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}}
	for _, tc := range []struct {
		name, code string
		appID      uint // the token's App
		errAppID   uint // the App the refusal names
		reason     tokenauth.Reason
		status     int
		tracing    string
		traced     bool
	}{
		{name: "jwt-svid", code: authidentity.ErrInvalidToken, appID: 7141, reason: "untrusted_trust_domain", status: http.StatusUnauthorized},
		{name: "suspended", code: authidentity.ErrAgentSuspended, appID: 7141, status: http.StatusForbidden, traced: true},
		{name: "suspended-off", code: authidentity.ErrAgentSuspended, appID: 7141, status: http.StatusForbidden, tracing: `{"enabled":false}`},
		{name: "suspended-svid", code: authidentity.ErrAgentSuspended, errAppID: 7141, reason: "unknown_client", status: http.StatusForbidden, traced: true},
		{name: "suspended-svid-off", code: authidentity.ErrAgentSuspended, errAppID: 7141, reason: "unknown_client", status: http.StatusForbidden, tracing: `{"enabled":false}`},
		{name: "no-user", code: authidentity.ErrSubjectNotProvisioned, status: http.StatusForbidden, traced: true},
		{name: "no-app", code: authidentity.ErrAgentSuspended, status: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issuer := "ep-refusal-" + tc.name
			sink := &endpointSink{}
			agenttrace.SetSink(sink)
			refusal := authidentity.NewError(tc.code, "test").ForApp(tc.errAppID)
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 37, PluginName: "tok-ref", RequireAuth: true}}
			router := gin.New()
			mgmt := &tracedAppManagement{tracing: tc.tracing}
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm,
				Services:      &services.ServiceContainer{Management: mgmt},
				TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
					return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, AppID: tc.appID, IssuerSlug: issuer,
						Identity: who, Reason: tc.reason, Err: refusal}
				},
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ref/things", nil)
			req.Header.Set("Authorization", "Bearer "+testJWT)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			require.Equal(t, tc.status, rr.Code, rr.Body.String())
			assert.JSONEq(t, `{"error":"`+tc.code+`"}`, rr.Body.String())
			assert.Nil(t, pm.got)
			assert.Equal(t, tc.errAppID, refusal.AppID, "a refusal may be shared between requests: not changed")

			var refusals []*agenttrace.Event
			for _, ev := range sink.events {
				if len(ev.GatewayEvents) > 0 {
					refusals = append(refusals, ev)
				}
			}
			if tc.traced {
				require.Len(t, refusals, 1)
				assert.Equal(t, tc.code, refusals[0].GatewayEvents[0].Name)
				assert.Equal(t, max(tc.appID, tc.errAppID), refusals[0].Identity.AppID)
				require.NotNil(t, refusals[0].Identity.Context)
				assert.Equal(t, "alice", refusals[0].Identity.Context.Subject.ID)
			} else {
				assert.Empty(t, refusals)
			}
			if tc.code == authidentity.ErrInvalidToken {
				assert.Zero(t, mgmt.reads, "an App is read only for a refusal that is recorded")
			}

			series := counted(issuer)
			if tc.reason == "" {
				assert.Empty(t, series, "not a token refusal")
				return
			}
			require.Len(t, series, 1)
			assert.Contains(t, series[0], `reason="`+string(tc.reason)+`"`)
			assert.True(t, strings.HasSuffix(series[0], " 1"), series[0])
		})
	}
}
