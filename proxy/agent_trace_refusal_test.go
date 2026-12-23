package proxy

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
)

// refusalOf is the identity refusal recorded on ev, "" for none.
func refusalOf(ev *agenttrace.Event) string {
	for _, ge := range ev.GatewayEvents {
		if ge.Type == agenttrace.GatewayEventAuth && ge.Outcome == agenttrace.OutcomeBlock {
			return ge.Name
		}
	}
	return ""
}

func assertNoContent(t *testing.T, ev *agenttrace.Event) {
	t.Helper()
	assert.Empty(t, ev.Raw, "no request or response content")
	assert.Empty(t, ev.Parts)
	assert.Equal(t, agenttrace.Extracts{}, ev.Extracts, "nothing read out of the content either")
	for _, ge := range ev.GatewayEvents {
		if ge.Type == agenttrace.GatewayEventAuth {
			assert.Empty(t, ge.Detail, "the refusal's detail stays in the log")
		}
	}
}

// refusalCase is a request refused, or not recorded, for its identity.
type refusalCase struct {
	name    string
	token   *TokenAuthResult // what native token auth says; nil: the App's key
	agent   *authidentity.Error
	suspend bool // the App is a suspended agent
	acting  bool // the acting agent is another App, suspended in its row only
	plugin  bool // an auth plugin names the App
	llm     func(llm *models.LLM)
	bearer  string // "": the App's key
	status  int
	code    string // recorded refusal; "": nothing may be recorded
	appID   bool   // the App is on the event
}

func alice() *authidentity.IdentityContext {
	return &authidentity.IdentityContext{
		Subject: &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified},
		Client:  &authidentity.Client{ID: "agent-cli"},
	}
}

func runRefusalCase(t *testing.T, tc refusalCase, tracingOff bool) (*failoverHarness, []*agenttrace.Event) {
	t.Helper()
	checkEnforcer(t)
	sink := withCapture(t)
	h := newFailoverHarness(t, serveOpenAIText("served"), serveOpenAIText("never"), func(primary, _ *models.LLM) {
		if tc.llm != nil {
			tc.llm(primary)
		}
	})
	app := &models.App{}
	require.NoError(t, h.db.First(app, h.app.ID).Error)
	if tracingOff {
		off := false
		app.Tracing.Enabled = &off
	} else {
		app.Tracing.ContentMode = "full"
	}
	require.NoError(t, h.db.Omit("Credential").Save(app).Error)
	if tc.suspend {
		require.NoError(t, h.db.Exec("UPDATE apps SET kind = ?, agent_status = ? WHERE id = ?",
			models.AppKindAgent, models.AgentStatusSuspended, app.ID).Error)
	}

	hooks := &AuthHooks{}
	if tc.token != nil {
		tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
		res := *tc.token
		if tc.appID {
			res.AppID = h.app.ID
		}
		tokens.results["Bearer a-token"] = res
		hooks.TokenAuth = tokens.hook
		tc.bearer = "a-token"
	}
	if tc.plugin {
		plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
		plugins.accept["plugin-credential"] = h.app.ID
		plugins.subject = "dana"
		hooks.CustomAuth = plugins.hook
		tc.bearer = "plugin-credential"
	}
	if tc.agent != nil {
		hooks.ResolveAgent = func(*http.Request, *AuthIdentity) error { return tc.agent }
	}
	if tc.acting {
		other := &models.App{Name: "acting", IsActive: true, Kind: models.AppKindAgent, AgentStatus: models.AgentStatusSuspended}
		require.NoError(t, h.db.Create(other).Error)
		hooks.ResolveAgent = func(_ *http.Request, id *AuthIdentity) error {
			id.AgentID = uintString(other.ID)
			return nil
		}
	}
	h.proxy.credValidator.SetAuthHooks(hooks)

	var headers []string
	if tc.bearer != "" {
		headers = []string{"Authorization", "Bearer " + tc.bearer}
	}
	resp, body := h.post("/llm/rest/primary/v1/chat/completions", failoverChatBody, headers...)
	require.Equal(t, tc.status, resp.StatusCode, string(body))
	// A served request's event would come later than the answer; a
	// refusal's is there once the handler returned.
	h.proxy.waitForAnalyzers()
	time.Sleep(50 * time.Millisecond)
	sink.mu.Lock()
	defer sink.mu.Unlock()
	return h, append([]*agenttrace.Event(nil), sink.events...)
}

