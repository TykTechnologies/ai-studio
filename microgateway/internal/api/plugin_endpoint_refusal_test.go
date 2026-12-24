package api

import (
	"errors"
	"fmt"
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
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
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

func (m *tracedAppManagement) GetAppGrants(id uint) (*database.App, error) { return m.GetApp(id) }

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
			assert.Equal(t, tc.code, ev.ErrorType, "the code, not the status")
			assert.Equal(t, http.StatusForbidden, ev.HTTPStatus)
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
		wantApp    uint // the App it is recorded under
	}{
		{name: "jwt-svid", code: authidentity.ErrInvalidToken, appID: 7141, reason: "untrusted_trust_domain", status: http.StatusUnauthorized},
		{name: "suspended", code: authidentity.ErrAgentSuspended, appID: 7141, status: http.StatusForbidden, traced: true, wantApp: 7141},
		{name: "suspended-off", code: authidentity.ErrAgentSuspended, appID: 7141, status: http.StatusForbidden, tracing: `{"enabled":false}`},
		{name: "suspended-svid", code: authidentity.ErrAgentSuspended, errAppID: 7141, reason: "unknown_client", status: http.StatusForbidden, traced: true, wantApp: 7141},
		{name: "suspended-svid-off", code: authidentity.ErrAgentSuspended, errAppID: 7141, reason: "unknown_client", status: http.StatusForbidden, tracing: `{"enabled":false}`},
		{name: "suspended-other", code: authidentity.ErrAgentSuspended, appID: 7142, errAppID: 7141, status: http.StatusForbidden, traced: true, wantApp: 7141},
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
				assert.Equal(t, tc.code, refusals[0].ErrorType, "the code, not the status")
				assert.Equal(t, tc.status, refusals[0].HTTPStatus)
				assert.Equal(t, tc.wantApp, refusals[0].Identity.AppID)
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

	// Not an identity refusal: the token of an issuer without usable keys.
	t.Run("no keys", func(t *testing.T) {
		const issuer = "ep-refusal-no-keys"
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 37, PluginName: "tok-ref", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm,
			Services:      &services.ServiceContainer{Management: &tracedAppManagement{}},
			TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
				return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, IssuerSlug: issuer,
					Reason: tokenauth.ReasonJWKSUnavailable, Err: coresvc.ErrCredentialCheckUnavailable}
			},
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ref/things", nil)
		req.Header.Set("Authorization", "Bearer "+testJWT)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
		assert.Nil(t, pm.got)
		series := counted(issuer)
		require.Len(t, series, 1)
		assert.Contains(t, series[0], `reason="jwks_unavailable"`)
		assert.True(t, strings.HasSuffix(series[0], " 1"), series[0])
	})
}

// A refusal the audit trail records is answered as such by a gateway
// without services or without a reporter too.
func TestPluginEndpoint_AuditedRefusalWithoutReporter(t *testing.T) {
	gin.SetMode(gin.TestMode)
	code := authidentity.ErrInsufficientIdentityAssurance
	require.True(t, identityaudit.Audited(code))
	for name, svcs := range map[string]*services.ServiceContainer{"no services": nil, "no reporter": {}} {
		t.Run(name, func(t *testing.T) {
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 38, PluginName: "no-rep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm,
				Services:      svcs,
				TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
					return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, AppID: 7151, Err: authidentity.NewError(code, "test")}
				},
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/no-rep/things", nil)
			req.Header.Set("Authorization", "Bearer "+testJWT)
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			assert.Equal(t, authidentity.NewError(code, "").Status(), rr.Code)
			assert.JSONEq(t, `{"error":"`+code+`"}`, rr.Body.String())
			assert.Nil(t, pm.got, "the plugin is not called")
		})
	}
}

// refusingKeyGateway refuses every App key and personal key with err.
type refusingKeyGateway struct {
	services.GatewayServiceInterface
	err error
}

func (g *refusingKeyGateway) ValidateAPIToken(string) (*services.TokenValidationResult, error) {
	return nil, g.err
}

