//go:build enterprise

package projectse2e

import (
	"context"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	ta "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	tas "github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

const (
	wagStudioURL = "https://studio.example.test"

	wagAwaits        = "The agent awaits approval by an AI Studio administrator."
	wagNotRegistered = "The agent is not registered. Ask an AI Studio administrator."
	wagNotValid      = "The assertion is not valid for this server."
	wagInactive      = "The agent's App is not active."
	wagSuspended     = "The client's Agent is suspended or revoked."
)

// wagStudio is Studio's side of Workload Authorization Grants (TAS-154): the
// Enterprise token auth service with an agent platform that signs grants, an
// administrator, and two template Apps on one priced LLM. An agent with the
// permission "small" gets a monthly budget of $0.15, one with "llm" none; a
// request costs $0.10.
type wagStudio struct {
	*studio
	auth   tas.Service
	idp    *jwtIssuer
	admin  *models.User
	system *models.User
	llm    *models.LLM
	tool   *models.Tool
	grants int
}

func newWAGStudio(t *testing.T) *wagStudio {
	t.Helper()
	t.Setenv(netguard.EnvAllowInternal, "true") // the platform is on 127.0.0.1
	old := config.Get("")
	conf := *old
	conf.AuthServerURL, conf.BasePath = wagStudioURL, ""
	config.Set(&conf)
	t.Cleanup(func() { config.Set(old) })

	s := &wagStudio{studio: startStudio(t, studioDB(t)), idp: newJWTIssuer(t)}
	require.True(t, tas.IsEnterpriseAvailable())
	s.auth = tas.NewService(tas.DepsFor(s.svc))
	up := newUpstream(t)

	s.admin = &models.User{Email: "admin@example.test", Name: "Admin", EmailVerified: true, IsAdmin: true}
	require.NoError(t, s.db.Create(s.admin).Error)
	s.system = &models.User{Email: "token-clients@example.test", Name: "Token clients", EmailVerified: true}
	require.NoError(t, s.db.Create(s.system).Error)
	s.llm = &models.LLM{Name: "Platform agents", Vendor: models.OPENAI, Active: true, APIEndpoint: up.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(s.llm).Error)
	require.NoError(t, s.db.Create(&models.ModelPrice{ModelName: model, Vendor: string(models.OPENAI), CPT: 0.01, CPIT: 0.01, Currency: "USD"}).Error)
	spec := fmt.Sprintf(`{"openapi":"3.0.0","info":{"title":"Weather","version":"1.0.0"},"servers":[{"url":%q}],"paths":{"/forecast":{"get":{"operationId":"getForecast","responses":{"200":{"description":"ok"}}}}}}`, up.URL)
	tool, err := s.svc.CreateTool("Weather", "", models.ToolTypeREST, base64.StdEncoding.EncodeToString([]byte(spec)), 0, "", "")
	require.NoError(t, err)
	tool.AddOperation("getForecast")
	tool.MCPAccessDisabled = false
	require.NoError(t, s.db.Save(tool).Error)
	s.tool, err = s.svc.GetToolByID(tool.ID)
	require.NoError(t, err)

	small := 0.15
	for tag, budget := range map[string]*float64{"llm": nil, "small": &small} {
		template, err := s.svc.CreateApp("Template "+tag, "", s.admin.ID, nil, []uint{s.llm.ID}, []uint{s.tool.ID}, budget, nil, nil)
		require.NoError(t, err)
		require.NoError(t, s.auth.CreateMapping(&models.TokenAuthTemplateMapping{PermissionTag: tag, TemplateAppID: template.ID}, s.admin.ID))
	}
	s.provisionAs(t, s.system)
	return s
}

// provisionAs makes owner the owner of the Apps of agents registered from now on.
func (s *wagStudio) provisionAs(t *testing.T, owner *models.User) {
	t.Helper()
	st := models.DefaultTokenAuthSettings()
	st.AutoProvisionEnabled, st.SystemUserID = true, &owner.ID
	require.NoError(t, s.auth.SaveSettings(&st, s.admin.ID))
}

// issuer saves a token issuer that accepts the platform's grants.
func (s *wagStudio) issuer(t *testing.T, slug string) *models.TokenIssuer {
	t.Helper()
	i := &models.TokenIssuer{Name: "Platform " + slug, Slug: slug, IssuerURL: "https://" + slug + ".example.test", JWKSURI: s.idp.URL + "/keys",
		CABundle: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.idp.Certificate().Raw})), Audience: agentAudience, Enabled: true,
		TenantClaim: "org", AdditionalClaims: map[string]string{"org": "acme"}, ClientIDClaim: "sub", PermissionsClaim: "permissions",
		AcceptWAG: true, WAGTokenTTLSeconds: 900}
	require.NoError(t, s.auth.CreateIssuer(i, s.admin.ID))
	return i
}

