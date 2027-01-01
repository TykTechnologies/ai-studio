package proxy

import (
	"context"
	"encoding/hex"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/agenttracing"
)

// runningTracing is the Enterprise service, as far as agenttracing.Links asks it.
type runningTracing struct{ agenttracing.Service }

func (runningTracing) IsEnterpriseAvailable() bool { return true }
func (runningTracing) Running() bool               { return true }

// A tool decision has the App and user of the agent's sign-in. Which calls it
// can be matched to depends on how they were authenticated, so here the gateway
// says whose a call is. All have the same session and turn IDs.
func TestToolDecisions_ByHowTheCallWasAuthenticated(t *testing.T) {
	const (
		session = "97cc5d16-a971-4b98-957e-48ebc41a3abf"
		turn    = "ae1afda9-d505-4676-ab5e-9122c9f2c398"
		trace   = "0192a4c8-7f00-7000-8000-0000000000aa"
	)
	for _, tc := range []struct {
		name string
		// bearer is the credential of the call, given the signed-in developer's sign-in.
		bearer func(h *failoverHarness, signIn string) string
		want   agenttracing.DecisionMatch
		why    agenttracing.NoDecisionsReason
	}{
		{"the agent's sign-in", func(_ *failoverHarness, signIn string) string { return signIn }, agenttracing.DecisionInTurn, ""},
		{"the key of the App, which several people can share", func(h *failoverHarness, _ string) string { return h.apiKey }, "", agenttracing.NoSignedInUser},
		{"the key of another App", func(h *failoverHarness, _ string) string {
			app, err := h.service.CreateApp("Shared", "", h.app.UserID, nil, []uint{h.primary.ID}, nil, nil, nil, nil)
			require.NoError(h.t, err)
			require.NoError(h.t, h.service.ActivateAppCredential(app.ID))
			app, err = h.service.GetAppByID(app.ID)
			require.NoError(h.t, err)
			return app.Credential.Secret
		}, "", agenttracing.NoSignedInUser},
		{"an auth plugin, on behalf of someone", func(h *failoverHarness, _ string) string {
			plugins := newFakeAuthPlugins().attach(AuthTargetLLM, "primary")
			plugins.accept["jwt"], plugins.subject = h.app.ID, "alice@example.com"
			h.proxy.credValidator.SetAuthHooks(&AuthHooks{CustomAuth: plugins.hook})
			return "jwt"
		}, "", agenttracing.NoSignedInUser},
		{"a token of an agent, on behalf of a Studio user", func(h *failoverHarness, _ string) string {
			agent := &models.App{Name: "Agent", UserID: h.app.UserID + 100, IsActive: true, LLMs: []models.LLM{*h.primary}}
			require.NoError(h.t, h.db.Create(agent).Error)
			// Enterprise checks that the user may use the LLM too.
			catalogue, err := h.service.CreateCatalogue("Coders")
			require.NoError(h.t, err)
			require.NoError(h.t, h.service.AddLLMToCatalogue(h.primary.ID, catalogue.ID))
			_, err = h.service.CreateGroup("Coders", []uint{h.app.UserID}, []uint{catalogue.ID}, nil, nil)
			require.NoError(h.t, err)
			h.proxy.credValidator.SetAuthHooks(&AuthHooks{TokenAuth: func(*http.Request, AuthTarget, string) TokenAuthResult {
				return TokenAuthResult{Outcome: TokenAuthAccepted, AppID: agent.ID, Subject: "alice", ForUserID: h.app.UserID}
			}})
			return "a.b.c"
		}, "", agenttracing.NoDecisionsFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sink := withCapture(t)
			withDeclaredExtractor(t)
			h := ingressHarness(t, nil)
			require.NoError(t, h.db.AutoMigrate(append(models.AgentTraceModels(), &models.ToolDecision{})...))
			signIn, at := h.issueSignInToken()
			resp, body := h.post("/llm/call/primary/v1/messages", claudeBody("claude-opus-5-5"), "Authorization", "Bearer "+tc.bearer(h, signIn),
				"Anthropic-Version", "2023-06-01", "User-Agent", "claude-cli/2.1.358 (external, cli)",
				"X-Claude-Code-Session-Id", session, "X-Claude-Code-Prompt-Id", turn)
			require.Equal(t, http.StatusOK, resp.StatusCode, "%s", body)

			// The trace, as the assembler stores the event, and the coding session.
			ev := waitLLMEvent(t, sink)
			var rec models.LLMChatRecord
			require.Eventually(t, func() bool { return h.db.Where("app_id = ?", ev.Identity.AppID).First(&rec).Error == nil }, 5*time.Second, 20*time.Millisecond)
			require.Equal(t, hex.EncodeToString(ev.SpanID.Bytes()), rec.TraceSpanID)
			require.Equal(t, session, rec.SessionID)
			var batch models.SessionBatch
			batch.Add(&rec)
			require.NoError(t, batch.Record(h.db))
			now := time.Now().UTC()
			require.NoError(t, h.db.Create(&models.AgentTraceSession{ID: trace, AppID: ev.Identity.AppID, UserID: ev.Identity.UserID, Source: "declared", Status: "active",
				StartedAt: now, LastActivityAt: now, ContentMode: "off", RetentionUntil: now.Add(time.Hour)}).Error)
			clientTurn := ev.Declared.TurnID
			require.Equal(t, turn, clientTurn)
			require.NoError(t, h.db.Create(&models.AgentTraceSpan{AppID: ev.Identity.AppID, UserID: ev.Identity.UserID, SpanID: ev.SpanID.Bytes(), TraceID: make([]byte, 16),
				SessionID: trace, ClientTurnID: &clientTurn, Kind: string(ev.Kind), Name: "chat", StartTime: now, Status: "ok", ContentState: "off"}).Error)

			// What the hook uploads with the sign-in.
			require.NoError(t, h.db.Create(&models.ToolDecision{DecisionID: "decision-00000001", DecidedAt: now, ReceivedAt: now, AppID: *at.AppID, UserID: at.UserID,
				AgentType: at.AgentType, SessionID: session, TurnID: turn, ToolKind: "shell", RuleID: "rm", Outcome: "deny", Mode: "enforce"}).Error)

			got, err := agenttracing.Links{DB: h.db, Service: runningTracing{}}.ToolDecisions(context.Background(), agenttracing.Viewer{AllApps: true}, trace)
			require.NoError(t, err)
			assert.Equal(t, tc.why, got.Missing)
			if tc.want == "" {
				assert.Empty(t, got.Rows)
				return
			}
			require.Len(t, got.Rows, 1)
			assert.Equal(t, tc.want, got.Rows[0].Match)
		})
	}
}
