package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	wagIssuerURL = "https://platform.example.com"
	wagSubject   = "agent-7"
	wagTenant    = "org-1"
)

// wagJWT looks like a WAG: the fake validator reads nothing of it, so only its
// header counts.
var wagJWT = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","typ":"oauth-wag+jwt"}`)) + ".c2VjcmV0LWNsYWltcw.c2lnbmF0dXJl"

// fakeWAG stands in for the Enterprise token auth service. provision nil
// answers from the stored binding, as ProvisionClient does for a bound client.
// validate runs during a validation that succeeds.
type fakeWAG struct {
	tokenauth.Service
	db        *gorm.DB
	grant     ta.WAGResult
	err       error
	validate  func()
	provision func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error)

	mu        sync.Mutex
	validated int
	audiences []string
	asked     []tokenauth.ProvisionRequest
}

func (f *fakeWAG) ValidateWAG(_ context.Context, assertion string, audiences []string) (*ta.WAGResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.validated++
	f.audiences = audiences
	if f.err != nil {
		return nil, f.err
	}
	if f.validate != nil {
		f.validate()
	}
	g := f.grant
	return &g, nil
}

func (f *fakeWAG) ProvisionClient(_ context.Context, req tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, req)
	if f.provision != nil {
		return f.provision(req)
	}
	b, err := models.FindAppBinding(f.db, models.AppBindingTokenClient, req.IssuerID, req.TenantID, req.ClientID)
	if err != nil {
		return nil, err
	}
	if b.ApprovalStatus == models.TokenBindingPending {
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: b.AppID}, nil
	}
	return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: b.AppID}, nil
}

// wagTrail is an audit trail for concurrent requests.
type wagTrail struct {
	audit.Service
	mu   sync.Mutex
	recs []models.AuditRecord
}

func (s *wagTrail) Record(_ context.Context, r *models.AuditRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.recs = append(s.recs, *r)
	return nil
}

func (s *wagTrail) actions() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []string{}
	for _, r := range s.recs {
		out = append(out, r.Action)
	}
	return out
}

// wagFixture is Studio with an issuer that accepts WAGs and its approved agent.
type wagFixture struct {
	db     *gorm.DB
	api    *API
	issuer *models.TokenIssuer
	owner  *models.User
	agent  *models.App
	fake   *fakeWAG
	trail  *wagTrail
}

func newWAGFixture(t *testing.T, db *gorm.DB) *wagFixture {
	t.Helper()
	old := config.Get("")
	conf := *old
	conf.AuthServerURL, conf.ProxyURL, conf.AgentGateway = "https://studio.example.com", "https://gateway.example.com", "https://agents.example.com/ai"
	config.Set(&conf)
	t.Cleanup(func() { config.Set(old) })

	f := &wagFixture{db: db, api: newExternalIDTestAPI(t, db), trail: &wagTrail{}}
	f.api.service.SetAuditService(f.trail)
	f.owner = &models.User{Email: "system-wag@example.com", Name: "System", EmailVerified: true}
	require.NoError(t, db.Create(f.owner).Error)
	f.issuer = &models.TokenIssuer{Name: "Platform", Slug: "platform", IssuerURL: wagIssuerURL, Audience: "api://ai",
		Enabled: true, AcceptWAG: true, WAGTokenTTLSeconds: 900}
	require.NoError(t, db.Create(f.issuer).Error)
	key, err := models.NewCredential()
	require.NoError(t, err)
	require.NoError(t, db.Create(key).Error)
	f.agent = &models.App{Name: "Agent 7", UserID: f.owner.ID, CredentialID: key.ID, IsActive: true, Kind: models.AppKindAgent}
	require.NoError(t, db.Create(f.agent).Error)
	f.fake = &fakeWAG{db: db, grant: ta.WAGResult{IssuerID: f.issuer.ID, IssuerSlug: f.issuer.Slug, Issuer: wagIssuerURL,
		TenantID: wagTenant, Subject: wagSubject, Permissions: []string{"llm.call"}, JTI: "jti-1",
		ExpiresAt: time.Now().Add(5 * time.Minute), Nickname: "Lucky"}}
	f.api.tokenAuth = f.fake
	return f
}

