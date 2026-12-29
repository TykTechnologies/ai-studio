package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

const (
	claudeMessages = "/x/claude-code/v1/messages?beta=true"
	claudeModels   = "/x/claude-code/v1/models?limit=1000"
)

func claudeBody(model string) string {
	return `{"model":"` + model + `","max_tokens":16,"messages":[{"role":"user","content":"a < b"}]}`
}

func serveAnthropicText(text string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-5","content":[{"type":"text","text":"` + text +
			`"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":6,"output_tokens":5}}`))
	}
}

// ingressHarness is a Microgateway's proxy with two Anthropic LLMs, primary
// and fallback; the App holds only the primary.
func ingressHarness(t *testing.T, mutate func(primary, fallback *models.LLM)) *failoverHarness {
	t.Helper()
	h := newFailoverHarness(t, serveAnthropicText("primary"), serveAnthropicText("fallback"), func(primary, fallback *models.LLM) {
		for _, l := range []*models.LLM{primary, fallback} {
			l.Vendor, l.DefaultModel = models.ANTHROPIC, "claude-opus-5-5"
		}
		primary.Failover = models.LLMFailover{}
		if mutate != nil {
			mutate(primary, fallback)
		}
	})
	// As New does for a Microgateway's config.
	h.proxy.credValidator.signInTokensOnLLMRoutes = true
	return h
}

// grantFallback gives the App the second LLM too.
func (h *failoverHarness) grantFallback() {
	h.t.Helper()
	require.NoError(h.t, h.app.AddLLM(h.db, h.fallback))
}

// asSignedIn is r as signInIngress hands it on for token at.
func (h *failoverHarness) asSignedIn(r *http.Request, at *models.AccessToken) *http.Request {
	h.t.Helper()
	app, err := h.proxy.signInApp(at)
	require.NoError(h.t, err)
	return r.WithContext(context.WithValue(r.Context(), signInLookupKey{}, &signInLookup{token: at, app: app}))
}

func anthropicErrorMessage(t *testing.T, body []byte) string {
	t.Helper()
	var e struct {
		Type  string `json:"type"`
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(body, &e), "%s", body)
	assert.Equal(t, "error", e.Type)
	return e.Error.Message
}

// Claude Code's own request after a gateway login reaches the App's one
// matching LLM, and is recorded as the signed-in user's, like a request to
// that LLM's endpoint.
func TestSignInIngress_Messages(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, at := h.issueSignInToken()

	resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), append(signInBearer(token),
		"X-Claude-Code-Managed-Settings-Checksum", "sha256:ab", "Anthropic-Version", "2023-06-01")...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), "primary")
	calls := h.primaryVendor.calls()
	require.Len(t, calls, 1)

	var recs []models.LLMChatRecord
	require.Eventually(t, func() bool {
		recs = nil
		return h.db.Where("app_id = ?", h.app.ID).Find(&recs).Error == nil && len(recs) == 1
	}, 5*time.Second, 50*time.Millisecond)
	assert.Equal(t, h.primary.ID, recs[0].LLMID)
	require.NotNil(t, recs[0].AnalyticsIdentity.IdentityUserID)
	assert.Equal(t, at.UserID, *recs[0].AnalyticsIdentity.IdentityUserID)
	assert.Equal(t, models.AgentTypeClaudeCode, recs[0].AnalyticsIdentity.AgentTypeID)
}

// The LLM is chosen by the model among those the App holds; a choice the
// gateway cannot make is refused with what to do about it.
func TestSignInIngress_ChoosesTheLLM(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, func(primary, fallback *models.LLM) {
		primary.AllowedModels = []string{"claude-opus-.*", "claude-shared"}
		fallback.AllowedModels = []string{"claude-haiku-.*", "claude-shared"}
	})
	token, _ := h.issueSignInToken()
	auth := signInBearer(token)

	resp, body := h.post(claudeMessages, claudeBody("claude-haiku-4-5"), auth...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "only an LLM the App does not hold serves it: %s", body)
	assert.NotContains(t, string(body), "fallback", "an LLM the App does not hold is not named")
	assert.Contains(t, anthropicErrorMessage(t, body), "claude-haiku-4-5")
	resp, body = h.post(claudeMessages, claudeBody("fallback/claude-haiku-4-5"), auth...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "naming it does not grant it: %s", body)

	h.grantFallback()
	resp, body = h.post(claudeMessages, claudeBody("claude-haiku-4-5"), auth...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), "fallback")

	before := len(h.primaryVendor.calls()) + len(h.fallbackVendor.calls())
	resp, body = h.post(claudeMessages, claudeBody("claude-shared"), auth...)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "two LLMs serve it: %s", body)
	assert.Contains(t, anthropicErrorMessage(t, body), "fallback/claude-shared, primary/claude-shared")
	resp, body = h.post(claudeMessages, claudeBody("primary/claude-haiku-4-5"), auth...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the named LLM does not allow it: %s", body)
	for _, bad := range []string{`{"messages":[]}`, `{"model":7}`, `not json`} {
		resp, body = h.post(claudeMessages, bad, auth...)
		assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s: %s", bad, body)
	}
	assert.Equal(t, before, len(h.primaryVendor.calls())+len(h.fallbackVendor.calls()), "no refused request reaches a vendor")

	resp, body = h.post(claudeMessages, claudeBody("fallback/claude-shared"), auth...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), "fallback")
	calls := h.fallbackVendor.calls()
	var sent struct {
		Model    string `json:"model"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	require.NoError(t, json.Unmarshal(calls[len(calls)-1].Body, &sent))
	assert.Equal(t, "claude-shared", sent.Model, "the vendor gets its own model name")
	assert.Equal(t, "a < b", sent.Messages[0].Content)
}

