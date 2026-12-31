package proxy

import (
	"context"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// sessionCapStub is an identityBudgetStub that also refuses the sessions in
// it, and notes what each check was for.
type sessionCapStub struct {
	identityBudgetStub
	smu      sync.Mutex
	sessions map[string]bool
	seen     []budget.Session
}

func (s *sessionCapStub) CheckSessionCap(_ context.Context, of budget.Session) ([]*budget.Refusal, error) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.seen = append(s.seen, of)
	if s.sessions[of.ID] {
		return nil, &budget.Refusal{Budget: "session spend cap", Err: errText("budget exceeded: session spend cap exceeded")}
	}
	return nil, nil
}

// The cap is checked for the request's session, user, project and agent type.
func TestSessionCap_WhatItIsCheckedFor(t *testing.T) {
	project := uint(7)
	call := &agentident.Call{SessionID: "child", ParentSessionID: "parent", Autonomy: agentident.AutonomyAutonomous}
	verified := &authidentity.Principal{ID: "u", Verification: authidentity.VerificationVerified}
	for name, c := range map[string]struct {
		app  *models.App
		id   *authidentity.IdentityContext
		call *agentident.Call
		want budget.Session
	}{
		"no identity": {app: &models.App{ID: 3}, want: budget.Session{AppID: 3}},
		"a coding agent's sub-session": {
			app:  &models.App{ID: 3, ProjectID: &project},
			id:   &authidentity.IdentityContext{UserID: 5, Subject: verified, SessionID: "child", AgentType: &authidentity.AgentType{ID: "opencode", Source: authidentity.AgentTypeDetected}},
			call: call,
			want: budget.Session{AppID: 3, UserID: 5, ID: "child", ParentID: "parent", ProjectID: 7, AgentType: "opencode", Autonomy: "autonomous"},
		},
		"another session id than the agent's": {
			app:  &models.App{ID: 3},
			id:   &authidentity.IdentityContext{UserID: 5, Subject: verified, SessionID: "own"},
			call: call,
			want: budget.Session{AppID: 3, UserID: 5, ID: "own", Autonomy: "autonomous"},
		},
		"an asserted user": {
			app:  &models.App{ID: 3},
			id:   &authidentity.IdentityContext{UserID: 5, Subject: &authidentity.Principal{ID: "u", Verification: authidentity.VerificationAsserted}, SessionID: "own"},
			want: budget.Session{AppID: 3, ID: "own"},
		},
	} {
		stub := &sessionCapStub{}
		p := &Proxy{budgetService: stub}
		ctx := context.Background()
		if c.id != nil {
			ctx = WithAuthIdentity(ctx, &AuthIdentity{IdentityContext: *c.id})
		}
		if c.call != nil {
			ctx = agentident.WithCall(ctx, c.call)
		}
		r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
		require.NoError(t, p.checkBudget(r, c.app, &models.LLM{ID: 1}), name)
		assert.Equal(t, []budget.Session{c.want}, stub.seen, name)
	}
}

// Whatever a client says of its session, a cap never lets through what a budget
// refuses: it only adds refusals.
func TestSessionCap_NeverRaisesALimit(t *testing.T) {
	for range 2000 {
		stub := &sessionCapStub{sessions: map[string]bool{"a": rand.IntN(2) == 0, "b": rand.IntN(2) == 0}}
		stub.users = map[uint]bool{5: rand.IntN(3) == 0}
		stub.types = map[string]bool{"codex": rand.IntN(3) == 0}
		if rand.IntN(3) == 0 {
			stub.deny = 1
		}
		id := &authidentity.IdentityContext{UserID: 5, Subject: &authidentity.Principal{ID: "u", Verification: authidentity.VerificationVerified},
			SessionID: []string{"", "a", "b", "c"}[rand.IntN(4)], AgentType: &authidentity.AgentType{ID: "codex", Source: authidentity.AgentTypeToken}}
		ctx := agentident.WithCall(WithAuthIdentity(context.Background(), &AuthIdentity{IdentityContext: *id}),
			&agentident.Call{SessionID: id.SessionID, ParentSessionID: []string{"", "a", "c"}[rand.IntN(3)]})
		r := httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx)
		app, llm := &models.App{ID: 3}, &models.LLM{ID: 1}

		capped := (&Proxy{budgetService: stub}).checkBudget(r, app, llm)
		budgets := (&Proxy{budgetService: &stub.identityBudgetStub}).checkBudget(r, app, llm)
		if budgets != nil {
			require.EqualError(t, capped, budgets.Error())
			require.Empty(t, stub.seen, "a refused request is not checked for its cap")
			continue
		}
		require.Equal(t, stub.sessions[id.SessionID], capped != nil)
	}
}

// The refusal of a session is a 403 that says so, without a budget period.
func TestSessionCap_RefusesOnEveryRoute(t *testing.T) {
	t.Parallel()
	h := newFailoverHarness(t, serveOpenAIText("answer"), serveOpenAIText("never"), noFailover)
	h.proxy.budgetService = &sessionCapStub{sessions: map[string]bool{callSession: true}}
	for path, body := range map[string]string{
		"/ai/primary/v1/chat/completions":         failoverChatBody,
		"/llm/rest/primary/v1/chat/completions":   failoverChatBody,
		"/llm/stream/primary/v1/chat/completions": failoverStreamBody,
	} {
		for session, refused := range map[string]bool{callSession: true, callTurn: false} {
			resp, answer := h.post(path, body, "User-Agent", "claude-cli/2.1.355 (external, cli)", "X-Claude-Code-Session-Id", session)
			if !refused {
				assert.Equal(t, http.StatusOK, resp.StatusCode, "%s: %s", path, answer)
				continue
			}
			assert.Equal(t, http.StatusForbidden, resp.StatusCode, "%s: %s", path, answer)
			assert.Contains(t, string(answer), "session spend cap exceeded", path)
			assert.NotContains(t, string(answer), "period", path)
		}
	}
}