func (f *wagFixture) bind(t *testing.T, status string) {
	t.Helper()
	require.NoError(t, f.db.Create(&models.AppTokenBinding{AppID: f.agent.ID, Kind: models.AppBindingTokenClient,
		IssuerID: f.issuer.ID, TenantID: wagTenant, ClientID: wagSubject, ApprovalStatus: status, Origin: models.TokenBindingOriginWAG}).Error)
}

func approvedWAGFixture(t *testing.T) *wagFixture {
	f := newWAGFixture(t, apitest.SetupTestDB(t))
	f.bind(t, models.TokenBindingApproved)
	return f
}

func (f *wagFixture) post(path string, form url.Values) (int, map[string]any, string) {
	w := performOAuthRequest(f.api.router, http.MethodPost, path, form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	var body map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return w.Code, body, w.Body.String()
}

func wagForm(extra ...string) url.Values {
	form := url.Values{"grant_type": {ta.JWTBearerGrantType}, "assertion": {wagJWT}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Add(extra[i], extra[i+1])
	}
	return form
}

func (f *wagFixture) count(t *testing.T, model any) int64 {
	t.Helper()
	var n int64
	require.NoError(t, f.db.Unscoped().Model(model).Count(&n).Error)
	return n
}

// wagClients counts the internal clients; Enterprise also seeds sign-in ones.
func (f *wagFixture) wagClients(t *testing.T) int64 {
	t.Helper()
	var n int64
	require.NoError(t, f.db.Unscoped().Model(&models.OAuthClient{}).Where("client_id LIKE ?", models.WAGClientIDPrefix+"%").Count(&n).Error)
	return n
}

func (f *wagFixture) refused(t *testing.T, form url.Values, status int, code, description string) {
	t.Helper()
	before := f.count(t, &models.AccessToken{})
	got, body, raw := f.post("/oauth/token", form)
	assert.Equal(t, status, got, raw)
	assert.Equal(t, code, body["error"], raw)
	assert.Equal(t, description, body["error_description"], raw)
	assert.Equal(t, before, f.count(t, &models.AccessToken{}), "no token is issued")
}

// An approved agent gets a token for LLM routes that names it, its binding and
// its issuer's client, for the issuer's lifetime.
func TestHandleOAuthToken_WAG(t *testing.T) {
	f := approvedWAGFixture(t)
	f.fake.grant.ExpiresAt = time.Now().Add(time.Minute) // the token outlives the grant

	status, body, raw := f.post("/oauth/token", wagForm("scope", "llm", "resource", "https://gateway.example.com/llm/", "resource", "https://agents.example.com/ai/x"))
	require.Equal(t, http.StatusOK, status, raw)
	value, _ := body["access_token"].(string)
	assert.True(t, strings.HasPrefix(value, services.AccessTokenPrefix), raw)
	delete(body, "access_token")
	assert.Equal(t, map[string]any{"token_type": "Bearer", "expires_in": float64(900), "scope": "llm"}, body, "and no refresh token")
	assert.Zero(t, f.count(t, &models.RefreshToken{}))

	tok, err := services.NewAccessTokenService(f.db).GetValidAccessTokenByToken(value)
	require.NoError(t, err)
	assert.Equal(t, models.AccessTokenGrantWAG, tok.Grant)
	assert.Equal(t, "llm", tok.Scope)
	assert.Equal(t, f.owner.ID, tok.UserID)
	require.NotNil(t, tok.AppID)
	assert.Equal(t, f.agent.ID, *tok.AppID)
	assert.WithinDuration(t, time.Now().Add(900*time.Second), tok.ExpiresAt, 30*time.Second)

	// Switching WAG off revokes by client id, so all three must name the
	// same issuer, and actor and binding the same agent.
	assert.Equal(t, fmt.Sprintf("wag-issuer-%d", f.issuer.ID), tok.ClientID)
	var id models.AccessTokenIdentity
	require.NoError(t, json.Unmarshal([]byte(tok.Identity), &id))
	assert.Nil(t, id.Subject, "no user is involved")
	assert.Equal(t, &authidentity.Principal{Issuer: f.issuer.IssuerURL, ID: wagSubject, Verification: authidentity.VerificationVerified}, id.Actor)
	binding, err := tok.WAGBinding()
	require.NoError(t, err)
	assert.Equal(t, &models.AccessTokenBinding{IssuerID: f.issuer.ID, TenantID: wagTenant, ClientID: id.Actor.ID}, binding)

	require.Len(t, f.fake.asked, 1)
	assert.Equal(t, tokenauth.ProvisionRequest{IssuerID: f.issuer.ID, TenantID: wagTenant, ClientID: wagSubject,
		Permissions: []string{"llm.call"}, Origin: models.TokenBindingOriginWAG, DisplayName: "Lucky"}, f.fake.asked[0])

	require.NoError(t, f.api.service.RevokeOAuthClientTokens(services.WAGClientID(f.issuer.ID)))
	assert.Zero(t, f.count(t, &models.AccessToken{}), "switching WAG off ends the token")
}

// Every refusal in the answer table of the design.
func TestHandleOAuthToken_WAGRefusals(t *testing.T) {
	const (
		notValid      = "The assertion is not valid for this server."
		notRegistered = "The agent is not registered. Ask an AI Studio administrator."
		notActive     = "The agent's App is not active."
		onlyLLM       = "Only the llm scope is issued for this grant."
		notServed     = "The resource is not served by this server."
		unsupported   = "grant_type must be 'authorization_code' or 'refresh_token'"
	)
	refusedAs := func(code tokenauth.ProvisionCode) func(*testing.T, *wagFixture) {
		return func(_ *testing.T, f *wagFixture) {
			f.fake.provision = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
				return &tokenauth.ProvisionResult{Code: code, AppID: f.agent.ID, Reason: "secret detail"}, nil
			}
		}
	}
	update := func(model func(*wagFixture) any, column string, value any) func(*testing.T, *wagFixture) {
		return func(t *testing.T, f *wagFixture) {
			require.NoError(t, f.db.Model(model(f)).UpdateColumn(column, value).Error)
		}
	}
	agent := func(f *wagFixture) any { return f.agent }
	issuer := func(f *wagFixture) any { return f.issuer }
	both := func(a, b func(*testing.T, *wagFixture)) func(*testing.T, *wagFixture) {
		return func(t *testing.T, f *wagFixture) { a(t, f); b(t, f) }
	}
	failing := func(err error) func(*testing.T, *wagFixture) {
		return func(_ *testing.T, f *wagFixture) { f.fake.err = err }
	}

	for name, tc := range map[string]struct {
		setup             func(*testing.T, *wagFixture)
		form              url.Values
		status            int
		code, description string
	}{
		"Community Edition":            {setup: func(_ *testing.T, f *wagFixture) { f.api.tokenAuth = nil }, status: 400, code: "unsupported_grant_type", description: unsupported},
		"no issuer accepts WAG":        {setup: update(issuer, "accept_wag", false), status: 400, code: "unsupported_grant_type", description: unsupported},
		"the issuer is disabled":       {setup: update(issuer, "enabled", false), status: 400, code: "unsupported_grant_type", description: unsupported},
		"repeated assertion":           {form: wagForm("assertion", wagJWT), status: 400, code: "invalid_request", description: "The assertion parameter must be sent once."},
		"a WAG after an ID-JAG":        {form: url.Values{"grant_type": {ta.JWTBearerGrantType}, "assertion": {"an.id-jag.jwt", wagJWT}}, status: 400, code: "invalid_request", description: "The assertion parameter must be sent once."},
		"untrusted grant":              {setup: failing(&ta.RefusalError{Reason: ta.ReasonUnknownIssuer, Err: errors.New("secret detail")}), status: 400, code: "invalid_grant", description: notValid},
		"keys cannot be fetched":       {setup: failing(&ta.RefusalError{Reason: ta.ReasonJWKSUnavailable, Err: services.ErrCredentialCheckUnavailable}), status: 503, code: "temporarily_unavailable", description: "The assertion could not be checked; try again."},
		"the check fails":              {setup: failing(errors.New("secret detail")), status: 503, code: "temporarily_unavailable", description: "The assertion could not be checked; try again."},
		"no template, or off":          {setup: refusedAs(tokenauth.ProvisionCodeOther), status: 400, code: "invalid_grant", description: notRegistered},
		"rejected":                     {setup: refusedAs(tokenauth.ProvisionCodeRejected), status: 400, code: "invalid_grant", description: notRegistered},
		"bound to an ordinary App":     {setup: refusedAs(tokenauth.ProvisionCodeNotAgent), status: 400, code: "invalid_grant", description: notRegistered},
		"too many waiting":             {setup: refusedAs(tokenauth.ProvisionCodeLimitReached), status: 400, code: "invalid_grant", description: "Too many agents of this issuer await approval."},
		"suspended":                    {setup: both(update(agent, "agent_status", models.AgentStatusSuspended), refusedAs(tokenauth.ProvisionCodeAppInactive)), status: 403, code: "agent_suspended", description: "The client's Agent is suspended or revoked."},
		"revoked":                      {setup: both(update(agent, "agent_status", models.AgentStatusRevoked), refusedAs(tokenauth.ProvisionCodeAppInactive)), status: 403, code: "agent_suspended", description: "The client's Agent is suspended or revoked."},
		"suspended since":              {setup: update(agent, "agent_status", models.AgentStatusSuspended), status: 403, code: "agent_suspended", description: "The client's Agent is suspended or revoked."},
		"App inactive":                 {setup: both(update(agent, "is_active", false), refusedAs(tokenauth.ProvisionCodeAppInactive)), status: 400, code: "invalid_grant", description: notActive},
		"App without an active key":    {setup: refusedAs(tokenauth.ProvisionCodeAppInactive), status: 400, code: "invalid_grant", description: notActive},
		"App inactive since":           {setup: update(agent, "is_active", false), status: 400, code: "invalid_grant", description: notActive},
		"App deleted":                  {setup: func(t *testing.T, f *wagFixture) { require.NoError(t, f.db.Delete(&models.App{}, f.agent.ID).Error) }, status: 400, code: "invalid_grant", description: notActive},
		"App owner disabled":           {setup: update(func(f *wagFixture) any { return f.owner }, "disabled", true), status: 400, code: "invalid_grant", description: notActive},
		"App no Agent since":           {setup: update(agent, "kind", models.AppKindApp), status: 400, code: "invalid_grant", description: notRegistered},
		"another scope":                {form: wagForm("scope", "mcp"), status: 400, code: "invalid_scope", description: onlyLLM},
		"llm and another scope":        {form: wagForm("scope", "llm mcp"), status: 400, code: "invalid_scope", description: onlyLLM},
		"another scope in a second":    {form: wagForm("scope", "llm", "scope", "mcp"), status: 400, code: "invalid_scope", description: onlyLLM},
		"the grant's scope has no llm": {setup: func(_ *testing.T, f *wagFixture) { f.fake.grant.Scope = "mcp" }, status: 400, code: "invalid_scope", description: onlyLLM},
		"resource elsewhere":           {form: wagForm("resource", "https://other.example.com/"), status: 400, code: "invalid_target", description: notServed},
		"one of two resources":         {form: wagForm("resource", "https://gateway.example.com", "resource", "https://agents.example.com/other"), status: 400, code: "invalid_target", description: notServed},
		"empty resource":               {form: wagForm("resource", ""), status: 400, code: "invalid_target", description: notServed},
	} {
		t.Run(name, func(t *testing.T) {
			f := approvedWAGFixture(t)
			if tc.setup != nil {
				tc.setup(t, f)
			}
			if tc.form == nil {
				tc.form = wagForm()
			}
			f.refused(t, tc.form, tc.status, tc.code, tc.description)
			assert.Zero(t, f.wagClients(t), "no internal client is created")
			assert.NotContains(t, f.trail.actions(), "WAG Token Issued")
		})
	}

	t.Run("no assertion", func(t *testing.T) {
		// Nothing says it is a WAG, so it is answered as an ID-JAG.
		f := newIDJAGAPIFixture(t)
		status, oe, body := f.token(url.Values{"grant_type": {ta.JWTBearerGrantType}}, nil)
		assert.Equal(t, http.StatusBadRequest, status, body)
		assert.Equal(t, "invalid_request", oe.Error)
		assert.Contains(t, oe.ErrorDescription, "assertion")
	})
	t.Run("the binding changed since", func(t *testing.T) {
		f := newWAGFixture(t, apitest.SetupTestDB(t))
		appID := f.agent.ID
		f.fake.provision = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
			return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionReady, AppID: appID}, nil
		}
		f.refused(t, wagForm(), 400, "invalid_grant", notRegistered) // gone
		f.bind(t, models.TokenBindingPending)
		f.refused(t, wagForm(), 400, "invalid_grant", notRegistered)
		require.NoError(t, f.db.Model(&models.AppTokenBinding{}).Where("app_id = ?", f.agent.ID).Update("approval_status", models.TokenBindingApproved).Error)
		other := &models.App{Name: "Other", UserID: f.owner.ID, IsActive: true, Kind: models.AppKindAgent}
		require.NoError(t, f.db.Create(other).Error)
		appID = other.ID
		f.refused(t, wagForm(), 400, "invalid_grant", notRegistered) // leads elsewhere
	})
	t.Run("waiting since before its first grant", func(t *testing.T) {
		f := newWAGFixture(t, apitest.SetupTestDB(t))
		f.bind(t, models.TokenBindingPending)
		f.refused(t, wagForm(), 400, "invalid_grant", "The agent awaits approval by an AI Studio administrator.")
		assert.Empty(t, f.trail.actions(), "the grant did not register it")
	})
	t.Run("on a sign-in client's endpoint", func(t *testing.T) {
		withDeviceGrant(t, true)
		f := approvedWAGFixture(t)
		require.NoError(t, f.db.Where("agent_type = ?", "claude_code").FirstOrCreate(&models.OAuthClient{
			ClientID: "sign-in-claude", ClientName: "Claude Code", AgentType: "claude_code"}).Error)
		status, body, raw := f.post(signInPath("claude_code", "/oauth/token"), wagForm())
		assert.Equal(t, http.StatusBadRequest, status, raw)
		assert.Equal(t, "unsupported_grant_type", body["error"], raw)
		assert.Zero(t, f.fake.validated)
	})
}