// The model list names every model as POST .../v1/messages takes it: bare
// when one LLM serves it, "slug/model" when several do. Patterns are not
// models.
func TestSignInIngress_Models(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, func(primary, fallback *models.LLM) {
		primary.AllowedModels = []string{"claude-opus-5-5", "claude-sonnet-.*"}
		fallback.AllowedModels = []string{"claude-opus-5-5", "claude-haiku-4-5"}
	})
	token, _ := h.issueSignInToken()
	list := func() []string {
		resp, body := h.getWith(claudeModels, signInBearer(token)...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
		var got AnthropicModelListResponse
		require.NoError(t, json.Unmarshal(body, &got), "%s", body)
		ids := []string{}
		for _, m := range got.Data {
			ids = append(ids, m.ID)
		}
		return ids
	}
	assert.Equal(t, []string{"claude-opus-5-5"}, list())
	h.grantFallback()
	ids := list()
	assert.Equal(t, []string{"fallback/claude-opus-5-5", "claude-haiku-4-5", "primary/claude-opus-5-5"}, ids)
	for _, id := range ids {
		resp, body := h.post(claudeMessages, claudeBody(id), signInBearer(token)...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "listed %s: %s", id, body)
	}
}

// The list leaves out what the acting agent does not hold (znqr.307): a call
// to it would be refused.
func TestSignInIngress_ModelsOfTheActingAgent(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, func(primary, fallback *models.LLM) {
		primary.AllowedModels = []string{"claude-opus-5-5"}
		fallback.AllowedModels = []string{"claude-haiku-4-5"}
	})
	h.grantFallback()
	token, _ := h.issueSignInToken()
	agent := &models.App{Name: "acting agent", UserID: h.app.UserID, IsActive: true, LLMs: []models.LLM{*h.fallback}}
	require.NoError(t, h.db.Create(agent).Error)
	hooks := AuthHooks{}
	if h.proxy.credValidator.authHooks != nil {
		hooks = *h.proxy.credValidator.authHooks
	}
	hooks.ResolveAgent = func(_ *http.Request, id *AuthIdentity) error {
		id.AgentID = strconv.FormatUint(uint64(agent.ID), 10)
		return nil
	}
	h.proxy.credValidator.SetAuthHooks(&hooks)

	resp, body := h.getWith(claudeModels, signInBearer(token)...)
	require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	assert.Contains(t, string(body), "claude-haiku-4-5")
	assert.NotContains(t, string(body), "claude-opus-5-5")
	resp, body = h.post(claudeMessages, claudeBody("claude-haiku-4-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
	resp, body = h.post(claudeMessages, claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s", body)
}

// A Bedrock LLM is served through the Anthropic bridge.
func TestSignInIngress_BedrockGoesThroughTheBridge(t *testing.T) {
	t.Parallel()
	const model = "us.anthropic.claude-opus-5-5-v1:0"
	conf := &models.LLM{Vendor: models.BEDROCK, SelectableModels: []string{model}}
	assert.True(t, servesMessagesModel(conf, model))
	assert.False(t, servesMessagesModel(conf, "claude-opus-5-5"), "only a selectable model, exactly")
	conf = &models.LLM{Vendor: models.BEDROCK, DefaultModel: model}
	assert.True(t, servesMessagesModel(conf, "claude-opus-5-5"), "the bridge answers any name with its default")
	assert.Equal(t, []string{model}, messagesModels(conf))
	assert.False(t, servesMessagesModel(&models.LLM{Vendor: models.BEDROCK}, "claude-opus-5-5"), "no default model")

	h := ingressHarness(t, func(primary, _ *models.LLM) {
		primary.Vendor, primary.DefaultModel, primary.SelectableModels = models.BEDROCK, model, []string{model}
	})
	_, at := h.issueSignInToken()
	r, err := http.NewRequest(http.MethodPost, claudeMessages, strings.NewReader(claudeBody(model)))
	require.NoError(t, err)
	r = h.asSignedIn(r, at)
	require.Nil(t, h.proxy.routeSignInMessages(r))
	assert.Equal(t, "/anthropic/primary/v1/messages", r.URL.Path)
	assert.Equal(t, "beta=true", r.URL.RawQuery)
}

// A Bedrock LLM without selectable models answers any model name with its
// default model, so it is routed to only when no other LLM of the App serves
// the model, or by name. The model list agrees: every name in it is taken,
// and by the LLM it stands for.
func TestSignInIngress_BedrockThatAnswersAnyModel(t *testing.T) {
	t.Parallel()
	const bedrockModel = "us.anthropic.claude-opus-5-5-v1:0"
	anyModel := func(l *models.LLM) {
		l.Vendor, l.DefaultModel, l.SelectableModels, l.AllowedModels = models.BEDROCK, bedrockModel, nil, nil
	}
	route := func(t *testing.T, h *failoverHarness, at *models.AccessToken, model string) (string, *ingressRefusal) {
		t.Helper()
		r, err := http.NewRequest(http.MethodPost, claudeMessages, strings.NewReader(claudeBody(model)))
		require.NoError(t, err)
		r = h.asSignedIn(r, at)
		refusal := h.proxy.routeSignInMessages(r)
		return r.URL.Path, refusal
	}
	list := func(t *testing.T, h *failoverHarness, token string) []string {
		t.Helper()
		resp, body := h.getWith(claudeModels, signInBearer(token)...)
		require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)
		var got AnthropicModelListResponse
		require.NoError(t, json.Unmarshal(body, &got), "%s", body)
		ids := []string{}
		for _, m := range got.Data {
			ids = append(ids, m.ID)
		}
		return ids
	}
	const anthropicPath, bedrockPath = "/llm/call/primary/v1/messages", "/anthropic/fallback/v1/messages"

	t.Run("next to an Anthropic LLM", func(t *testing.T) {
		t.Parallel()
		h := ingressHarness(t, func(primary, fallback *models.LLM) {
			primary.AllowedModels = []string{"^claude-opus-5-5$"}
			anyModel(fallback)
		})
		h.grantFallback()
		token, at := h.issueSignInToken()
		for model, want := range map[string]string{
			"claude-opus-5-5":          anthropicPath,
			"claude-haiku-4-5":         bedrockPath, // only the Bedrock LLM answers it
			bedrockModel:               bedrockPath,
			"fallback/claude-opus-5-5": bedrockPath,
			"primary/claude-opus-5-5":  anthropicPath,
		} {
			path, refusal := route(t, h, at, model)
			require.Nil(t, refusal, "%s: %+v", model, refusal)
			assert.Equal(t, want, path, model)
		}
		assert.Equal(t, []string{bedrockModel, "claude-opus-5-5"}, list(t, h, token))

		// The Anthropic LLM takes no sign-in tokens: it cannot serve this.
		h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: func(_ *http.Request, target AuthTarget, _ string) TokenAuthResult {
			if target.Slug == "primary" {
				return TokenAuthResult{Outcome: TokenAuthRefused}
			}
			return TokenAuthResult{Outcome: TokenAuthOff}
		}})
		path, refusal := route(t, h, at, "claude-opus-5-5")
		require.Nil(t, refusal, "%+v", refusal)
		assert.Equal(t, bedrockPath, path)
	})
	t.Run("next to an Anthropic LLM that allows every model", func(t *testing.T) {
		t.Parallel()
		h := ingressHarness(t, func(_, fallback *models.LLM) { anyModel(fallback) })
		h.grantFallback()
		token, at := h.issueSignInToken()
		path, refusal := route(t, h, at, "claude-haiku-4-5")
		require.Nil(t, refusal, "%+v", refusal)
		assert.Equal(t, anthropicPath, path)
		ids := list(t, h, token)
		assert.Equal(t, []string{"fallback/" + bedrockModel, "claude-opus-5-5"}, ids, "by its bare name the Bedrock model would go to the Anthropic LLM")
		path, refusal = route(t, h, at, ids[0])
		require.Nil(t, refusal, "%+v", refusal)
		assert.Equal(t, bedrockPath, path)
	})
	t.Run("alone", func(t *testing.T) {
		t.Parallel()
		h := ingressHarness(t, func(primary, _ *models.LLM) { anyModel(primary) })
		token, at := h.issueSignInToken()
		for _, model := range []string{"claude-opus-5-5", "no-such-model", "arn:aws:bedrock:eu-west-1:1:inference-profile/eu.claude"} {
			path, refusal := route(t, h, at, model)
			require.Nil(t, refusal, "%s: %+v", model, refusal)
			assert.Equal(t, "/anthropic/primary/v1/messages", path, model)
		}
		assert.Equal(t, []string{bedrockModel}, list(t, h, token))
	})
	t.Run("two of them", func(t *testing.T) {
		t.Parallel()
		h := ingressHarness(t, func(primary, fallback *models.LLM) { anyModel(primary); anyModel(fallback) })
		h.grantFallback()
		token, at := h.issueSignInToken()
		_, refusal := route(t, h, at, "claude-opus-5-5")
		require.NotNil(t, refusal)
		assert.Equal(t, http.StatusBadRequest, refusal.status)
		assert.Contains(t, refusal.message, "fallback/claude-opus-5-5, primary/claude-opus-5-5")
		assert.Equal(t, []string{"fallback/" + bedrockModel, "primary/" + bedrockModel}, list(t, h, token))
	})
}

