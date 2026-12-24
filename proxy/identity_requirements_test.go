package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
)

func checkEnforcer(t *testing.T) {
	t.Helper()
	authidentity.RegisterRequirementsEnforcer(func(r authidentity.Requirements, c *authidentity.IdentityContext) *authidentity.Error {
		return r.Check(c)
	})
	t.Cleanup(func() { authidentity.RegisterRequirementsEnforcer(nil) })
}

func requirementsValidator() *CredentialValidator {
	p := &Proxy{
		llms: map[string]*models.LLM{
			"open":      {Name: "open"},
			"delegated": {Name: "delegated", IdentityRequirements: models.IdentityRequirements{MinAssurance: "delegated"}},
			"shallow":   {Name: "shallow", IdentityRequirements: models.IdentityRequirements{MaxDelegationDepth: 1}},
			"stepup":    {Name: "stepup", IdentityRequirements: models.IdentityRequirements{RequiredACR: "mfa phr"}},
			"human":     {Name: "human", IdentityRequirements: models.IdentityRequirements{RequireSubject: "verified"}},
		},
		datasources: map[string]*models.Datasource{
			"docs": {Name: "docs", IdentityRequirements: models.IdentityRequirements{MinAssurance: "jwt"}},
		},
	}
	return &CredentialValidator{p: p}
}

func requestAs(path string, c authidentity.IdentityContext, agentMin authidentity.Assurance) *http.Request {
	r := httptest.NewRequest(http.MethodPost, path, nil)
	id := &AuthIdentity{IdentityContext: c, Method: AuthMethodToken, AgentMinAssurance: agentMin}
	id.AppID = 7
	return r.WithContext(WithAuthIdentity(r.Context(), id))
}

func refusalCode(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	return body.Error
}

// TAS-123: the LLM's and datasource's requirements and the Agent's own
// minimum, as a test matrix.
func TestEnforceIdentityRequirements(t *testing.T) {
	checkEnforcer(t)
	cv := requirementsValidator()
	v := func(id string) *authidentity.Principal {
		return &authidentity.Principal{ID: id, Verification: authidentity.VerificationVerified}
	}
	key := authidentity.IdentityContext{CredentialType: authidentity.CredentialAPIKey, AppID: 7}
	jwt := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT, Actor: v("svc"), Client: &authidentity.Client{ID: "svc"}}
	delegated := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT, Subject: v("alice"), Actor: v("bot"), Client: &authidentity.Client{ID: "ui"}}
	nested := delegated
	nested.PriorActors = []authidentity.Principal{{ID: "orchestrator"}}
	mfa := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT,
		Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified, ACR: "mfa"}, Client: &authidentity.Client{ID: "ui"}}

	appKey := func(kind string) authidentity.IdentityContext {
		return appKeyIdentity(&models.App{ID: 7, Kind: kind, UserID: 118}, &models.Credential{ID: 1}).IdentityContext
	}

	for name, tc := range map[string]struct {
		path     string
		c        authidentity.IdentityContext
		agentMin authidentity.Assurance
		status   int
		code     string
	}{
		"no requirements: a key passes":           {"/llm/call/open", key, "", 0, ""},
		"delegated LLM refuses a key":             {"/llm/rest/delegated/v1/chat/completions", key, "", 403, authidentity.ErrInsufficientIdentityAssurance},
		"delegated LLM refuses a plain jwt":       {"/llm/call/delegated", jwt, "", 403, authidentity.ErrInsufficientIdentityAssurance},
		"delegated LLM accepts a delegated jwt":   {"/llm/call/delegated", delegated, "", 0, ""},
		"a route naming the LLM is checked":       {"/ai/delegated/v1/chat/completions", jwt, "", 403, authidentity.ErrInsufficientIdentityAssurance},
		"depth cap on a nested act":               {"/llm/call/shallow", nested, "", 403, authidentity.ErrDelegationDepthExceeded},
		"depth within the cap":                    {"/llm/call/shallow", delegated, "", 0, ""},
		"subject required":                        {"/llm/call/human", jwt, "", 403, authidentity.ErrSubjectRequired},
		"subject required: a member App's key":    {"/llm/call/human", appKey(models.AppKindProjectMember), "", 0, ""},
		"subject required: an agent's key":        {"/llm/call/human", appKey(models.AppKindAgent), "", 403, authidentity.ErrSubjectRequired},
		"subject required: a shared App key":      {"/llm/call/human", appKey(models.AppKindApp), "", 403, authidentity.ErrSubjectRequired},
		"a member App's key is still a key":       {"/llm/call/delegated", appKey(models.AppKindProjectMember), "", 403, authidentity.ErrInsufficientIdentityAssurance},
		"an agent's key within the depth cap":     {"/llm/call/shallow", appKey(models.AppKindAgent), "", 0, ""},
		"acr met":                                 {"/llm/call/stepup", mfa, "", 0, ""},
		"datasource below its minimum":            {"/datasource/docs", key, "", 403, authidentity.ErrInsufficientIdentityAssurance},
		"datasource at its minimum":               {"/datasource/docs/vector", jwt, "", 0, ""},
		"agent minimum refuses a key":             {"/llm/call/open", key, authidentity.AssuranceJWT, 403, authidentity.ErrInsufficientIdentityAssurance},
		"agent minimum applies to tools too":      {"/tools/search", key, authidentity.AssuranceJWT, 403, authidentity.ErrInsufficientIdentityAssurance},
		"agent minimum met":                       {"/llm/call/open", delegated, authidentity.AssuranceDelegated, 0, ""},
		"a router route is left to the inner hop": {"/ai/some-router/v1/chat/completions", key, "", 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			w := httptest.NewRecorder()
			refused := cv.enforceIdentityRequirements(w, requestAs(tc.path, tc.c, tc.agentMin))
			if tc.code == "" {
				assert.False(t, refused, w.Body.String())
				return
			}
			require.True(t, refused)
			assert.Equal(t, tc.status, w.Code)
			assert.Equal(t, tc.code, refusalCode(t, w))
			assert.NotContains(t, w.Body.String(), "below the minimum", "the detail stays in the log")
		})
	}
}