// A grant refused while its agent waits is not used up: the same one works
// once the agent is approved.
func TestHandleOAuthToken_WAGPending(t *testing.T) {
	f := newWAGFixture(t, apitest.SetupTestDB(t))
	f.fake.provision = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		if f.count(t, &models.AppTokenBinding{}) == 0 {
			f.bind(t, models.TokenBindingPending)
		}
		return &tokenauth.ProvisionResult{Status: tokenauth.ProvisionPending, AppID: f.agent.ID}, nil
	}
	for range 3 {
		f.refused(t, wagForm(), 400, "invalid_grant", "The agent awaits approval by an AI Studio administrator.")
	}
	assert.Equal(t, []string{"WAG Agent Registered"}, f.trail.actions(), "recorded once")

	f.fake.provision = nil
	require.NoError(t, f.db.Model(&models.AppTokenBinding{}).Where("app_id = ?", f.agent.ID).Update("approval_status", models.TokenBindingApproved).Error)
	status, _, raw := f.post("/oauth/token", wagForm())
	assert.Equal(t, http.StatusOK, status, raw)
}

// A grant gives one token, presented twice or many times at once. CI picks the
// test for its PostgreSQL run by its name (scripts/ci-postgres-tests.sh).
func TestTokenAuth_WAGReplay_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		f := newWAGFixture(t, db)
		f.bind(t, models.TokenBindingApproved)

		const n = 8
		pgtest.WarmPool(t, db, n)
		codes, bodies := make([]int, n), make([]map[string]any, n)
		pgtest.Concurrently(n, func(i int) error {
			codes[i], bodies[i], _ = f.post("/oauth/token", wagForm())
			return nil
		})
		issued := 0
		for i := range n {
			if codes[i] == http.StatusOK {
				issued++
				continue
			}
			assert.Equal(t, http.StatusBadRequest, codes[i], bodies[i])
			assert.Equal(t, "invalid_grant", bodies[i]["error"])
			assert.Equal(t, "The assertion was already used.", bodies[i]["error_description"])
		}
		assert.Equal(t, 1, issued)
		assert.Equal(t, int64(1), f.count(t, &models.AccessToken{}))
		assert.Equal(t, int64(1), f.wagClients(t), "one internal client")

		f.refused(t, wagForm(), 400, "invalid_grant", "The assertion was already used.")
		actions := f.trail.actions()
		slices.Sort(actions)
		assert.Equal(t, []string{"WAG Reused", "WAG Token Issued"}, actions, "the reuse is recorded once")

		f.fake.grant.JTI = "jti-2"
		status, _, raw := f.post("/oauth/token", wagForm())
		assert.Equal(t, http.StatusOK, status, raw)
	})
}

