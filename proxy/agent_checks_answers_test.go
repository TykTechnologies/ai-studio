package proxy

import (
	"bytes"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/warnlimit"
)

// What the LLM routes answer and log when the request's Agent refuses it.
// The checks are shared with the Microgateway's plugin endpoints; this pins
// the LLM routes' side of them.
func TestAgentChecks_AnswersAndLogs(t *testing.T) {
	checkEnforcer(t)
	const fast = "/llm/rest/fast/v1/chat/completions"
	type line = map[string]any
	for _, tc := range []struct {
		name   string
		set    func(f *delegationFixture, svc *appService)
		status int
		body   string
		logs   []line
	}{
		{"suspended agent", func(f *delegationFixture, _ *appService) {
			f.cv.authHooks.ResolveAgent = func(*http.Request, *AuthIdentity) error {
				return authidentity.NewError(authidentity.ErrAgentSuspended, "agent 20").ForApp(9)
			}
		}, 403, `"error":"agent_suspended"`, []line{
			{"level": "warn", "message": "identity refusal", "code": "agent_suspended", "reason": "agent 20", "app_id": 9.0}}},
		{"below the minimum assurance", func(f *delegationFixture, _ *appService) {
			f.cv.authHooks.ResolveAgent = func(_ *http.Request, id *AuthIdentity) error {
				id.AgentID, id.AgentMinAssurance = "20", authidentity.AssuranceAttested
				return nil
			}
		}, 403, `"error":"insufficient_identity_assurance"`, []line{
			{"level": "warn", "message": "identity requirements refused the request", "code": "insufficient_identity_assurance", "app_id": 9.0}}},
		{"inactive agent App", func(_ *delegationFixture, svc *appService) { svc.apps[20].IsActive = false },
			403, `app is inactive`, nil},
		{"suspended agent App", func(_ *delegationFixture, svc *appService) {
			svc.apps[20].Kind, svc.apps[20].AgentStatus = models.AppKindAgent, models.AgentStatusSuspended
		}, 403, `"error":"agent_suspended"`, nil},
		{"agent App not readable", func(_ *delegationFixture, svc *appService) { delete(svc.apps, 20) },
			503, `credential_check_unavailable`, []line{
				{"level": "error", "message": "The acting agent's grants could not be read; answering 503", "app_id": 9.0, "agent_id": "20"},
				{"level": "warn", "message": "Credential could not be checked; answering 503"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, svc := agentGrantsFixture(t)
			tc.set(f, svc)
			prevLimit := credentialCheckWarnings
			credentialCheckWarnings = &warnlimit.Limiter{}
			var buf bytes.Buffer
			prev := log.Logger
			log.Logger = zerolog.New(&buf)
			t.Cleanup(func() { log.Logger, credentialCheckWarnings = prev, prevLimit })

			code, body := f.serve(fast, "app-token", nil)
			assert.Equal(t, tc.status, code, body)
			assert.Contains(t, body, tc.body)
			var got []line
			for _, raw := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
				var l line
				if len(raw) == 0 {
					continue
				}
				require.NoError(t, json.Unmarshal(raw, &l))
				if l["level"] == "warn" || l["level"] == "error" {
					got = append(got, l)
				}
			}
			require.Len(t, got, len(tc.logs), "%v", got)
			for i, want := range tc.logs {
				for k, v := range want {
					assert.Equal(t, v, got[i][k], k)
				}
			}
		})
	}
}