// znqr.320: a request refused for its identity after its credential was
// validated is one event on the App's trace: who, what for, denied, the
// code, and no content even for an App that captures it in full. An App
// with tracing off records none of them.
func TestIdentityRefusal_Recorded(t *testing.T) {
	refused := func(code string, id *authidentity.IdentityContext) *TokenAuthResult {
		return &TokenAuthResult{Outcome: TokenAuthRefused, IssuerSlug: "idp", ClientID: "agent-cli", Identity: id,
			Err: authidentity.NewError(code, "the detail")}
	}
	for _, tc := range []refusalCase{
		{name: "subject not provisioned, bound client", token: refused(authidentity.ErrSubjectNotProvisioned, alice()),
			status: 403, code: authidentity.ErrSubjectNotProvisioned, appID: true},
		{name: "agent suspended, token", token: refused(authidentity.ErrAgentSuspended, alice()),
			status: 403, code: authidentity.ErrAgentSuspended, appID: true},
		{name: "agent suspended, App key", suspend: true,
			status: 403, code: authidentity.ErrAgentSuspended, appID: true},
		{name: "agent suspended, named by an auth plugin", suspend: true, plugin: true,
			status: 403, code: authidentity.ErrAgentSuspended, appID: true},
		{name: "agent suspended, resolved agent", agent: authidentity.NewError(authidentity.ErrAgentSuspended, "the detail"),
			status: 403, code: authidentity.ErrAgentSuspended, appID: true},
		{name: "agent suspended, acting agent's App", acting: true,
			status: 403, code: authidentity.ErrAgentSuspended, appID: true},
		{name: "assurance too low", llm: func(l *models.LLM) { l.IdentityRequirements.MinAssurance = "delegated" },
			status: 403, code: authidentity.ErrInsufficientIdentityAssurance, appID: true},
		{name: "another authentication level", llm: func(l *models.LLM) { l.IdentityRequirements.RequiredACR = "mfa" },
			status: 401, code: authidentity.ErrInsufficientUserAuthn, appID: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, evs := runRefusalCase(t, tc, false)
			require.Len(t, evs, 1)
			ev := evs[0]
			assert.Equal(t, tc.code, refusalOf(ev))
			assert.Equal(t, agenttrace.KindLLMInference, ev.Kind)
			assert.Equal(t, agenttrace.StatusError, ev.Status)
			assert.Equal(t, tc.code, ev.ErrorType)
			assert.Equal(t, tc.status, ev.HTTPStatus)
			assert.Equal(t, agenttrace.Resource{Type: agenttrace.ResourceLLM, ID: uintString(h.primary.ID), Name: "Primary"}, ev.Resource)
			assert.Equal(t, h.app.ID, ev.Identity.AppID)
			require.NotNil(t, ev.Identity.Context)
			assert.Equal(t, h.app.ID, ev.Identity.Context.AppID)
			if tc.token != nil {
				assert.Equal(t, "alice", ev.Identity.Context.Subject.ID)
				assert.Equal(t, "alice", ev.Identity.OnBehalfOf)
			}
			if tc.plugin {
				assert.Equal(t, "dana", ev.Identity.Context.Subject.ID)
			}
			assertNoContent(t, ev)
		})
		t.Run(tc.name+", tracing off", func(t *testing.T) {
			_, evs := runRefusalCase(t, tc, true)
			assert.Empty(t, evs, "an App with tracing off stays unrecorded")
		})
	}
}