// A prefix that names no LLM of the App is part of the model's own name: the
// request goes on as it was sent.
func TestSignInIngress_ModelNameWithASlash(t *testing.T) {
	t.Parallel()
	const arn = "arn:aws:bedrock:eu-west-1:1:inference-profile/eu.anthropic.claude"
	h := ingressHarness(t, func(primary, _ *models.LLM) {
		primary.Vendor, primary.DefaultModel, primary.SelectableModels = models.BEDROCK, arn, []string{arn}
	})
	_, at := h.issueSignInToken()
	for sent, want := range map[string]string{arn: arn, "primary/" + arn: arn} {
		r, err := http.NewRequest(http.MethodPost, claudeMessages, strings.NewReader(claudeBody(sent)))
		require.NoError(t, err)
		r = h.asSignedIn(r, at)
		require.Nil(t, h.proxy.routeSignInMessages(r), sent)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		assert.JSONEq(t, claudeBody(want), string(body), sent)
	}
}

// Only a sign-in token of the path's agent type is served; every other
// credential gets the same 401, and Studio's embedded gateway has no such
// path.
func TestSignInIngress_Refusals(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, at := h.issueSignInToken()
	codex, _ := h.issueOAuthToken(models.SignInClientID(models.AgentTypeCodex), oauthscope.LLM)
	grok, _ := h.issueOAuthToken(models.SignInClientID(models.AgentTypeGrokBuild), oauthscope.LLM)

	for name, bearer := range map[string]string{"another agent type": codex, "Grok Build": grok, "an App key": h.apiKey, "unknown": "nope"} {
		for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
			resp, body := h.send(req[0], req[1], claudeBody("claude-opus-5-5"), signInBearer(bearer)...)
			assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s: %s", name, body)
			assert.Contains(t, string(body), invalidBearerMessage, name)
		}
	}
	resp, _ := h.send("POST", "/x/grok-build/v1/messages", claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "Claude Code's token on Grok Build's path")
	resp, _ = h.send("POST", claudeMessages, claudeBody("claude-opus-5-5"))
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "no credential")
	resp, _ = h.send("POST", claudeMessages, claudeBody("claude-opus-5-5"), "X-Api-Key", token)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a sign-in token is a bearer")

	for _, path := range []string{"/x/nope/v1/messages", "/x/claude_code/v1/messages", "/x/claude-code/v1/messages/batches", "/x/"} {
		resp, body := h.post(path, claudeBody("claude-opus-5-5"), signInBearer(token)...)
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, "%s: %s", path, body)
	}
	for _, path := range []string{"/x/claude-code/managed/settings", "/x/claude-code/oauth/token", "/x/claude-code"} {
		resp, body := h.getWith(path, signInBearer(token)...)
		assert.Equal(t, http.StatusMisdirectedRequest, resp.StatusCode, "Studio's path is never a 404 here: %s: %s", path, body)
	}
	resp, _ = h.send("GET", claudeMessages, "", signInBearer(token)...)
	assert.Equal(t, http.StatusMethodNotAllowed, resp.StatusCode)

	// Authentication still decides: an inactive App is refused as such,
	// also where the ingress itself could not route the request.
	require.NoError(t, h.db.Model(&models.App{}).Where("id = ?", h.app.ID).Update("is_active", false).Error)
	for _, b := range []string{claudeBody("claude-opus-5-5"), `{}`} {
		resp, body := h.post(claudeMessages, b, signInBearer(token)...)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s", body)
		assert.Contains(t, string(body), "app is inactive")
	}
	require.NoError(t, h.db.Delete(at).Error)
	resp, _ = h.post(claudeMessages, claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "a revoked token")
	assert.Empty(t, h.primaryVendor.calls())
}