// save changes a stored issuer, as an administrator does.
func (s *wagStudio) save(t *testing.T, id uint, change func(*models.TokenIssuer)) {
	t.Helper()
	i, err := s.auth.GetIssuer(id)
	require.NoError(t, err)
	change(i)
	require.NoError(t, s.auth.UpdateIssuer(i, s.admin.ID))
}

// redeem signs a new grant of agent and presents it. It returns the token, or
// the refusal's status and description.
//
// It makes the calls of the token endpoint (api.redeemWAG), whose own test
// with the Enterprise service is TestTokenAuthWAG_Endpoint_Postgres in ./api:
// the API's dependencies are not in the Microgateway's module.
func (s *wagStudio) redeem(t *testing.T, i *models.TokenIssuer, agent, permission string) (token string, status int, description string) {
	t.Helper()
	ctx := context.Background()
	s.grants++
	now := time.Now()
	grant, err := tas.WAGValidatorOf(s.auth).ValidateWAG(ctx, s.idp.sign(t, ta.WAGType, map[string]any{
		"iss": i.IssuerURL, "aud": wagStudioURL, "sub": agent, "org": "acme", "permissions": []string{permission},
		"jti": fmt.Sprintf("grant-%d", s.grants), "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(),
	}), []string{wagStudioURL, wagStudioURL + "/oauth/token"})
	if err != nil {
		require.False(t, ta.ReasonOf(err) == "", "%v", err)
		return "", http.StatusBadRequest, wagNotValid
	}
	res, err := s.auth.ProvisionClient(ctx, tas.ProvisionRequest{IssuerID: grant.IssuerID, TenantID: grant.TenantID, ClientID: grant.Subject,
		Permissions: grant.Permissions, Origin: models.TokenBindingOriginWAG})
	require.NoError(t, err)
	var refusal *coresvc.WAGRefusal
	switch {
	case res.Status == tas.ProvisionReady:
		var issued *coresvc.IssuedTokens
		issued, refusal, err = s.svc.IssueWAGToken(ctx, coresvc.WAGTokenRequest{Grant: grant, AppID: res.AppID})
		require.NoError(t, err)
		if refusal == nil {
			return issued.AccessToken, http.StatusOK, ""
		}
	case res.Status == tas.ProvisionPending:
		return "", http.StatusBadRequest, wagAwaits
	case res.Code == tas.ProvisionCodeAppInactive:
		_, refusal, err = coresvc.WAGAppRefusal(s.db, res.AppID)
		require.NoError(t, err)
		if refusal == nil { // its key is off
			return "", http.StatusBadRequest, wagInactive
		}
	default:
		refusal = coresvc.WAGNotRegistered(res.Reason)
	}
	return "", refusal.Status, refusal.Description
}

func (s *wagStudio) refused(t *testing.T, i *models.TokenIssuer, agent string, status int, description string) {
	t.Helper()
	_, code, got := s.redeem(t, i, agent, "llm")
	assert.Equal(t, status, code, agent)
	assert.Equal(t, description, got, agent)
}

// wagAgent is an approved agent and a token issued to it.
type wagAgent struct {
	name   string
	issuer *models.TokenIssuer
	app    uint
	token  string
}

// issue gives an agent a new token.
func (s *wagStudio) issue(t *testing.T, i *models.TokenIssuer, agent, permission string) string {
	t.Helper()
	token, status, description := s.redeem(t, i, agent, permission)
	require.Equal(t, http.StatusOK, status, "%s: %s", agent, description)
	return token
}

// register presents the first grant of an agent, which waits.
func (s *wagStudio) register(t *testing.T, i *models.TokenIssuer, agent, permission string) (app uint) {
	t.Helper()
	_, status, description := s.redeem(t, i, agent, permission)
	require.Equal(t, http.StatusBadRequest, status, agent)
	require.Equal(t, wagAwaits, description, agent)
	b, err := models.FindAppBinding(s.db, models.AppBindingTokenClient, i.ID, "acme", agent)
	require.NoError(t, err)
	return b.AppID
}

// approved registers an agent, approves it and issues its first token.
func (s *wagStudio) approved(t *testing.T, i *models.TokenIssuer, agent, permission string) *wagAgent {
	t.Helper()
	a := &wagAgent{name: agent, issuer: i, app: s.register(t, i, agent, permission)}
	_, err := s.svc.ApproveTokenBinding(a.app, s.admin.ID)
	require.NoError(t, err)
	a.token = s.issue(t, i, agent, permission)
	return a
}

