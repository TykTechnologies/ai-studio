package api

import (
	"context"
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testJWT = "Bearer eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ4In0.sig"

// fakeAuthenticator is a tokenAuthenticator with fixed endpoints and
// answers.
type fakeAuthenticator struct {
	endpoints   map[string]services.EndpointTokenAuthSetting
	endpointErr error
	auth        *services.TokenAuthentication
	err         error
	asked       []string
	issuersSeen []uint
	projects    []string
	// certErr is the answer to a client certificate; certs counts them.
	certErr error
	certs   int
}

func (f *fakeAuthenticator) AuthenticateCertificate(context.Context, []*x509.Certificate, services.EndpointTokenAuthSetting) (*services.TokenAuthentication, error) {
	f.certs++
	if f.certErr != nil {
		return nil, f.certErr
	}
	return &services.TokenAuthentication{AppID: 21, Result: &tokenauth.Result{SPIFFEID: "spiffe://example.org/bot"}}, nil
}

func (f *fakeAuthenticator) AuthenticateCertificateAndToken(ctx context.Context, chain []*x509.Certificate, credential string, setting services.EndpointTokenAuthSetting) (*services.TokenAuthentication, error) {
	auth, err := f.AuthenticateCertificate(ctx, chain, setting)
	if err != nil {
		return nil, err
	}
	f.asked = append(f.asked, credential)
	auth.ForUserID = 42
	return auth, nil
}

func (f *fakeAuthenticator) Endpoint(objectType string, id uint) (services.EndpointTokenAuthSetting, bool, error) {
	if f.endpointErr != nil {
		return services.EndpointTokenAuthSetting{}, false, f.endpointErr
	}
	s, ok := f.endpoints[objectType]
	return s, ok, nil
}

func (f *fakeAuthenticator) AuthenticateRequest(_ context.Context, credential string, setting services.EndpointTokenAuthSetting, project string) (*services.TokenAuthentication, error) {
	f.asked = append(f.asked, credential)
	f.projects = append(f.projects, project)
	f.issuersSeen = setting.IssuerIDs
	return f.auth, f.err
}

func TestTokenAuthHook(t *testing.T) {
	llm := proxy.AuthTarget{Kind: proxy.AuthTargetLLM, ID: 3, Slug: "gpt"}
	req := httptest.NewRequest(http.MethodPost, "/llm/rest/gpt/v1/chat/completions", nil)
	ident := &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "s", Verification: authidentity.VerificationVerified}}
	accepted := &services.TokenAuthentication{AppID: 9, Result: &tokenauth.Result{IssuerSlug: "idp", TenantID: "t", ClientID: "c", Subject: "s", Actor: "a", Identity: ident}}

	t.Run("off", func(t *testing.T) {
		f := &fakeAuthenticator{}
		assert.Equal(t, proxy.TokenAuthOff, newTokenAuthHook(f)(req, llm, testJWT).Outcome)
		assert.Empty(t, f.asked)
	})
	t.Run("accepted", func(t *testing.T) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {IssuerIDs: []uint{4}}}, auth: accepted}
		res := newTokenAuthHook(f)(req, llm, testJWT)
		assert.Equal(t, proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 9, IssuerSlug: "idp", TenantID: "t", ClientID: "c", Subject: "s", Actor: "a", Identity: ident}, res)
		assert.Equal(t, []string{testJWT}, f.asked)
		assert.Equal(t, []uint{4}, f.issuersSeen, "the endpoint's accepted issuers")
	})
	t.Run("a token acting as its user: the request's project, the user and its resolution", func(t *testing.T) {
		project := &projects.Resolution{ProjectID: 2, BudgetCode: "PROJ-B"}
		user := &services.TokenAuthentication{AppID: 12, Result: accepted.Result, UserID: 42, Project: project}
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}}, auth: user}
		r := req.Clone(req.Context())
		r.Header.Set(projects.HeaderProject, "  PROJ-B ")
		res := newTokenAuthHook(f)(r, llm, testJWT)
		assert.Equal(t, proxy.TokenAuthAccepted, res.Outcome)
		assert.EqualValues(t, 12, res.AppID)
		assert.EqualValues(t, 42, res.UserID)
		assert.Same(t, project, res.Project)
		assert.Equal(t, []string{"PROJ-B"}, f.projects)
	})
	t.Run("an agent acting for a user: the user it acts for (znqr.25)", func(t *testing.T) {
		agent := &services.TokenAuthentication{AppID: 20, Result: accepted.Result, ForUserID: 42}
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}}, auth: agent}
		res := newTokenAuthHook(f)(req, llm, testJWT)
		assert.Equal(t, proxy.TokenAuthAccepted, res.Outcome)
		assert.EqualValues(t, 20, res.AppID)
		assert.EqualValues(t, 42, res.ForUserID, "the delegation policy narrows to the user")
		assert.Zero(t, res.UserID, "not the user's own access")
	})
	t.Run("refused carries the reason and issuer", func(t *testing.T) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}},
			err: &tokenauth.RefusalError{Reason: tokenauth.ReasonExpired, IssuerSlug: "idp"}}
		res := newTokenAuthHook(f)(req, llm, testJWT)
		assert.Equal(t, proxy.TokenAuthRefused, res.Outcome)
		assert.Equal(t, tokenauth.ReasonExpired, res.Reason)
		assert.Equal(t, "idp", res.IssuerSlug)
	})
	t.Run("a bound client's refusal names the client and its App", func(t *testing.T) {
		refusal := authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "no user is linked to the subject on this gateway")
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}},
			err: &services.BoundRefusal{ClientID: "agent-cli", AppID: 20, IssuerSlug: "idp", Err: refusal,
				Identity: &authidentity.IdentityContext{Subject: &authidentity.Principal{ID: "carol"}}}}
		res := newTokenAuthHook(f)(req, llm, testJWT)
		assert.Equal(t, proxy.TokenAuthRefused, res.Outcome)
		assert.Equal(t, "agent-cli", res.ClientID)
		assert.EqualValues(t, 20, res.AppID)
		assert.Equal(t, "idp", res.IssuerSlug)
		require.NotNil(t, res.Identity)
		assert.Equal(t, "carol", res.Identity.Subject.ID)
		var ie *authidentity.Error
		require.ErrorAs(t, res.Err, &ie, "still answered with its code")
		assert.Same(t, refusal, ie)
	})
	t.Run("app keys allowed: a key goes to them, a JWT does not", func(t *testing.T) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {AllowAppKeys: true}},
			err: &tokenauth.RefusalError{Reason: tokenauth.ReasonBadSignature}}
		assert.Equal(t, proxy.TokenAuthAppKeys, newTokenAuthHook(f)(req, llm, "Bearer sk-app-key").Outcome)
		assert.Equal(t, proxy.TokenAuthAppKeys, newTokenAuthHook(f)(req, llm, "").Outcome, "a key in another header")
		assert.Equal(t, proxy.TokenAuthRefused, newTokenAuthHook(f)(req, llm, testJWT).Outcome)
	})
	t.Run("app keys not allowed: a key is refused", func(t *testing.T) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}},
			err: &tokenauth.RefusalError{Reason: tokenauth.ReasonMalformedToken}}
		assert.Equal(t, proxy.TokenAuthRefused, newTokenAuthHook(f)(req, llm, "Bearer sk-app-key").Outcome)
	})
	t.Run("unavailable", func(t *testing.T) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": {}}, err: services.ErrTokenAuthUnavailable}
		assert.Equal(t, proxy.TokenAuthUnavailable, newTokenAuthHook(f)(req, llm, testJWT).Outcome)
		f = &fakeAuthenticator{endpointErr: errors.New("database is locked")}
		assert.Equal(t, proxy.TokenAuthUnavailable, newTokenAuthHook(f)(req, llm, testJWT).Outcome, "fails closed")
	})
}