// WAG switched off, or the issuer disabled, while a grant is being redeemed:
// no token is left that the switch did not end, and none is returned.
func TestHandleOAuthToken_WAGSwitchedOffMeanwhile(t *testing.T) {
	const notValid = "The assertion is not valid for this server."
	for _, column := range []string{"accept_wag", "enabled"} {
		t.Run(column+" before the token is written", func(t *testing.T) {
			f := approvedWAGFixture(t)
			f.fake.validate = func() {
				require.NoError(t, f.db.Model(f.issuer).UpdateColumn(column, false).Error)
			}
			f.refused(t, wagForm(), 400, "invalid_grant", notValid)
			assert.Zero(t, f.count(t, &models.OAuthClientAssertionJTI{}), "the grant is not used up")
			assert.Empty(t, f.trail.actions())
		})
		t.Run(column+" once it is written", func(t *testing.T) {
			f := approvedWAGFixture(t)
			revoked := revokedTokens(t, f)
			written := afterTokenWritten(t, f, func(tx *gorm.DB) error {
				return tx.Model(&models.TokenIssuer{}).Where("id = ?", f.issuer.ID).UpdateColumn(column, false).Error
			})
			f.refused(t, wagForm(), 400, "invalid_grant", notValid)
			assert.Equal(t, 1, *written)
			assert.Empty(t, f.trail.actions(), "not recorded as issued")
			select {
			case hashes := <-revoked:
				assert.Len(t, hashes, 1, "the edges are told")
			case <-time.After(5 * time.Second):
				t.Fatal("no oauth.tokens.revoked event for the edges")
			}
		})
	}
	t.Run("the issuer cannot be read once it is written", func(t *testing.T) {
		f := approvedWAGFixture(t)
		written := afterTokenWritten(t, f, func(tx *gorm.DB) error {
			return tx.Where("id = ?", f.issuer.ID).Delete(&models.TokenIssuer{}).Error
		})
		f.refused(t, wagForm(), 500, "server_error", "Failed to process the assertion.")
		assert.Equal(t, 1, *written)
	})
}