func (s *wagStudio) apps(t *testing.T) (n int64) {
	t.Helper()
	require.NoError(t, s.db.Unscoped().Model(&models.App{}).Count(&n).Error)
	return n
}

// TAS-154 end to end, with the Enterprise validator and provisioning in
// Studio and a connected Microgateway: an agent's grant registers it, an
// administrator approves it, and its next grant gives a token for LLM routes
// that counts against its own App and is recorded as the agent's, for no user.
func TestE2E_WorkloadAuthorizationGrant(t *testing.T) {
	s := newWAGStudio(t)
	require.NoError(t, analytics.Migrate(s.db))
	platform := s.issuer(t, "platform")
	first, second := s.approved(t, platform, "agent-1", "small"), s.approved(t, platform, "agent-2", "small")
	require.NotEqual(t, first.app, second.app)

	e := startHubEdge(t, "edge-wag", s.addr)
	s.push(t, e.id)
	pulses := &heldPulses{edge: e.client}
	e.sc.PluginManager.SetEdgeClient(pulses)
	require.NoError(t, e.sc.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
		Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
		Config: map[string]interface{}{"interval_seconds": 3600, "max_buffer_size": 1, "timeout_seconds": 5},
	}}))
	rest := "/llm/rest/" + models.LLMRouteSlug(s.llm.Name) + "/v1/chat/completions"

	// The first token is in the edge's snapshot; the second was issued after
	// it, so the edge asks Studio. The budget is spent by the second request.
	served := 0
	priced := func() (n int) {
		pulses.mu.Lock()
		defer pulses.mu.Unlock()
		for _, p := range pulses.held {
			for _, ev := range p.AnalyticsEvents {
				if ev.Cost > 0 {
					n++
				}
			}
		}
		return n
	}
	for name, token := range map[string]string{"in the snapshot": first.token, "looked up in Studio": s.issue(t, platform, "agent-1", "small")} {
		code, body := e.post(t, token, rest, chat())
		require.Equal(t, http.StatusOK, code, "%s: %s", name, body)
		served++ // $0.10
		require.Eventually(t, func() bool { return priced() == served }, 10*time.Second, 20*time.Millisecond, "%s: its pulse", name)
	}
	var code int
	var body string
	require.Eventually(t, func() bool {
		if code, body = e.post(t, first.token, rest, chat()); code == http.StatusOK {
			served++
		}
		return code == http.StatusForbidden
	}, 10*time.Second, 50*time.Millisecond, "the App's budget is spent")
	assert.Contains(t, body, "budget exceeded")
	code, body = e.post(t, second.token, rest, chat())
	assert.Equal(t, http.StatusOK, code, "the other agent has its own App and budget: %s", body)
	require.Eventually(t, func() bool { return priced() == served+1 }, 10*time.Second, 20*time.Millisecond, "every served request is reported")

	require.NoError(t, e.srv.Shutdown(context.Background()))
	analytics.ResetHandler()
	analytics.InitDefault(context.Background(), s.db)
	t.Cleanup(analytics.ResetHandler)
	pulses.release(t)
	var records []models.LLMChatRecord
	require.Eventually(t, func() bool {
		records = nil
		return s.db.Where("app_id = ? AND cost > 0", first.app).Find(&records).Error == nil && len(records) == served
	}, 10*time.Second, 50*time.Millisecond, "the hub has the App's requests")
	for _, r := range records {
		require.NotNil(t, r.AgentID)
		assert.Equal(t, first.app, *r.AgentID)
		assert.Equal(t, "agent-1", r.ActingAgent)
		assert.Equal(t, platform.IssuerURL, r.ActingAgentIssuer)
		assert.Equal(t, string(authidentity.AssuranceJWT), r.Assurance)
		assert.Empty(t, r.OnBehalfOf, "no subject")
		assert.Empty(t, r.OnBehalfOfIssuer)
		assert.Nil(t, r.IdentityUserID, "no user")
		assert.Equal(t, 10, r.TotalTokens)
	}
}