// A verified subject with no user, from a client bound to no App, belongs
// to nobody's App: recorded with the subject and no App.
func TestIdentityRefusal_WithoutApp(t *testing.T) {
	_, evs := runRefusalCase(t, refusalCase{status: 403, token: &TokenAuthResult{Outcome: TokenAuthRefused, IssuerSlug: "idp",
		ClientID: "agent-cli", Identity: alice(), Err: authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "the detail")}}, false)
	require.Len(t, evs, 1)
	assert.Equal(t, authidentity.ErrSubjectNotProvisioned, refusalOf(evs[0]))
	assert.Zero(t, evs[0].Identity.AppID)
	require.NotNil(t, evs[0].Identity.Context)
	assert.Equal(t, "alice", evs[0].Identity.Context.Subject.ID)
	assertNoContent(t, evs[0])
}

// What must leave no trace: a credential that did not validate, and an App
// that is not known (it may have switched tracing off).
func TestIdentityRefusal_NotRecorded(t *testing.T) {
	refused := func(err error, reason tokenauth.Reason) *TokenAuthResult {
		return &TokenAuthResult{Outcome: TokenAuthRefused, IssuerSlug: "idp", Reason: reason, Err: err}
	}
	for _, tc := range []refusalCase{
		{name: "unknown key", bearer: "no-such-key", status: 401},
		{name: "expired token", token: refused(nil, tokenauth.ReasonExpired), status: 401},
		{name: "malformed act chain", token: refused(authidentity.NewError(authidentity.ErrInvalidToken, "act"), ""), status: 401},
		{name: "invalid token found by the registry", agent: authidentity.NewError(authidentity.ErrInvalidToken, "subject_is_agent"), status: 401},
		{name: "suspended agent, App not named", token: refused(authidentity.NewError(authidentity.ErrAgentSuspended, ""), ""), status: 403},
		{name: "subject not provisioned, bound App not held here", token: refused(authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "").ForApp(987654), ""), status: 403},
		{name: "suspended agent, App not held here", token: refused(authidentity.NewError(authidentity.ErrAgentSuspended, "").ForApp(987654), ""), status: 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, evs := runRefusalCase(t, tc, false)
			assert.Empty(t, evs)
		})
	}
}

// A Microgateway refuses a suspended agent's own key while it looks the key
// up, so nothing names the App but the error: the App is read for its
// tracing setting, and the event carries the agent's identity.
func TestIdentityRefusal_FromCredentialLookup(t *testing.T) {
	withAgentTracing(t, true)
	off := false
	f := newDelegationFixture(t)
	f.cv.service = &appService{entitlementsService: f.svc, apps: map[uint]*models.App{
		9:  {ID: 9, IsActive: true},
		10: {ID: 10, IsActive: true, Tracing: models.AppTracingSettings{Enabled: &off}},
	}}
	refuse := func(appID uint) (*agenttrace.Recorder, agenttrace.Event) {
		ctx, rec := agenttrace.Begin(t.Context())
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/fast/v1/chat/completions", nil).WithContext(ctx)
		w := httptest.NewRecorder()
		require.True(t, f.cv.respondCredentialLookupError(w, r,
			fmt.Errorf("invalid token: %w", authidentity.NewError(authidentity.ErrAgentSuspended, "").ForApp(appID))))
		require.Equal(t, http.StatusForbidden, w.Code)
		var got agenttrace.Event
		rec.Update(func(ev *agenttrace.Event) { got = *ev })
		return agenttrace.From(ctx), got
	}
	_, ev := refuse(9)
	assert.Equal(t, authidentity.ErrAgentSuspended, refusalOf(&ev))
	assert.EqualValues(t, 9, ev.Identity.AppID)
	require.NotNil(t, ev.Identity.Context)
	assert.Equal(t, authidentity.CredentialAppSecret, ev.Identity.Context.CredentialType)
	rec, _ := refuse(10)
	assert.Nil(t, rec, "tracing off: the capture is discarded")
}