// afterTokenWritten runs change right after an access token is written, and
// counts the tokens written.
func afterTokenWritten(t *testing.T, f *wagFixture, change func(*gorm.DB) error) *int {
	t.Helper()
	n := new(int)
	require.NoError(t, f.db.Callback().Create().After("gorm:create").Register("test:token_written", func(tx *gorm.DB) {
		if tx.Statement.Table != "access_tokens" {
			return
		}
		*n++
		_ = tx.AddError(change(tx.Session(&gorm.Session{NewDB: true})))
	}))
	return n
}

// revokedTokens receives the hashes of the tokens the edges are told to drop.
func revokedTokens(t *testing.T, f *wagFixture) <-chan []string {
	t.Helper()
	bus := eventbridge.NewBus()
	f.api.service.EventBus = bus
	out := make(chan []string, 4)
	bus.Subscribe(eventbridge.OAuthTokensRevokedTopic, func(ev eventbridge.Event) {
		r, err := eventbridge.ParseOAuthTokensRevoked(ev.Payload)
		if assert.NoError(t, err) {
			out <- r.Hashes
		}
	})
	return out
}

// The audit records name the agent and never hold the grant or the token; a
// grant that did not verify leaves none.
func TestHandleOAuthToken_WAGAudit(t *testing.T) {
	f := approvedWAGFixture(t)
	_, body, _ := f.post("/oauth/token", wagForm())
	value, _ := body["access_token"].(string)
	require.NotEmpty(t, value)
	f.post("/oauth/token", wagForm())
	f.fake.provision = func(tokenauth.ProvisionRequest) (*tokenauth.ProvisionResult, error) {
		return &tokenauth.ProvisionResult{Code: tokenauth.ProvisionCodeLimitReached}, nil
	}
	f.post("/oauth/token", wagForm())

	require.Equal(t, []string{"WAG Token Issued", "WAG Reused", "WAG Waiting Limit Reached"}, f.trail.actions())
	for i, rec := range f.trail.recs {
		var d map[string]any
		require.NoError(t, json.Unmarshal([]byte(rec.Diff), &d))
		app := float64(f.agent.ID)
		if i == 2 {
			app = 0
		}
		assert.Equal(t, map[string]any{"issuer_id": float64(f.issuer.ID), "issuer": "platform", "iss": wagIssuerURL, "tenant": wagTenant,
			"sub": wagSubject, "app_id": app, "jti": "jti-1", "address": testRemoteAddr}, d)
		assert.Equal(t, testRemoteAddr, rec.IP)
		all, err := json.Marshal(rec)
		require.NoError(t, err)
		for _, secret := range []string{wagJWT, "c2lnbmF0dXJl", value, models.HashOAuthSecret(value)} {
			assert.NotContains(t, string(all), secret)
		}
	}

	// The limit is recorded once for each issuer, whichever agent asks.
	f.trail.recs = nil
	f.fake.grant.Subject, f.fake.grant.JTI = "agent-8", "jti-8"
	f.refused(t, wagForm(), 400, "invalid_grant", "Too many agents of this issuer await approval.")
	assert.Empty(t, f.trail.actions())
	f.fake.grant.IssuerID++
	f.refused(t, wagForm(), 400, "invalid_grant", "Too many agents of this issuer await approval.")
	assert.Equal(t, []string{"WAG Waiting Limit Reached"}, f.trail.actions(), "another issuer has its own record")

	f.trail.recs = nil
	before := f.count(t, &models.OAuthClientAssertionJTI{})
	f.fake.err = &ta.RefusalError{Reason: ta.ReasonBadSignature, Err: errors.New("bad signature")}
	f.post("/oauth/token", wagForm())
	assert.Empty(t, f.trail.actions())
	assert.Equal(t, before, f.count(t, &models.OAuthClientAssertionJTI{}))
}