// Everything that ends an agent's access ends the tokens it holds at a
// connected Microgateway, without a configuration push: a token in the edge's
// snapshot, and one it has looked up in Studio. A grant presented afterwards
// is refused with the documented answer. Another agent is served throughout.
func TestE2E_WorkloadAuthorizationGrant_Revocation(t *testing.T) {
	s := newWAGStudio(t)
	main, disabled, off := s.issuer(t, "main"), s.issuer(t, "disabled"), s.issuer(t, "off")
	control := s.approved(t, main, "agent-control", "llm")
	ofDisabled := s.approved(t, disabled, "agent-disabled", "llm")

	// A project's App stays in service without the user who created it, so
	// only the revocation event ends its agent's tokens.
	creator := &models.User{Email: "creator@example.test", Name: "Creator", EmailVerified: true}
	require.NoError(t, s.db.Create(creator).Error)
	s.provisionAs(t, creator)
	ofProject := s.approved(t, main, "agent-of-project", "llm")
	s.provisionAs(t, s.system)
	project := &models.Project{Name: "Apollo", BudgetCode: "APL"}
	require.NoError(t, s.db.Create(project).Error)
	require.NoError(t, s.db.Model(&models.App{}).Where("id = ?", ofProject.app).
		UpdateColumns(map[string]any{"project_id": project.ID, "owner_type": models.AppOwnerProject}).Error)

	cases := []struct {
		name   string
		agent  *wagAgent
		revoke func(t *testing.T, a *wagAgent) error
		// what the token endpoint answers from then on
		status      int
		description string
	}{
		{"agent suspended", s.approved(t, main, "agent-suspended", "llm"), func(_ *testing.T, a *wagAgent) error {
			_, err := s.svc.SetAgentStatus(a.app, models.AgentStatusSuspended, s.admin.ID)
			return err
		}, http.StatusForbidden, wagSuspended},
		{"App deactivated", s.approved(t, main, "agent-inactive", "llm"), func(_ *testing.T, a *wagAgent) error {
			_, err := s.svc.SetAppActiveIn(context.Background(), a.app, false, s.admin.ID)
			return err
		}, http.StatusBadRequest, wagInactive},
		{"key deactivated, App on", s.approved(t, main, "agent-key-off", "llm"), func(_ *testing.T, a *wagAgent) error {
			return s.svc.DeactivateAppCredential(a.app)
		}, http.StatusBadRequest, wagInactive},
		{"binding removed", s.approved(t, main, "agent-unbound", "llm"), func(_ *testing.T, a *wagAgent) error {
			return s.auth.DeleteBinding(a.app, s.admin.ID)
		}, http.StatusBadRequest, wagAwaits},
		{"issuer disabled", ofDisabled, func(t *testing.T, a *wagAgent) error {
			s.save(t, a.issuer.ID, func(i *models.TokenIssuer) { i.Enabled = false })
			return nil
		}, http.StatusBadRequest, wagNotValid},
		{"WAG switched off", s.approved(t, off, "agent-off", "llm"), func(t *testing.T, a *wagAgent) error {
			s.save(t, a.issuer.ID, func(i *models.TokenIssuer) { i.AcceptWAG = false })
			return nil
		}, http.StatusBadRequest, wagNotValid},
		{"owner of a project's App disabled", ofProject, func(*testing.T, *wagAgent) error {
			_, err := s.svc.SetUserDisabled(s.admin.ID, creator.ID, true)
			return err
		}, http.StatusBadRequest, wagInactive},
	}

	e := startHubEdge(t, "edge-wag-revoke", s.addr)
	s.push(t, e.id)
	slug := models.LLMRouteSlug(s.llm.Name)
	rest, stream := "/llm/rest/"+slug+"/v1/chat/completions", "/llm/stream/"+slug+"/v1/chat/completions"
	streamed := strings.Replace(chat(), "{", `{"stream":true,`, 1)
	call := func(t *testing.T, token string) int { code, _ := e.post(t, token, rest, chat()); return code }

	code, body := e.post(t, control.token, stream, streamed)
	require.Equal(t, http.StatusOK, code, "streamed: %s", body)

	for _, tc := range cases {
		if tc.agent.issuer == disabled {
			// Until here the edge has missed every oauth.tokens.revoked event:
			// its binding table alone ends an agent's tokens. The other
			// cases, and an issuer enabled again, need the events, which
			// cmd/microgateway subscribes to and startHubEdge does not.
			e.client.GetEventBus().Subscribe(eventbridge.OAuthTokensRevokedTopic, services.OAuthTokensRevokedHandler(e.db))
		}
		t.Run(tc.name, func(t *testing.T) {
			a := tc.agent
			lookedUp := s.issue(t, a.issuer, a.name, "llm")
			tokens := map[string]string{"in the snapshot": a.token, "looked up in Studio": lookedUp}
			for name, token := range tokens {
				code, body := e.post(t, token, rest, chat())
				require.Equal(t, http.StatusOK, code, "%s, before: %s", name, body)
			}
			unused := s.issue(t, a.issuer, a.name, "llm") // the edge has not seen it
			require.NoError(t, tc.revoke(t, a))
			tokens["not used before"] = unused
			for name, token := range tokens {
				assert.Eventually(t, func() bool { return call(t, token) == http.StatusUnauthorized }, 10*time.Second, 50*time.Millisecond,
					"a token %s is refused", name)
			}
			code, body := e.post(t, a.token, stream, streamed)
			assert.Equal(t, http.StatusUnauthorized, code, "streamed: %s", body)
			s.refused(t, a.issuer, a.name, tc.status, tc.description)
			assert.Equal(t, http.StatusOK, call(t, control.token), "another agent is still served")
		})
	}

	t.Run("issuer enabled again", func(t *testing.T) {
		s.save(t, disabled.ID, func(i *models.TokenIssuer) { i.Enabled = true })
		// A new token works, so the edge has the issuer's clients again; the
		// old one has not expired and stays refused.
		renewed := s.issue(t, disabled, ofDisabled.name, "llm")
		require.Eventually(t, func() bool { return call(t, renewed) == http.StatusOK }, 10*time.Second, 50*time.Millisecond, "a new token is served")
		assert.Equal(t, http.StatusUnauthorized, call(t, ofDisabled.token))
	})

	t.Run("agent rejected", func(t *testing.T) {
		app := s.register(t, main, "agent-rejected", "llm")
		apps := s.apps(t)
		require.NoError(t, s.svc.RejectTokenBinding(app, s.admin.ID))
		for range 2 {
			s.refused(t, main, "agent-rejected", http.StatusBadRequest, wagNotRegistered)
		}
		assert.Equal(t, apps, s.apps(t), "no App is created")
	})

	t.Run("MCP and tool routes", func(t *testing.T) {
		initialize := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"wag-e2e","version":"1"}}}`
		mcp := func(credential, path string) (int, string) {
			req, err := http.NewRequest(http.MethodPost, e.baseURL+path, strings.NewReader(initialize))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Accept", "application/json, text/event-stream")
			req.Header.Set("Authorization", "Bearer "+credential)
			resp, err := http.DefaultClient.Do(req)
			require.NoError(t, err)
			defer resp.Body.Close()
			b, _ := io.ReadAll(resp.Body)
			return resp.StatusCode, string(b)
		}
		app, err := s.svc.GetAppByID(control.app)
		require.NoError(t, err)
		path := "/tools/" + s.tool.Slug
		code, body := mcp(app.Credential.Secret, path+"/mcp")
		require.Equal(t, http.StatusOK, code, "the agent's App has the tool: %s", body)
		for _, p := range []string{path + "/mcp", path} {
			code, body = mcp(control.token, p)
			assert.Equal(t, http.StatusUnauthorized, code, "%s: %s", p, body)
		}
		assert.Equal(t, http.StatusOK, call(t, control.token), "the token itself is good")
	})

	// Last: Studio goes away. The edge keeps its last binding table, so the
	// token works until it expires. (That a table grows too old is
	// TestE2E_TokenBindingTableAge in ../cluster.)
	t.Run("Microgateway disconnected", func(t *testing.T) {
		s.stop()
		code, body := e.post(t, control.token, rest, chat())
		require.Equal(t, http.StatusOK, code, body)
		res := e.db.Model(&mgwdb.AccessTokenEdge{}).Where("app_id = ?", control.app).Update("expires_at", time.Now().Add(-time.Second))
		require.NoError(t, res.Error)
		require.Positive(t, res.RowsAffected)

		// The edge knows these tokens to be over, so it does not try them as
		// an App's key, which Studio would have to be asked about. What it
		// does not hold may be good: a retryable 503.
		const tool = `{"operation_id":"getForecast"}`
		expired, revoked := control.token, ofDisabled.token
		unknown, unknownKey := coresvc.AccessTokenPrefix+strings.Repeat("0", 64), strings.Repeat("0", 64)
		for _, r := range []struct{ path, body string }{
			{rest, chat()}, {stream, streamed}, {"/llm/call/" + slug + "/v1/chat/completions", chat()}, {"/ai/" + slug + "/v1/chat/completions", chat()},
			{"/tools/" + s.tool.Slug + "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`}, {"/tools/" + s.tool.Slug, tool},
		} {
			for name, c := range map[string]struct {
				credential string
				status     int
			}{
				"expired": {expired, http.StatusUnauthorized}, "revoked": {revoked, http.StatusUnauthorized},
				"unknown token": {unknown, http.StatusServiceUnavailable}, "unknown App key": {unknownKey, http.StatusServiceUnavailable},
			} {
				code, body := e.post(t, c.credential, r.path, r.body)
				assert.Equal(t, c.status, code, "%s, %s: %s", r.path, name, body)
			}
		}
	})
}