// A refused key or token is answered with the status and code of the LLM
// routes (proxy.ClassifyRefusal), never with the error's text, which can name
// the App; an agent's is on the span with its code (znqr.341).
func TestPluginEndpoint_CredentialRefusal(t *testing.T) {
	gin.SetMode(gin.TestMode)
	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })

	suspended := authidentity.NewError(authidentity.ErrAgentSuspended, "agent_suspended: app 7151").ForApp(7151)
	for _, tc := range []struct {
		name      string
		err       error
		status    int
		body      string // "": the shared 503
		errorType string
		appID     uint // the App the span is recorded under
	}{
		{"suspended agent", fmt.Errorf("invalid token: %w", suspended), http.StatusForbidden, authidentity.ErrAgentSuspended, authidentity.ErrAgentSuspended, 7151},
		{"inactive App", fmt.Errorf("invalid token: %w", coresvc.ErrAppInactive), http.StatusForbidden, "app is inactive", "403", 0},
		{"check unavailable", fmt.Errorf("%w: app 7151", coresvc.ErrCredentialCheckUnavailable), http.StatusServiceUnavailable, "", "503", 0},
		{"personal key not held here", fmt.Errorf("invalid token: %w", projects.ErrPersonalKeysUnavailable.WithMessage("app 7151")), http.StatusForbidden, "personal_keys_unavailable", "403", 0},
		{"personal key, project refusal", fmt.Errorf("invalid token: %w", projects.ErrProjectArchived), projects.ErrProjectArchived.Status, "project_archived", "403", 0},
		{"unknown key", errors.New("invalid token: app 7151"), http.StatusUnauthorized, "invalid credential", "401", 0},
	} {
		for _, way := range []string{"key", "token"} {
			t.Run(tc.name+"/"+way, func(t *testing.T) {
				sink := &endpointSink{}
				agenttrace.SetSink(sink)
				pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 38, PluginName: "key-ref", RequireAuth: true}}
				router := gin.New()
				config := &RouterConfig{PluginManager: pm,
					Services: &services.ServiceContainer{Management: &tracedAppManagement{}, GatewayService: &refusingKeyGateway{err: tc.err}}}
				if way == "token" {
					config.TokenAuth = func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
						return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, IssuerSlug: "idp", Err: tc.err,
							Identity: &authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT}}
					}
				}
				router.Any("/plugins/*path", handlePluginEndpoint(config))
				req := httptest.NewRequest(http.MethodGet, "/plugins/key-ref/things", nil)
				req.Header.Set("Authorization", "Bearer some-key")
				rr := httptest.NewRecorder()
				router.ServeHTTP(rr, req)

				require.Equal(t, tc.status, rr.Code, rr.Body.String())
				assert.Nil(t, pm.got)
				assert.NotContains(t, rr.Body.String(), "7151")
				if tc.body != "" {
					assert.JSONEq(t, `{"error":"`+tc.body+`"}`, rr.Body.String())
					assert.Empty(t, rr.Header().Get("Retry-After"))
				} else {
					assert.Contains(t, rr.Body.String(), "credential_check_unavailable")
					assert.NotEmpty(t, rr.Header().Get("Retry-After"))
				}
				require.Len(t, sink.events, 1)
				ev := sink.events[0]
				assert.Equal(t, tc.errorType, ev.ErrorType)
				assert.Equal(t, tc.status, ev.HTTPStatus)
				assert.Equal(t, tc.appID, ev.Identity.AppID)
				if tc.appID == 0 {
					assert.Empty(t, ev.GatewayEvents, "not an identity refusal")
					return
				}
				require.Len(t, ev.GatewayEvents, 1)
				assert.Equal(t, tc.body, ev.GatewayEvents[0].Name)
				require.NotNil(t, ev.Identity.Context)
				assert.Equal(t, map[string]authidentity.CredentialType{"key": authidentity.CredentialAppSecret, "token": authidentity.CredentialJWT}[way],
					ev.Identity.Context.CredentialType)
			})
		}
	}
}

// A suspended agent's App that an auth plugin authenticated is refused with
// the subject the plugin named on the span.
func TestPluginEndpoint_AuthPluginRefusalNamesTheSubject(t *testing.T) {
	gin.SetMode(gin.TestMode)
	sink := &endpointSink{}
	agenttrace.SetSink(sink)
	agenttrace.SetEnabled(true)
	t.Cleanup(func() { agenttrace.SetSink(nil); agenttrace.SetEnabled(false) })
	pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 39, PluginName: "plug-ref", RequireAuth: true}}
	router := gin.New()
	router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
		PluginManager: pm,
		Services:      &services.ServiceContainer{Management: &tracedAppManagement{}},
		Agents: func() *agentregistry.Registry {
			return agentregistry.New([]*pb.AgentAppConfig{{AppId: 7161, Status: models.AgentStatusSuspended}})
		},
		PluginAuth: func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
			return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: 7161, Subject: "dana"}, nil
		},
	}))
	req := httptest.NewRequest(http.MethodGet, "/plugins/plug-ref/things", nil)
	req.Header.Set("Authorization", "Bearer opaque")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	assert.JSONEq(t, `{"error":"agent_suspended"}`, rr.Body.String())
	assert.Nil(t, pm.got)
	require.Len(t, sink.events, 1)
	ev := sink.events[0]
	assert.Equal(t, authidentity.ErrAgentSuspended, ev.ErrorType)
	assert.EqualValues(t, 7161, ev.Identity.AppID)
	require.NotNil(t, ev.Identity.Context)
	require.NotNil(t, ev.Identity.Context.Subject)
	assert.Equal(t, "dana", ev.Identity.Context.Subject.ID)
	assert.Equal(t, authidentity.VerificationDeclared, ev.Identity.Context.Subject.Verification)
}