// The internal client of an issuer is of no use to anybody who knows its id.
func TestWAGClientIsUnusable(t *testing.T) {
	f := approvedWAGFixture(t)
	status, _, raw := f.post("/oauth/token", wagForm())
	require.Equal(t, http.StatusOK, status, raw)
	id := services.WAGClientID(f.issuer.ID)
	withDeviceGrant(t, true)

	for name, form := range map[string]url.Values{
		"authorization_code": {"grant_type": {"authorization_code"}, "code": {"x"}, "redirect_uri": {"https://x.example.com"}, "code_verifier": {testPKCEVerifier}},
		"refresh_token":      {"grant_type": {"refresh_token"}, "refresh_token": {"x"}},
		"device_code":        {"grant_type": {services.DeviceCodeGrantType}, "device_code": {"x"}},
		"its own grant type": {"grant_type": {services.WAGClientGrantType}},
	} {
		form.Set("client_id", id)
		status, body, raw := f.post("/oauth/token", form)
		assert.Equal(t, http.StatusBadRequest, status, raw)
		assert.Contains(t, []any{"unauthorized_client", "unsupported_grant_type"}, body["error"], name)
	}
	status, _, raw = f.post("/oauth/device_authorization", url.Values{"client_id": {id}, "scope": {"llm"}})
	assert.NotEqual(t, http.StatusOK, status, raw)

	client, err := services.NewOAuthClientService(f.db).GetClient(id)
	require.NoError(t, err)
	assert.Empty(t, client.ClientSecret)
	assert.False(t, client.AllowsGrantType(ta.JWTBearerGrantType), "no ID-JAG either")
	ok, err := services.NewOAuthClientService(f.db).ValidateRedirectURI(client, "https://x.example.com/cb")
	require.NoError(t, err)
	assert.False(t, ok, "no redirect URI is its own")
}