func TestSignInIngress_NotOnTheEmbeddedGateway(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveAnthropicText("primary"), serveAnthropicText("never"), func(primary, _ *models.LLM) {
		primary.Vendor, primary.Failover = models.ANTHROPIC, models.LLMFailover{}
	})
	token, _ := h.issueSignInToken()
	resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s", body)
	// The ingress would answer 421 here.
	resp, body = h.getWith("/x/claude-code/managed/settings", signInBearer(token)...)
	assert.NotEqual(t, http.StatusMisdirectedRequest, resp.StatusCode, "%s", body)
	assert.Empty(t, h.primaryVendor.calls())
}

// tokenLookupService fails the token lookup as told.
type tokenLookupService struct {
	services.ServiceInterface
	err error
}

func (s *tokenLookupService) GetValidAccessTokenByToken(token string) (*models.AccessToken, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.ServiceInterface.GetValidAccessTokenByToken(token)
}

// A token this gateway does not hold while the control plane cannot be asked
// is a retryable 503: on a 401 the agent asks its user to sign in again.
func TestSignInIngress_TokenCannotBeChecked(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	svc := &tokenLookupService{ServiceInterface: h.proxy.gatewayService, err: fmt.Errorf("%w: control plane down", services.ErrCredentialCheckUnavailable)}
	h.proxy.gatewayService = svc
	for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
		resp, body := h.send(req[0], req[1], claudeBody("claude-opus-5-5"), signInBearer(token)...)
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s: %s", req[1], body)
		assert.NotEmpty(t, resp.Header.Get("Retry-After"))
		assert.Empty(t, resp.Header.Get("WWW-Authenticate"))
		anthropicErrorMessage(t, body)
	}
	svc.err = errors.New("no such token")
	resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "%s", body)
	assert.Empty(t, h.primaryVendor.calls())
}

