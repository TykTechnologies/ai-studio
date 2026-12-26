package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/identityaudit"
	"github.com/TykTechnologies/midsommar/v2/pkg/requestid"
)

// TAS-119 (znqr.18): AuthHooks.IdentityDenied is told of assurance and
// delegation depth refusals, with who called and what for, and of nothing
// else. The answer to the client is the same with and without it.
func TestIdentityDeniedHook(t *testing.T) {
	checkEnforcer(t)
	cv := requirementsValidator()
	cv.p.llms["delegated"].ID = 3
	cv.p.llms["shallow"].ID = 4
	cv.p.datasources["docs"].ID = 5
	person := &authidentity.Principal{ID: "00u-alice", Issuer: "https://idp.example", Verification: authidentity.VerificationVerified}
	bot := &authidentity.Principal{ID: "bot-client", Verification: authidentity.VerificationVerified}
	declared := authidentity.IdentityContext{CredentialType: authidentity.CredentialAPIKey, AgentID: "7",
		Subject: &authidentity.Principal{ID: "says-alice", Verification: authidentity.VerificationAsserted},
		Actor:   &authidentity.Principal{ID: "says-bot", Verification: authidentity.VerificationDeclared}}
	key := authidentity.IdentityContext{CredentialType: authidentity.CredentialAPIKey, AgentID: "7"}
	nested := authidentity.IdentityContext{CredentialType: authidentity.CredentialJWT, AgentID: "7", UserID: 12, Subject: person, Actor: bot,
		PriorActors: []authidentity.Principal{{ID: "orchestrator"}}, TokenJTIHash: "jti-hash", SessionID: "session-1"}
	certified := nested
	certified.CredentialType, certified.Actor = authidentity.CredentialSVIDX509, &authidentity.Principal{Issuer: "spiffe://example.org", ID: "spiffe://example.org/bot", Verification: authidentity.VerificationVerified}

	for name, tc := range map[string]struct {
		path     string
		c        authidentity.IdentityContext
		agentMin authidentity.Assurance
		want     *identityaudit.Denial
	}{
		"assurance on an LLM": {"/llm/call/delegated", key, "", &identityaudit.Denial{
			Code: authidentity.ErrInsufficientIdentityAssurance, AppID: 7, AgentID: 7, ResourceType: "llm", ResourceID: 3}},
		"assurance on a route naming the LLM": {"/ai/delegated/v1/chat/completions", key, "", &identityaudit.Denial{
			Code: authidentity.ErrInsufficientIdentityAssurance, AppID: 7, AgentID: 7, ResourceType: "llm", ResourceID: 3}},
		"assurance on a datasource": {"/datasource/docs", key, "", &identityaudit.Denial{
			Code: authidentity.ErrInsufficientIdentityAssurance, AppID: 7, AgentID: 7, ResourceType: "datasource", ResourceID: 5}},
		"depth, with the subject and actor": {"/llm/call/shallow", nested, "", &identityaudit.Denial{
			Code: authidentity.ErrDelegationDepthExceeded, AppID: 7, AgentID: 7, UserID: 12, ActorID: "bot-client", SubjectID: "00u-alice",
			ActorVerification: "verified", SubjectVerification: "verified", SubjectIssuer: "https://idp.example", ResourceType: "llm", ResourceID: 4}},
		"a certificate's workload for a token's user": {"/llm/call/shallow", certified, "", &identityaudit.Denial{
			Code: authidentity.ErrDelegationDepthExceeded, AppID: 7, AgentID: 7, UserID: 12, ActorID: "spiffe://example.org/bot", ActorIssuer: "spiffe://example.org", SubjectID: "00u-alice",
			ActorVerification: "verified", SubjectVerification: "verified", SubjectIssuer: "https://idp.example", ResourceType: "llm", ResourceID: 4}},
		"identities the caller stated": {"/llm/call/delegated", declared, "", &identityaudit.Denial{
			Code: authidentity.ErrInsufficientIdentityAssurance, AppID: 7, AgentID: 7, ActorID: "says-bot", ActorVerification: "declared",
			SubjectID: "says-alice", SubjectVerification: "asserted", ResourceType: "llm", ResourceID: 3}},
		"the agent's minimum on a slug that does not exist": {"/llm/call/made-up", key, authidentity.AssuranceJWT, &identityaudit.Denial{
			Code: authidentity.ErrInsufficientIdentityAssurance, AppID: 7, AgentID: 7}},
		"a missing subject is not audited": {"/llm/call/human", key, "", nil},
		"a step-up is not audited":         {"/llm/call/stepup", key, "", nil},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(hooks *AuthHooks) *httptest.ResponseRecorder {
				cv.authHooks = hooks
				r := requestAs(tc.path, tc.c, tc.agentMin)
				r = r.WithContext(requestid.WithID(r.Context(), "tyai_1", ""))
				w := httptest.NewRecorder()
				require.True(t, cv.enforceIdentityRequirements(w, r))
				return w
			}
			var got []identityaudit.Denial
			w := run(&AuthHooks{IdentityDenied: func(d identityaudit.Denial) { got = append(got, d) }})
			plain := run(nil)
			assert.Equal(t, plain.Code, w.Code)
			assert.Equal(t, plain.Body.String(), w.Body.String())
			if tc.want == nil {
				assert.Empty(t, got)
				return
			}
			require.Len(t, got, 1)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.NotEmpty(t, got[0].Detail)
			assert.Equal(t, "tyai_1", got[0].RequestID)
			got[0].Detail, got[0].RequestID = "", ""
			assert.Equal(t, *tc.want, got[0])
		})
	}
}