// The metadata lists the WAG profile while an enabled issuer accepts WAGs, and
// a grant may be addressed to exactly the issuer and token endpoint it names.
func TestOAuthMetadata_WAG(t *testing.T) {
	metadata := func(f *wagFixture) OAuthServerMetadata {
		w := performOAuthRequest(f.api.router, http.MethodGet, "/.well-known/oauth-authorization-server", nil, nil)
		require.Equal(t, http.StatusOK, w.Code)
		var m OAuthServerMetadata
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &m))
		return m
	}
	for name, tc := range map[string]struct{ basePath, issuer, tokenEndpoint string }{
		"at the root":            {"", "https://studio.example.com", "https://studio.example.com/oauth/token"},
		"under BASE_PATH":        {"/ai-studio", "https://studio.example.com/ai-studio", "https://studio.example.com/ai-studio/oauth/token"},
		"a path in the URL only": {"", "https://studio.example.com/x", "https://studio.example.com/oauth/token"},
	} {
		t.Run(name, func(t *testing.T) {
			f := approvedWAGFixture(t)
			f.api.basePath = tc.basePath
			config.Get("").AuthServerURL = tc.issuer
			m := metadata(f)
			assert.Equal(t, tc.issuer, m.Issuer)
			assert.Equal(t, tc.tokenEndpoint, m.TokenEndpoint)
			status, _, raw := f.post("/oauth/token", wagForm())
			require.Equal(t, http.StatusOK, status, raw)
			assert.Equal(t, []string{m.Issuer, m.TokenEndpoint}, f.fake.audiences)
		})
	}

	f := approvedWAGFixture(t)
	assert.Equal(t, []string{ta.WAGProfile}, metadata(f).AuthorizationGrantProfilesSupported)
	assert.Contains(t, metadata(f).GrantTypesSupported, ta.JWTBearerGrantType)
	assert.Equal(t, oauthscope.Advertised, metadata(f).ScopesSupported,
		"llm stays out: a client that asks for every listed scope would be refused at /oauth/authorize")
	require.NoError(t, f.db.Model(f.issuer).Update("enabled", false).Error)
	assert.Empty(t, metadata(f).AuthorizationGrantProfilesSupported, "the issuer is disabled")
	require.NoError(t, f.db.Model(f.issuer).Updates(map[string]any{"enabled": true, "accept_wag": false}).Error)
	assert.Empty(t, metadata(f).AuthorizationGrantProfilesSupported, "no issuer accepts WAG")
	require.NoError(t, f.db.Model(f.issuer).Update("accept_wag", true).Error)
	f.api.tokenAuth = nil
	assert.Empty(t, metadata(f).AuthorizationGrantProfilesSupported, "Community Edition")
	assert.NotContains(t, metadata(f).GrantTypesSupported, ta.JWTBearerGrantType)
}