// appReadService fails the App read when told to.
type appReadService struct {
	services.ServiceInterface
	err error
}

func (s *appReadService) GetAppByID(id uint) (*models.App, error) {
	if s.err != nil {
		return nil, s.err
	}
	return s.ServiceInterface.GetAppByID(id)
}

// An App that cannot be read is a retryable 503 on both routes, not a
// refusal of the model or the login; one that is gone is a refusal.
func TestSignInIngress_AppCannotBeRead(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	svc := &appReadService{ServiceInterface: h.proxy.gatewayService}
	h.proxy.gatewayService, h.proxy.credValidator.service = svc, svc
	both := func(check func(resp *http.Response, body []byte, path string)) {
		t.Helper()
		for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
			resp, body := h.send(req[0], req[1], claudeBody("claude-opus-5-5"), signInBearer(token)...)
			check(resp, body, req[1])
		}
	}
	svc.err = errors.New("database is locked")
	both(func(resp *http.Response, body []byte, path string) {
		assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s: %s", path, body)
		assert.NotEmpty(t, resp.Header.Get("Retry-After"), path)
		assert.Empty(t, resp.Header.Get("WWW-Authenticate"), path)
		anthropicErrorMessage(t, body)
	})
	assert.Empty(t, h.primaryVendor.calls())
	svc.err = nil
	both(func(resp *http.Response, body []byte, path string) {
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, body)
	})

	require.NoError(t, h.db.Delete(&models.App{}, h.app.ID).Error)
	both(func(resp *http.Response, body []byte, path string) {
		assert.Equal(t, http.StatusUnauthorized, resp.StatusCode, "the App is gone: %s: %s", path, body)
	})
	assert.Len(t, h.primaryVendor.calls(), 1)
}