// The LLM an /ai/ call falls over to refuses the caller on the inner hop:
// the outer call, which answers the client, is the refused request. It is
// recorded as one, without the prompt the bridge holds, and the client sees
// no trace of the hand-over.
func TestIdentityRefusal_OnInnerHop(t *testing.T) {
	checkEnforcer(t)
	for name, body := range map[string]string{"buffered": failoverChatBody, "stream": failoverStreamBody} {
		t.Run(name, func(t *testing.T) {
			sink := withCapture(t)
			h := newFailoverHarness(t, serveStatus(503), serveOpenAIText("never"), func(_, fallback *models.LLM) {
				fallback.IdentityRequirements.MinAssurance = "delegated"
			})
			resp, answer := h.post("/ai/primary/v1/chat/completions", body)
			require.Equal(t, http.StatusForbidden, resp.StatusCode, string(answer))
			assert.Empty(t, resp.Header.Get(hdrInternalRefusal))

			var evs []*agenttrace.Event
			require.Eventually(t, func() bool { evs = sink.llmEvents(); return len(evs) == 3 }, 5*time.Second, 10*time.Millisecond)
			refused := 0
			for _, ev := range evs {
				if ev.AttemptOf.IsZero() {
					assert.Equal(t, authidentity.ErrInsufficientIdentityAssurance, refusalOf(ev), "the outer call")
				}
				if refusalOf(ev) == "" {
					continue
				}
				refused++
				assertNoContent(t, ev)
				assert.Equal(t, authidentity.ErrInsufficientIdentityAssurance, ev.ErrorType)
				assert.Equal(t, uintString(h.fallback.ID), ev.Resource.ID)
				assert.Equal(t, h.app.ID, ev.Identity.AppID)
			}
			assert.Equal(t, 2, refused, "the outer call and the refused rung; the primary's rung was allowed")
		})
	}
}

// The inner hop passes a vendor's response headers on, so a vendor can send
// the refusal marker itself. It fakes no refusal, whether its error ends the
// call or another LLM then serves it, and the content is kept.
func TestIdentityRefusal_VendorCannotFakeOne(t *testing.T) {
	checkEnforcer(t)
	for _, marker := range []string{"agent_suspended", "x agent_suspended", " agent_suspended"} {
		faker := func(status int) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				w.Header()[hdrInternalRefusal] = []string{marker}
				serveStatus(status)(w, r)
			}
		}
		for vendor, want := range map[int]int{400: 400, 401: 0, 403: 0, 503: 200} {
			for name, body := range map[string]string{"buffered": failoverChatBody, "stream": failoverStreamBody} {
				t.Run(fmt.Sprintf("%q/%d/%s", marker, vendor, name), func(t *testing.T) {
					sink := withCapture(t)
					h := newFailoverHarness(t, faker(vendor), serveOpenAIText("served"), nil)
					app := &models.App{}
					require.NoError(t, h.db.First(app, h.app.ID).Error)
					app.Tracing.ContentMode = "full"
					require.NoError(t, h.db.Omit("Credential").Save(app).Error)
					resp, answer := h.post("/ai/primary/v1/chat/completions", body)
					if want != 0 {
						require.Equal(t, want, resp.StatusCode, string(answer))
					}
					hops := 2 // the client's request and the call to the vendor
					if vendor == 503 {
						hops = 3 // and the call to the next one
					}
					var evs []*agenttrace.Event
					require.Eventually(t, func() bool { evs = sink.llmEvents(); return len(evs) == hops }, 5*time.Second, 10*time.Millisecond)
					for _, ev := range evs {
						assert.Empty(t, refusalOf(ev))
						if ev.AttemptOf.IsZero() {
							assert.NotEmpty(t, ev.Raw, "the content is kept")
						}
					}
				})
			}
		}
	}
}

// A served request records no auth event, on either hop.
func TestIdentityRefusal_ServedHasNone(t *testing.T) {
	sink := withCapture(t)
	h := newFailoverHarness(t, serveOpenAIText("hello"), serveOpenAIText("never"), nil)
	resp, _ := h.post("/ai/primary/v1/chat/completions", failoverChatBody)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var evs []*agenttrace.Event
	require.Eventually(t, func() bool { evs = sink.llmEvents(); return len(evs) == 2 }, 5*time.Second, 10*time.Millisecond)
	for _, ev := range evs {
		assert.Empty(t, refusalOf(ev))
		assert.NotEmpty(t, ev.Raw, "content is captured as before")
	}
}