// The acr step-up challenge (RFC 9470): 401 insufficient_user_authentication
// with the accepted acr_values.
func TestEnforceIdentityRequirementsACRChallenge(t *testing.T) {
	checkEnforcer(t)
	w := httptest.NewRecorder()
	delegated := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT,
		Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified, ACR: "pwd"}, Client: &authidentity.Client{ID: "ui"}}
	require.True(t, requirementsValidator().enforceIdentityRequirements(w, requestAs("/llm/call/stepup", delegated, "")))
	assert.Equal(t, http.StatusUnauthorized, w.Code)
	assert.Equal(t, authidentity.ErrInsufficientUserAuthn, refusalCode(t, w))
	assert.Equal(t, `Bearer error="insufficient_user_authentication", error_description="A different authentication level is required", acr_values="mfa phr"`,
		w.Header().Get("WWW-Authenticate"))
}

// Without the Enterprise enforcer (a CE build, or a CE edge reading
// requirements an Enterprise hub set) a resource with requirements is
// refused, even for a caller that would meet them: never fail open.
func TestEnforceIdentityRequirementsWithoutEnforcer(t *testing.T) {
	authidentity.RegisterRequirementsEnforcer(nil)
	cv := requirementsValidator()
	delegated := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT,
		Subject: &authidentity.Principal{ID: "alice", Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: "ui"}}

	w := httptest.NewRecorder()
	require.True(t, cv.enforceIdentityRequirements(w, requestAs("/llm/call/delegated", delegated, "")))
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, authidentity.ErrInsufficientIdentityAssurance, refusalCode(t, w))

	w = httptest.NewRecorder()
	require.True(t, cv.enforceIdentityRequirements(w, requestAs("/llm/call/open", delegated, authidentity.AssuranceKey)), "an agent minimum too")

	assert.False(t, cv.enforceIdentityRequirements(httptest.NewRecorder(), requestAs("/llm/call/open", delegated, "")),
		"a resource without requirements is unaffected")
}

// With no identity on the request, a requirement is not met.
func TestEnforceIdentityRequirementsNoIdentity(t *testing.T) {
	checkEnforcer(t)
	w := httptest.NewRecorder()
	require.True(t, requirementsValidator().enforceIdentityRequirements(w, httptest.NewRequest(http.MethodPost, "/llm/call/delegated", nil)))
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, requirementsValidator().enforceIdentityRequirements(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/llm/call/open", nil)))
}

// The LLM failover actually chooses is checked on the loopback hop: a
// fallback that needs delegated assurance refuses an App key caller the
// primary served, and is never called.
func TestEnforceIdentityRequirementsOnFailoverChoice(t *testing.T) {
	checkEnforcer(t)
	h := newFailoverHarness(t, serveStatus(503), serveOpenAIText("from the fallback"), func(_, fallback *models.LLM) {
		fallback.IdentityRequirements = models.IdentityRequirements{MinAssurance: "delegated"}
	})
	resp, body := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
	assert.NotEqual(t, http.StatusOK, resp.StatusCode, string(body))
	assert.Contains(t, string(body), authidentity.ErrInsufficientIdentityAssurance)
	assert.Empty(t, h.fallbackVendor.calls(), "the fallback was reached")
}

// TAS-123 (znqr.162): an agent App's own min_assurance, from the snapshot
// through the agent registry (agentregistry.Apply on the resolved Agent),
// is enforced: the agent's own key (assurance key) is refused when the
// agent requires jwt, on an LLM that requires nothing, and its jwt passes.
func TestAgentMinAssuranceThroughRegistry(t *testing.T) {
	checkEnforcer(t)
	reg := agentregistry.New([]*pb.AgentAppConfig{{AppId: 7, Name: "bot", Status: models.AgentStatusActive, MinAssurance: "jwt"}})
	cv := requirementsValidator()
	cv.authHooks = &AuthHooks{ResolveAgent: func(r *http.Request, id *AuthIdentity) error {
		agent, err := reg.Resolve(agentregistry.Request{Identity: &id.IdentityContext})
		if err != nil {
			return err
		}
		agentregistry.Apply(id, agent, r.Header)
		return nil
	}}
	run := func(c authidentity.IdentityContext) *httptest.ResponseRecorder {
		c.AppID = 7
		r := requestAs("/llm/call/open", c, "")
		w := httptest.NewRecorder()
		require.False(t, cv.resolveAgent(w, r))
		require.Equal(t, "7", AuthIdentityFromContext(r.Context()).AgentID, "the agent App resolved")
		cv.enforceIdentityRequirements(w, r)
		return w
	}

	w := run(authidentity.IdentityContext{CredentialType: authidentity.CredentialAPIKey})
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, authidentity.ErrInsufficientIdentityAssurance, refusalCode(t, w))

	w = run(authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT,
		Actor: &authidentity.Principal{ID: "bot", Verification: authidentity.VerificationVerified}, Client: &authidentity.Client{ID: "bot"}})
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