// TAS-84 znqr.65: which credential decides on a request with a client
// certificate that claims a SPIFFE ID.
func TestTokenAuthHook_ClientCertificate(t *testing.T) {
	llm := proxy.AuthTarget{Kind: proxy.AuthTargetLLM, ID: 3, Slug: "gpt"}
	const key = "Bearer sk-app-key"
	refused := &tokenauth.RefusalError{Reason: tokenauth.ReasonExpired, SPIFFE: true}
	open := services.EndpointTokenAuthSetting{}
	withKeys := services.EndpointTokenAuthSetting{AllowAppKeys: true}
	issuers := services.EndpointTokenAuthSetting{IssuerIDs: []uint{4}}
	const workload, token = 21, 9 // the App each resolves to
	for name, tc := range map[string]struct {
		setting    services.EndpointTokenAuthSetting
		credential string
		path       string
		header     string // another header with a key
		certErr    error
		want       proxy.TokenAuthOutcome
		app        uint
		user       uint // the user the workload acts for
		certs      int
	}{
		"certificate alone":                           {setting: open, want: proxy.TokenAuthAccepted, app: workload, certs: 1},
		"certificate alone, refused":                  {setting: open, certErr: refused, want: proxy.TokenAuthRefused, certs: 1},
		"certificate alone, app keys accepted":        {setting: withKeys, want: proxy.TokenAuthAccepted, app: workload, certs: 1},
		"key, app keys accepted":                      {setting: withKeys, credential: key, want: proxy.TokenAuthAppKeys},
		"key, app keys accepted, certificate fails":   {setting: withKeys, credential: key, certErr: refused, want: proxy.TokenAuthAppKeys},
		"key in x-api-key":                            {setting: withKeys, header: "x-api-key", want: proxy.TokenAuthAppKeys},
		"key in x-goog-api-key":                       {setting: withKeys, header: "x-goog-api-key", want: proxy.TokenAuthAppKeys},
		"key in the key parameter":                    {setting: withKeys, path: "?key=sk", want: proxy.TokenAuthAppKeys},
		"key in the apiKey parameter":                 {setting: withKeys, path: "?apiKey=sk", want: proxy.TokenAuthAppKeys},
		"key in the token parameter":                  {setting: withKeys, path: "?token=sk", want: proxy.TokenAuthAppKeys},
		"key, app keys not accepted":                  {setting: open, credential: key, want: proxy.TokenAuthAccepted, app: workload, certs: 1},
		"key, app keys not accepted, refused":         {setting: open, credential: key, certErr: refused, want: proxy.TokenAuthRefused, certs: 1},
		"token":                                       {setting: open, credential: testJWT, want: proxy.TokenAuthAccepted, app: workload, user: 42, certs: 1},
		"token, app keys accepted":                    {setting: withKeys, credential: testJWT, want: proxy.TokenAuthAccepted, app: workload, user: 42, certs: 1},
		"token, certificate fails":                    {setting: open, credential: testJWT, certErr: refused, want: proxy.TokenAuthRefused, certs: 1},
		"token, app keys accepted, certificate fails": {setting: withKeys, credential: testJWT, certErr: refused, want: proxy.TokenAuthRefused, certs: 1},
		"token, named issuers":                        {setting: issuers, credential: testJWT, certErr: refused, want: proxy.TokenAuthAccepted, app: token},
	} {
		t.Run(name, func(t *testing.T) {
			f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": tc.setting}, certErr: tc.certErr,
				auth: &services.TokenAuthentication{AppID: token, Result: &tokenauth.Result{}}}
			req := httptest.NewRequest(http.MethodPost, "/llm/rest/gpt/v1/chat/completions"+tc.path, nil)
			if tc.credential != "" {
				req.Header.Set("Authorization", tc.credential)
			}
			if tc.header != "" {
				req.Header.Set(tc.header, "sk")
			}
			req = req.WithContext(services.WithClientCertificate(req.Context(), []*x509.Certificate{{URIs: []*url.URL{{Scheme: "spiffe", Host: "example.org", Path: "/bot"}}}}))
			res := newTokenAuthHook(f)(req, llm, tc.credential)
			assert.Equal(t, tc.want, res.Outcome)
			assert.Equal(t, tc.app, res.AppID)
			assert.Equal(t, tc.user, res.ForUserID)
			assert.Equal(t, tc.certs, f.certs, "certificates checked")
			if tc.want == proxy.TokenAuthRefused {
				assert.Equal(t, tokenauth.ReasonExpired, res.Reason)
				assert.Empty(t, f.asked, "the token is not looked at")
			}
		})
	}

	// One that cannot be read is refused where a failing one is.
	for credential, want := range map[string]proxy.TokenAuthOutcome{"": proxy.TokenAuthRefused, testJWT: proxy.TokenAuthRefused, key: proxy.TokenAuthAppKeys} {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": withKeys}, auth: &services.TokenAuthentication{AppID: token, Result: &tokenauth.Result{}}}
		req := httptest.NewRequest(http.MethodPost, "/llm/rest/gpt/v1/chat/completions", nil)
		if credential != "" {
			req.Header.Set("Authorization", credential)
		}
		req = req.WithContext(services.WithUnreadableClientCertificate(req.Context(), errors.New("no certificate")))
		res := newTokenAuthHook(f)(req, llm, credential)
		assert.Equal(t, want, res.Outcome, credential)
		if want == proxy.TokenAuthRefused {
			assert.Equal(t, tokenauth.ReasonMalformedToken, res.Reason)
		}
		assert.Zero(t, f.certs)
		assert.Empty(t, f.asked)
	}

	// A certificate that claims no SPIFFE ID counts as none.
	f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{"llm": withKeys}}
	req := httptest.NewRequest(http.MethodPost, "/llm/rest/gpt/v1/chat/completions", nil)
	req = req.WithContext(services.WithClientCertificate(req.Context(), []*x509.Certificate{{DNSNames: []string{"laptop"}, URIs: []*url.URL{{Scheme: "https", Host: "example.org"}}}}))
	assert.Equal(t, proxy.TokenAuthAppKeys, newTokenAuthHook(f)(req, llm, "").Outcome)
	assert.Zero(t, f.certs)
}