// An LLM whose endpoint refuses every sign-in token is neither routed to nor
// listed, whether auth plugins or token auth without App keys close it.
func TestSignInIngress_EndpointsClosedToSignInTokens(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	h.grantFallback()
	token, _ := h.issueSignInToken()
	auth := signInBearer(token)
	plugins := newFakeAuthPlugins()
	set := func(attached func(AuthTarget) (bool, error), outcome func(AuthTarget) TokenAuthOutcome) {
		h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: plugins.hook, AuthPluginsAttached: attached,
			TokenAuth: func(_ *http.Request, target AuthTarget, _ string) TokenAuthResult {
				return TokenAuthResult{Outcome: outcome(target)}
			}})
	}
	closed := func(slugs ...string) func(AuthTarget) (bool, error) {
		return func(target AuthTarget) (bool, error) { return slices.Contains(slugs, target.Slug), nil }
	}
	always := func(o TokenAuthOutcome) func(AuthTarget) TokenAuthOutcome {
		return func(AuthTarget) TokenAuthOutcome { return o }
	}
	fallbackIs := func(o TokenAuthOutcome) func(AuthTarget) TokenAuthOutcome {
		return func(target AuthTarget) TokenAuthOutcome {
			if target.Slug == "fallback" {
				return o
			}
			return TokenAuthOff
		}
	}

	for name, hooks := range map[string]struct {
		attached func(AuthTarget) (bool, error)
		outcome  func(AuthTarget) TokenAuthOutcome
	}{
		"auth plugins":                {closed("fallback"), always(TokenAuthOff)},
		"token auth without App keys": {closed(), fallbackIs(TokenAuthRefused)},
	} {
		set(hooks.attached, hooks.outcome)
		before := len(h.primaryVendor.calls())
		resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), auth...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, body)
		assert.Len(t, h.primaryVendor.calls(), before+1, name)
		resp, body = h.getWith(claudeModels, auth...)
		assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", name, body)
		assert.Contains(t, string(body), `"claude-opus-5-5"`, name)
		assert.NotContains(t, string(body), "fallback", name)
		resp, body = h.post(claudeMessages, claudeBody("fallback/claude-opus-5-5"), auth...)
		assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", name, body)
		assert.Contains(t, anthropicErrorMessage(t, body), "does not accept sign-in tokens", name)
	}

	// Token auth that also takes App keys lets sign-in tokens in.
	set(closed(), always(TokenAuthAppKeys))
	resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), auth...)
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode, "two open LLMs: %s", body)

	// Both closed: a refusal of the model, never of the login.
	set(closed("primary", "fallback"), always(TokenAuthOff))
	resp, body = h.post(claudeMessages, claudeBody("claude-opus-5-5"), auth...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s", body)

	// Settings that cannot be read are a 503, not an LLM less.
	unreadable := func(AuthTarget) (bool, error) { return false, errors.New("registry down") }
	for name, f := range map[string]func(){
		"auth plugins": func() { set(unreadable, always(TokenAuthOff)) },
		"token auth":   func() { set(closed(), fallbackIs(TokenAuthUnavailable)) },
	} {
		f()
		for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
			resp, body = h.send(req[0], req[1], claudeBody("claude-opus-5-5"), auth...)
			assert.Equal(t, http.StatusServiceUnavailable, resp.StatusCode, "%s %s: %s", name, req[1], body)
		}
	}
	assert.Empty(t, h.fallbackVendor.calls())
	assert.Zero(t, plugins.callCount(), "the plugins never see the sign-in token")
}

