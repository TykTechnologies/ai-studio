//go:build enterprise
// +build enterprise

package projectse2e

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

// One Microgateway knows its own spend at once, between budget syncs and on
// top of the hub's figure: a caller that waits for each answer passes the
// limit by one request at most, the one whose cost is still being recorded.
func TestE2E_IdentityBudgetStopsBetweenSyncs(t *testing.T) {
	s := startStudio(t, studioDB(t))
	llm, _, key := agentOnLLM(t, s, "budget-stop", models.OPENAI, newUpstream(t).URL+"/v1", model, "support")
	e := startHubEdge(t, "edge-budget-stop", s.addr)
	s.push(t, e.id)

	// A request costs 10 tokens at $0.01. The hub reports $5 of $5.45 spent.
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	sync := func(list ...budget.IdentityBudgetData) {
		ev, err := eventbridge.NewEvent(services.BudgetSyncTopic, "control", eventbridge.DirDown,
			services.BudgetSyncPayload{SequenceNumber: uint64(time.Now().UnixNano()), IdentityIncluded: true, IdentityBudgets: list})
		require.NoError(t, err)
		services.NewBudgetSyncHandler(e.db).HandleBudgetSync(ev)
	}
	sync(budget.IdentityBudgetData{Scope: models.IdentityBudgetAgentType, Key: "support", Limit: 5.45, Usage: 5,
		PeriodStart: start, PeriodEnd: start.AddDate(0, 1, 0).Add(-time.Second)})
	t.Cleanup(func() { sync() })

	served := 0
	for i := 0; i < 20; i++ {
		code, body := e.post(t, key, "/llm/rest/"+models.LLMRouteSlug(llm.Name)+"/v1/chat/completions",
			`{"model":"`+model+`","messages":[{"role":"user","content":"hi"}]}`)
		if code != http.StatusOK {
			require.Equal(t, http.StatusForbidden, code, body)
			require.Contains(t, body, "budget exceeded")
			break
		}
		served++
	}
	assert.GreaterOrEqual(t, served, 5, "$0.45 left at $0.10 a request")
	assert.LessOrEqual(t, served, 6)
}

// A project member's key counts towards the member's own budget (contract
// rule R7), and the refusal says which budget is spent: the user's own or the
// project allocation. Another member's key in the project is served, and so is
// the key of an App of the project the member owns.
func TestE2E_MemberKeyBudgets(t *testing.T) {
	s := startStudio(t, studioDB(t))
	llm, _, _ := agentOnLLM(t, s, "member-budget", models.OPENAI, newUpstream(t).URL+"/v1", model, "support")
	project := &models.Project{Name: "Apollo", BudgetCode: "APL"}
	require.NoError(t, s.db.Create(project).Error)
	user := func(name string) uint {
		u := &models.User{Email: name + "@example.test", Name: name, EmailVerified: true}
		require.NoError(t, s.db.Create(u).Error)
		return u.ID
	}
	alice, bob, carol := user("alice"), user("bob"), user("carol")
	// The upstream's answer is 10 tokens. A budget of half a request's cost
	// serves the first one, refused only once spend is above it.
	var price models.ModelPrice
	require.NoError(t, s.db.First(&price, "model_name = ?", model).Error)
	require.Equal(t, price.CPT, price.CPIT)
	half := 10 * price.CPT / 2
	require.Positive(t, half)
	hub := &agentTypeProject{Service: projects.NewCommunityService(), id: project.ID, apps: map[uint]bool{}}
	s.server.SetProjects(hub)
	key := func(name string, member bool, userID uint, budget *float64) string {
		t.Helper()
		cred := &models.Credential{KeyID: name + "-id", Secret: name + "-key", Active: true}
		require.NoError(t, s.db.Create(cred).Error)
		app := &models.App{Name: name, UserID: userID, IsActive: true, CredentialID: cred.ID, LLMs: []models.LLM{*llm},
			ProjectID: &project.ID, ManagedByProject: member, MonthlyBudget: budget}
		require.NoError(t, s.db.Create(app).Error)
		if member {
			require.Equal(t, models.AppKindProjectMember, app.Kind)
		}
		hub.apps[app.ID] = true
		return cred.Secret
	}
	aliceKey := key("alice-member", true, alice, nil)
	bobKey := key("bob-member", true, bob, nil)
	carolKey := key("carol-member", true, carol, &half)
	projectKey := key("project-app", false, alice, nil)
	e := startHubEdge(t, "edge-member-budget", s.addr)
	s.push(t, e.id)

	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	sync := func(list ...budget.IdentityBudgetData) {
		ev, err := eventbridge.NewEvent(services.BudgetSyncTopic, "control", eventbridge.DirDown,
			services.BudgetSyncPayload{SequenceNumber: uint64(time.Now().UnixNano()), IdentityIncluded: true, IdentityBudgets: list})
		require.NoError(t, err)
		services.NewBudgetSyncHandler(e.db).HandleBudgetSync(ev)
	}
	t.Cleanup(func() { sync() })
	userBudget := func(id uint, limit, usage float64) budget.IdentityBudgetData {
		return budget.IdentityBudgetData{Scope: models.IdentityBudgetUser, Key: strconv.FormatUint(uint64(id), 10), Limit: limit, Usage: usage,
			PeriodStart: start, PeriodEnd: start.AddDate(0, 1, 0).Add(-time.Second)}
	}
	sync(userBudget(alice, 5, 5), userBudget(bob, half, 0), userBudget(carol, half, 0))

	path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
	code, body := e.post(t, aliceKey, path, chat())
	require.Equal(t, http.StatusForbidden, code, body)
	assert.Contains(t, body, "user monthly budget exceeded")
	assert.NotContains(t, body, "allocation")
	for name, k := range map[string]string{"another member's key": bobKey, "a project App's key": projectKey} {
		code, body = e.post(t, k, path, chat())
		assert.Equal(t, http.StatusOK, code, "%s: %s", name, body)
	}

	// Each member's request is their own spend: past a user budget of half a
	// request, without a sync that says so.
	spent := services.NewDatabaseBudgetService(e.db, database.NewRepository(e.db), nil).(*services.DatabaseBudgetService)
	require.NoError(t, spent.CheckIdentityBudget(carol, ""))
	code, body = e.post(t, carolKey, path, chat())
	require.Equal(t, http.StatusOK, code, body)
	for name, id := range map[string]uint{"bob": bob, "carol": carol} {
		assert.Eventually(t, func() bool { return spent.CheckIdentityBudget(id, "") != nil },
			10*time.Second, 50*time.Millisecond, "%s's own spend", name)
	}
	require.Eventually(t, func() bool {
		code, body = e.post(t, carolKey, path, chat())
		return code == http.StatusForbidden
	}, 10*time.Second, 50*time.Millisecond, "the allocation is spent")
	assert.Contains(t, body, "project allocation exceeded: current=")
	assert.NotContains(t, body, "user monthly budget")
}
