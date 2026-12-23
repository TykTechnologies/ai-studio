package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity/identityspan"
)

func identityAttrs(kvs []attribute.KeyValue) map[string]attribute.Value {
	out := map[string]attribute.Value{}
	for _, kv := range kvs {
		out[string(kv.Key)] = kv.Value
	}
	return out
}

// tokenIdentityFixture is a delegated token request: a verified subject, an
// actor and a client.
func tokenIdentityFixture() *AuthIdentity {
	id := &AuthIdentity{Method: AuthMethodToken}
	id.AppID = 42
	id.UserID = 118
	id.CredentialType = authidentity.CredentialJWT
	id.Subject = &authidentity.Principal{Issuer: "https://idp.example", ID: "alice", Verification: authidentity.VerificationVerified}
	id.Actor = &authidentity.Principal{Issuer: "https://idp.example", ID: "support-bot", Verification: authidentity.VerificationVerified}
	id.Client = &authidentity.Client{ID: "chat-ui"}
	id.SessionID = "sess-1"
	return id
}

// The LLM hop span carries the authenticated request's identity (contract
// section 8) and the allow decision.
func TestStartProxySpan_IdentityAttributes(t *testing.T) {
	recorder := withSpanRecorder(t)
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	r = r.WithContext(WithAuthIdentity(r.Context(), tokenIdentityFixture()))

	_, span := startProxySpan(r, llm)
	endProxySpan(span, http.StatusOK)

	spans := recorder.Ended()
	require.Len(t, spans, 1)
	got := identityAttrs(spans[0].Attributes())
	assert.Equal(t, "allow", got[identityspan.AttrDecision].AsString())
	assert.Equal(t, "support-bot", got[identityspan.AttrActorID].AsString())
	assert.Equal(t, "chat-ui", got[identityspan.AttrClientID].AsString())
	assert.Equal(t, "delegated", got[identityspan.AttrAssurance].AsString())
	assert.Equal(t, "on_behalf_of", got[identityspan.AttrDelegationMode].AsString())
	assert.Equal(t, "118", got[identityspan.AttrIdentityUserID].AsString())
	assert.Equal(t, "42", got[identityspan.AttrAppID].AsString())
	assert.Equal(t, "sess-1", got[identityspan.AttrConversationID].AsString())
	assert.Equal(t, "1", got[identityspan.AttrContractVersion].AsString())
	assert.EqualValues(t, 1, got[identityspan.AttrDelegationDepth].AsInt64())
	// The default policy is hashed, and this build registered no
	// pseudonymiser: no user.id (fail closed).
	assert.NotContains(t, got, identityspan.AttrUserID)
}

// An unauthenticated hop (a handler called directly with no identity) gets
// no identity attributes and no decision.
func TestStartProxySpan_NoIdentity(t *testing.T) {
	recorder := withSpanRecorder(t)
	llm := &models.LLM{Name: "OpenAI", Vendor: models.OPENAI, DefaultModel: "gpt-4o"}
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)

	_, span := startProxySpan(r, llm)
	endProxySpan(span, http.StatusOK)

	got := identityAttrs(recorder.Ended()[0].Attributes())
	assert.NotContains(t, got, identityspan.AttrDecision)
	assert.NotContains(t, got, identityspan.AttrContractVersion)
}

// respondIdentityError answers with the contract code only and records the
// refusal on the hop span opened before authentication.
func TestRespondIdentityError_RecordsDenyOnHopSpan(t *testing.T) {
	cases := []struct {
		code       string
		status     int
		challenged bool
	}{
		{authidentity.ErrAgentSuspended, http.StatusForbidden, false},
		{authidentity.ErrSubjectNotProvisioned, http.StatusForbidden, false},
		{authidentity.ErrInsufficientIdentityAssurance, http.StatusForbidden, false},
		{authidentity.ErrInvalidToken, http.StatusUnauthorized, true},
	}
	for _, tc := range cases {
		t.Run(tc.code, func(t *testing.T) {
			recorder := withSpanRecorder(t)
			r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
			r, st := beginHop(r, "")
			require.NotNil(t, st)
			r = r.WithContext(WithAuthIdentity(r.Context(), tokenIdentityFixture()))

			w := httptest.NewRecorder()
			respondIdentityError(w, r, authidentity.NewError(tc.code, "secret detail for the log"))
			finishHop(st, w.Code)

			assert.Equal(t, tc.status, w.Code)
			assert.NotContains(t, w.Body.String(), "secret detail")
			var body map[string]any
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			assert.Contains(t, w.Body.String(), tc.code)
			if tc.challenged {
				assert.Equal(t, bearerChallenge()+`, error="invalid_token"`, w.Header().Get("WWW-Authenticate"))
			} else {
				assert.Empty(t, w.Header().Get("WWW-Authenticate"))
			}

			spans := recorder.Ended()
			require.Len(t, spans, 1)
			assert.Equal(t, spanRequest, spans[0].Name())
			got := identityAttrs(spans[0].Attributes())
			assert.Equal(t, "deny", got[identityspan.AttrDecision].AsString())
			assert.Equal(t, tc.code, got[identityspan.AttrDenyReason].AsString())
			assert.Equal(t, "support-bot", got[identityspan.AttrActorID].AsString())
			for k, v := range got {
				assert.NotContains(t, v.Emit(), "secret detail", k)
			}
		})
	}
}

// With no identity established yet (a token refused while validating), the
// span still records the refusal.
func TestRespondIdentityError_NoIdentity(t *testing.T) {
	recorder := withSpanRecorder(t)
	r := httptest.NewRequest(http.MethodPost, "/llm/rest/openai/v1/chat/completions", nil)
	r, st := beginHop(r, "")
	w := httptest.NewRecorder()
	respondIdentityError(w, r, authidentity.NewError(authidentity.ErrInvalidToken, "bad signature"))
	finishHop(st, w.Code)

	got := identityAttrs(recorder.Ended()[0].Attributes())
	assert.Equal(t, "deny", got[identityspan.AttrDecision].AsString())
	assert.Equal(t, "invalid_token", got[identityspan.AttrDenyReason].AsString())
	assert.NotContains(t, got, identityspan.AttrActorID)
}
