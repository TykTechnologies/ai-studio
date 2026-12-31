//go:build enterprise
// +build enterprise

package projectse2e

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// noBudgets is a hub budget service without a budget.
type noBudgets struct{}

func (noBudgets) EdgeBlocks() (map[uint]string, error) { return nil, nil }
func (noBudgets) AnalyzeApps([]uint)                   {}

// A cap set on the hub stops one coding session on a Microgateway: not another
// session of the user, and not another user's session with the same id. The hub
// knows that this Microgateway enforces it.
func TestE2E_SessionCap(t *testing.T) {
	t.Setenv("BUDGET_SYNC_INTERVAL", "200ms")
	s := startStudio(t, studioDB(t))
	s.server.SetEdgeBudgetSource(noBudgets{})
	llm, _, _ := agentOnLLM(t, s, "session-cap", models.OPENAI, newUpstream(t).URL+"/v1", model, "support")
	project := &models.Project{Name: "Apollo", BudgetCode: "APL"}
	require.NoError(t, s.db.Create(project).Error)
	hub := &agentTypeProject{Service: projects.NewCommunityService(), id: project.ID, apps: map[uint]bool{}}
	s.server.SetProjects(hub)
	// One App for both users would need tokens; a member's key is its user's.
	member := func(name string) string {
		t.Helper()
		u := &models.User{Email: name + "@example.test", Name: name, EmailVerified: true}
		require.NoError(t, s.db.Create(u).Error)
		cred := &models.Credential{KeyID: name + "-id", Secret: name + "-key", Active: true}
		require.NoError(t, s.db.Create(cred).Error)
		app := &models.App{Name: name, UserID: u.ID, IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm},
			ProjectID: &project.ID, ManagedByProject: true}
		require.NoError(t, s.db.Create(app).Error)
		hub.apps[app.ID] = true
		return cred.Secret
	}
	alice, bob := member("alice"), member("bob")
	e := startHubEdge(t, "edge-session-cap", s.addr)
	s.push(t, e.id)

	const one, two = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2", "01a29c67-44bb-75b3-8c8a-bf8c0432992f"
	agent := "claude-cli/2.1.355 (external, cli)"
	post := func(key, session string) (int, string) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, e.baseURL+"/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions", strings.NewReader(chat()))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("User-Agent", agent)
		if session != "" {
			req.Header.Set("X-Claude-Code-Session-Id", session)
		}
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(body)
	}

	// A request costs $0.10; this cap allows one, and refuses once its cost is
	// recorded.
	_, _, err := s.svc.SetSessionCaps(context.Background(), models.SessionCapProject, strconv.FormatUint(uint64(project.ID), 10), []models.SessionCap{{Amount: 0.05}})
	require.NoError(t, err)
	t.Cleanup(func() { // what the edge knows is the process's
		_, _, _ = s.svc.SetSessionCaps(context.Background(), models.SessionCapProject, strconv.FormatUint(uint64(project.ID), 10), nil)
		time.Sleep(time.Second)
	})
	var body string
	require.Eventually(t, func() bool {
		var code int
		code, body = post(alice, one)
		return code == http.StatusForbidden
	}, 20*time.Second, 100*time.Millisecond, "the cap arrives and stops the session")
	assert.Contains(t, body, "session spend cap exceeded")

	for name, c := range map[string][2]string{"another session": {alice, two}, "another user's session": {bob, one}} {
		code, body := post(c[0], c[1])
		assert.Equal(t, http.StatusOK, code, "%s: %s", name, body)
	}
	for range 5 {
		code, body := post(alice, "")
		require.Equal(t, http.StatusOK, code, "no session, no cap: %s", body)
	}
	code, _ := post(alice, one)
	assert.Equal(t, http.StatusForbidden, code)

	older, err := s.svc.EdgeService.EdgesWithoutSessionCaps(context.Background())
	require.NoError(t, err)
	assert.Empty(t, older)
	older, err = s.svc.EdgeService.EdgesWithoutSessionClassCaps(context.Background())
	require.NoError(t, err)
	assert.Empty(t, older)

	// A cap for autonomous sessions, instead: the session that was refused goes on, and
	// one that runs with -p stops.
	_, _, err = s.svc.SetSessionCaps(context.Background(), models.SessionCapProject, strconv.FormatUint(uint64(project.ID), 10),
		[]models.SessionCap{{Amount: 0.05, AutonomyClass: models.AutonomyAutonomous}})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		code, _ := post(alice, one)
		return code == http.StatusOK
	}, 20*time.Second, 100*time.Millisecond, "the cap for every session is gone")
	agent = "claude-cli/2.1.355 (external, sdk-cli)"
	const three = "33333333-3333-4333-8333-333333333333"
	require.Eventually(t, func() bool {
		code, _ := post(alice, three)
		return code == http.StatusForbidden
	}, 20*time.Second, 100*time.Millisecond, "the autonomous session stops")
}