// A custom endpoint whose plugin has token auth on: the token decides
// before auth plugins and app tokens; the App must be active; a refusal is
// a 401 with no detail.
func TestPluginEndpoint_TokenAuth(t *testing.T) {
	gin.SetMode(gin.TestMode)
	endpointAppCache.set(7101, &pb.App{Id: 7101, Name: "active", IsActive: true})
	endpointAppCache.set(7102, &pb.App{Id: 7102, Name: "inactive", IsActive: false})

	tokenAuth := func(_ *http.Request, target proxy.AuthTarget, authorization string) proxy.TokenAuthResult {
		if target.Kind != proxy.AuthTargetPlugin || target.ID != 34 {
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthOff}
		}
		switch authorization {
		case "Bearer token-active":
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7101, IssuerSlug: "idp", ClientID: "c", Subject: "alice", Actor: "bot"}
		case "Bearer token-inactive":
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7102, IssuerSlug: "idp"}
		case "Bearer token-inactive-no-slug":
			// An issuer with no slug: still a token, so still its App check.
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7102}
		case "Bearer down":
			return proxy.TokenAuthResult{Outcome: proxy.TokenAuthUnavailable}
		}
		return proxy.TokenAuthResult{Outcome: proxy.TokenAuthRefused, Reason: tokenauth.ReasonUnknownIssuer}
	}
	pluginCalls := 0
	pluginAuth := func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
		pluginCalls++
		return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: 7101}, nil
	}

	serve := func(pm *endpointPluginManager, authorization string) *httptest.ResponseRecorder {
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, PluginAuth: pluginAuth, TokenAuth: tokenAuth}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
		if authorization != "" {
			req.Header.Set("Authorization", authorization)
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr
	}
	newPM := func() *endpointPluginManager {
		return &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 34, PluginName: "tok-ep", RequireAuth: true}}
	}

	t.Run("accepted", func(t *testing.T) {
		pm := newPM()
		rr := serve(pm, "Bearer token-active")
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NotNil(t, pm.got)
		assert.EqualValues(t, 7101, pm.got.App.Id)
		assert.Equal(t, "alice", pm.got.Subject)
		assert.Equal(t, map[string]string{"auth_actor": "bot", proxy.ClaimTokenIssuer: "idp", proxy.ClaimTokenClientID: "c"}, pm.got.Claims)
		assert.Zero(t, pluginCalls, "auth plugins are not asked")
	})
	for name, authorization := range map[string]string{"refused": "Bearer nope", "missing": "", "inactive app": "Bearer token-inactive", "inactive app, issuer with no slug": "Bearer token-inactive-no-slug"} {
		t.Run(name, func(t *testing.T) {
			pm := newPM()
			rr := serve(pm, authorization)
			require.Equal(t, http.StatusUnauthorized, rr.Code, rr.Body.String())
			assert.JSONEq(t, `{"error":"invalid credential"}`, rr.Body.String())
			assert.Nil(t, pm.got)
		})
	}
	t.Run("unavailable", func(t *testing.T) {
		pm := newPM()
		rr := serve(pm, "Bearer down")
		require.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
		assert.Nil(t, pm.got)
	})
	assert.Zero(t, pluginCalls)
}

