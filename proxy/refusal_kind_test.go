package proxy

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// A refused key and a refused token with the same error get the same status
// and code, the ones of its kind. The Microgateway's plugin endpoints run the
// same cases (TestPluginEndpoint_CredentialRefusal).
func TestClassifyRefusal_KeysAndTokensAnswerAlike(t *testing.T) {
	h := newFailoverHarness(t, serveOpenAIText("never"), serveOpenAIText("never"), noFailover)
	for _, tc := range []struct {
		name   string
		err    error
		kind   RefusalKind
		status int
		body   string
	}{
		{"project", fmt.Errorf("invalid token: %w", projects.ErrProjectArchived), RefusalProject, projects.ErrProjectArchived.Status, "project_archived"},
		{"check unavailable", fmt.Errorf("%w: app 7", services.ErrCredentialCheckUnavailable), RefusalCheckUnavailable, http.StatusServiceUnavailable, "credential_check_unavailable"},
		{"inactive App", fmt.Errorf("invalid token: %w", services.ErrAppInactive), RefusalAppInactive, http.StatusForbidden, services.AppInactiveMessage},
		{"suspended agent", fmt.Errorf("invalid token: %w", authidentity.NewError(authidentity.ErrAgentSuspended, "app 7")), RefusalIdentity, http.StatusForbidden, authidentity.ErrAgentSuspended},
		{"disabled user", authidentity.NewError(authidentity.ErrSubjectNotProvisioned, "user 42 is disabled"), RefusalIdentity, http.StatusForbidden, authidentity.ErrSubjectNotProvisioned},
		{"client of a switched-off App", &tokenauth.RefusalError{Reason: tokenauth.ReasonUnknownClient, Err: errors.New("app 7 is switched off")}, RefusalInvalid, http.StatusUnauthorized, "invalid credential"},
		{"invalid", errors.New("invalid token: app 7"), RefusalInvalid, http.StatusUnauthorized, "invalid credential"},
		{"no detail", nil, RefusalInvalid, http.StatusUnauthorized, "invalid credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusal := ClassifyRefusal(tc.err)
			assert.Equal(t, tc.kind, refusal.Kind)
			assert.Equal(t, tc.kind == RefusalProject, refusal.Project != nil)
			assert.Equal(t, tc.kind == RefusalIdentity, refusal.Identity != nil)

			request := func() *http.Request {
				req := httptest.NewRequest(http.MethodPost, "/llm/rest/primary/v1/chat/completions", strings.NewReader(failoverChatBody))
				req.Header.Set("Authorization", "Bearer refused")
				return req
			}
			key := httptest.NewRecorder()
			answered := h.proxy.credValidator.respondCredentialLookupError(key, request(), tc.err)
			assert.Equal(t, tc.kind != RefusalInvalid, answered, "a plain rejection is the caller's to answer")

			tokens := newFakeTokenAuth().enable(AuthTargetLLM, "primary")
			tokens.results["Bearer refused"] = TokenAuthResult{Outcome: TokenAuthRefused, IssuerSlug: "idp", Err: tc.err}
			h.proxy.SetAuthHooks(&AuthHooks{TokenAuth: tokens.hook})
			token := httptest.NewRecorder()
			h.proxy.credValidator.Middleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("served")
			})).ServeHTTP(token, request())
			require.Equal(t, tc.status, token.Code, token.Body.String())
			assert.Contains(t, token.Body.String(), tc.body)
			if answered {
				assert.Equal(t, token.Code, key.Code)
				assert.Equal(t, token.Body.String(), key.Body.String())
			}
		})
	}
}