// recordedLookups is a service that records the bearers looked up.
type recordedLookups struct {
	services.ServiceInterface
	bearers []string
}

func (s *recordedLookups) GetValidAccessTokenByToken(token string) (*models.AccessToken, error) {
	s.bearers = append(s.bearers, token)
	return s.ServiceInterface.GetValidAccessTokenByToken(token)
}

// Authentication uses the token the ingress read only for the bearer it
// read: when a pre-auth hook changes the Authorization header, the new one
// is looked up and decides.
func TestSignInIngress_ChangedBearerIsLookedUp(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	codex, _ := h.issueOAuthToken(models.SignInClientID(models.AgentTypeCodex), oauthscope.LLM)
	validator := &recordedLookups{ServiceInterface: h.proxy.credValidator.service}
	h.proxy.credValidator.service = validator
	sent := ""
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PreAuth: func(_ http.ResponseWriter, r *http.Request) bool {
		r.Header.Set("Authorization", "Bearer "+sent)
		return false
	}})
	unknown := services.AccessTokenPrefix + "0"
	for _, tc := range []struct {
		name, bearer string
		lookups      []string
		status       int
	}{
		{"unchanged", token, nil, http.StatusOK},
		{"another valid token", codex, []string{codex}, http.StatusOK},
		{"an unknown token", unknown, []string{unknown}, http.StatusUnauthorized},
	} {
		for _, req := range [][2]string{{"POST", claudeMessages}, {"GET", claudeModels}} {
			sent, validator.bearers = tc.bearer, nil
			resp, body := h.send(req[0], req[1], claudeBody("claude-opus-5-5"), signInBearer(token)...)
			assert.Equal(t, tc.status, resp.StatusCode, "%s: %s: %s", tc.name, req[1], body)
			assert.Equal(t, tc.lookups, validator.bearers, "%s: %s", tc.name, req[1])
		}
	}
	assert.Len(t, h.primaryVendor.calls(), 2)
}

// So is its App: a replaced token of another App is served for that App,
// never for the one the ingress read.
func TestSignInIngress_ChangedBearerOfAnotherApp(t *testing.T) {
	t.Parallel()
	h := ingressHarness(t, nil)
	token, _ := h.issueSignInToken()
	other := &models.App{Name: "Other", UserID: h.app.UserID, IsActive: true}
	require.NoError(t, h.db.Create(other).Error)
	require.NoError(t, other.AddLLM(h.db, h.fallback))
	replacement, at := h.issueSignInToken()
	require.NoError(t, h.db.Model(at).Update("app_id", other.ID).Error)
	h.proxy.credValidator.SetAuthHooks(&AuthHooks{PreAuth: func(_ http.ResponseWriter, r *http.Request) bool {
		r.Header.Set("Authorization", "Bearer "+replacement)
		return false
	}})
	resp, body := h.post(claudeMessages, claudeBody("claude-opus-5-5"), signInBearer(token)...)
	assert.Equal(t, http.StatusForbidden, resp.StatusCode, "the other App does not hold the routed LLM: %s", body)
	assert.Empty(t, h.primaryVendor.calls())
}