// Through the Microgateway's own token-auth hook: on a custom endpoint, an
// agent's token acting for a user (TAS-84 znqr.25) is refused with 403
// subject_not_entitled, since the user's entitlements name no plugin
// endpoints, and the plugin is not called; never served as the agent App's
// own access. A user's own token is served as its member App, and the
// agent's own token as the agent.
func TestPluginEndpoint_TokenAuthDelegation(t *testing.T) {
	gin.SetMode(gin.TestMode)
	endpointAppCache.set(7121, &pb.App{Id: 7121, Name: "agent", IsActive: true})
	endpointAppCache.set(7122, &pb.App{Id: 7122, Name: "member", IsActive: true})
	result := &tokenauth.Result{IssuerSlug: "idp", ClientID: "agent-cli", Subject: "alice"}
	serve := func(auth *services.TokenAuthentication) (*httptest.ResponseRecorder, *endpointPluginManager) {
		f := &fakeAuthenticator{endpoints: map[string]services.EndpointTokenAuthSetting{proxy.AuthTargetPlugin: {}}, auth: auth}
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 35, PluginName: "tok-ep", RequireAuth: true}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{PluginManager: pm, TokenAuth: newTokenAuthHook(f)}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
		req.Header.Set("Authorization", "Bearer "+testJWT)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}

	rr, pm := serve(&services.TokenAuthentication{AppID: 7121, Result: result, ForUserID: 42})
	require.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	assert.JSONEq(t, `{"error":"subject_not_entitled"}`, rr.Body.String())
	assert.Nil(t, pm.got, "the plugin is not called")

	// A user's own token (R12) is narrowed to the user's entitlements
	// everywhere else, so it is refused here too.
	rr, pm = serve(&services.TokenAuthentication{AppID: 7122, Result: result, UserID: 42})
	require.Equal(t, http.StatusForbidden, rr.Code, "a user's own token: %s", rr.Body.String())
	assert.JSONEq(t, `{"error":"subject_not_entitled"}`, rr.Body.String())
	assert.Nil(t, pm.got, "the plugin is not called")

	rr, pm = serve(&services.TokenAuthentication{AppID: 7121, Result: result})
	require.Equal(t, http.StatusOK, rr.Code, "the agent's own token: %s", rr.Body.String())
	require.NotNil(t, pm.got)
	assert.EqualValues(t, 7121, pm.got.App.Id)
}

