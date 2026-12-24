package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

// znqr.12: AuthHooks.ResolveAgent runs on an authenticated request; its
// refusal is answered with the contract code only.
func TestResolveAgentHook(t *testing.T) {
	request := func() *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/llm/rest/x/v1/chat/completions", nil)
		id := &AuthIdentity{Method: AuthMethodAppKey}
		id.AppID = 7
		return r.WithContext(WithAuthIdentity(r.Context(), id))
	}
	run := func(hook func(*http.Request, *AuthIdentity) error, r *http.Request) (*httptest.ResponseRecorder, bool) {
		cv := &CredentialValidator{authHooks: &AuthHooks{ResolveAgent: hook}}
		w := httptest.NewRecorder()
		return w, cv.resolveAgent(w, r)
	}

	t.Run("no hook", func(t *testing.T) {
		cv := &CredentialValidator{}
		assert.False(t, cv.resolveAgent(httptest.NewRecorder(), request()))
	})
	t.Run("no identity", func(t *testing.T) {
		called := false
		_, refused := run(func(*http.Request, *AuthIdentity) error { called = true; return nil },
			httptest.NewRequest(http.MethodGet, "/", nil))
		assert.False(t, refused)
		assert.False(t, called)
	})
	t.Run("resolved", func(t *testing.T) {
		r := request()
		_, refused := run(func(_ *http.Request, id *AuthIdentity) error { id.AgentID = "7"; return nil }, r)
		assert.False(t, refused)
		assert.Equal(t, "7", AuthIdentityFromContext(r.Context()).AgentID, "recorded on the request's identity")
	})
	t.Run("agent_suspended", func(t *testing.T) {
		w, refused := run(func(*http.Request, *AuthIdentity) error {
			return authidentity.NewError(authidentity.ErrAgentSuspended, "agent 7 suspended")
		}, request())
		require.True(t, refused)
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Empty(t, w.Header().Get("WWW-Authenticate"))
		var body ErrorResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		assert.Equal(t, authidentity.ErrAgentSuspended, body.Error)
		assert.NotContains(t, w.Body.String(), "agent 7", "the detail stays in the log")
	})
	t.Run("invalid_token", func(t *testing.T) {
		w, refused := run(func(*http.Request, *AuthIdentity) error {
			return authidentity.NewError(authidentity.ErrInvalidToken, "subject_is_agent")
		}, request())
		require.True(t, refused)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
		assert.Equal(t, bearerChallenge()+`, error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
		assert.NotContains(t, w.Body.String(), "subject_is_agent")
	})
	t.Run("not a refusal: 503", func(t *testing.T) {
		w, refused := run(func(*http.Request, *AuthIdentity) error { return errors.New("boom") }, request())
		require.True(t, refused)
		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
	})
}

// znqr.12: an agent type the hook resolves that differs from the declared
// one is marked on the auth span, and the resolved agent's name goes on the
// live span as tyk.identity.agent.name.
func TestResolveAgentHook_ConflictAndName(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })

	id := &AuthIdentity{Method: AuthMethodAppKey}
	id.AppID = 7
	ctx, span := tp.Tracer("test").Start(context.Background(), "auth")
	r := httptest.NewRequest(http.MethodPost, "/llm/call/x", nil).WithContext(WithAuthIdentity(ctx, id))
	cv := &CredentialValidator{authHooks: &AuthHooks{ResolveAgent: func(_ *http.Request, id *AuthIdentity) error {
		id.AgentID, id.AgentName, id.AgentTypeConflict = "7", "Support bot", true
		return nil
	}}}
	require.False(t, cv.resolveAgent(httptest.NewRecorder(), r))
	span.End()
	ended := rec.Ended()
	attrs := map[attribute.Key]attribute.Value{}
	for _, kv := range ended[len(ended)-1].Attributes() {
		attrs[kv.Key] = kv.Value
	}
	assert.True(t, attrs[identityspan.AttrAgentTypeConflict].AsBool())

	live := map[attribute.Key]string{}
	for _, kv := range liveSpanAttributes(r, &models.LLM{Vendor: models.OPENAI, DefaultModel: "gpt-4o"}) {
		live[kv.Key] = kv.Value.Emit()
	}
	assert.Equal(t, "7", live[identityspan.AttrAgentID])
	assert.Equal(t, "Support bot", live[identityspan.AttrAgentName])
}