// failingAppManagement answers GetApp with err.
type failingAppManagement struct {
	services.ManagementServiceInterface
	err error
}

func (m *failingAppManagement) GetApp(uint) (*database.App, error) { return nil, m.err }

// A custom endpoint whose token authenticated, but whose App could not be
// read: a 503, not a refusal; an App that does not exist is a 401.
func TestPluginEndpoint_TokenAuthAppUnreadable(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tokenAuth := func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
		return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: 7111, IssuerSlug: "idp"}
	}
	// An App that does not exist, as the edge's ManagementService answers
	// for it (the real error shape, on an empty edge database).
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	edgeManagement := services.NewManagementService(db, database.NewRepository(db), nil)

	for name, tc := range map[string]struct {
		management services.ManagementServiceInterface
		want       int
	}{
		"database failure": {&failingAppManagement{err: errors.New("database is locked")}, http.StatusServiceUnavailable},
		"no such App":      {edgeManagement, http.StatusUnauthorized},
	} {
		t.Run(name, func(t *testing.T) {
			pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 34, PluginName: "tok-ep", RequireAuth: true}}
			router := gin.New()
			router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
				PluginManager: pm, TokenAuth: tokenAuth,
				Services: &services.ServiceContainer{Management: tc.management},
			}))
			req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
			req.Header.Set("Authorization", "Bearer token")
			rr := httptest.NewRecorder()
			router.ServeHTTP(rr, req)
			require.Equal(t, tc.want, rr.Code, rr.Body.String())
			assert.NotContains(t, rr.Body.String(), "locked", "no detail")
			assert.Nil(t, pm.got)
		})
	}
}
