package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentProjectsSpy answers each user's memberships and project roles,
// standing in for the Enterprise projects service.
type agentProjectsSpy struct {
	projects.Service
	memberships map[uint][]projects.MyProject
	roles       map[uint]map[uint]string
}

func (s *agentProjectsSpy) Enabled() bool { return true }

func (s *agentProjectsSpy) RolesOf(_ context.Context, userID uint) (map[uint]string, error) {
	return s.roles[userID], nil
}

func (s *agentProjectsSpy) MyProjects(_ context.Context, u *models.User) ([]projects.MyProject, error) {
	return s.memberships[u.ID], nil
}

type myAgentsFixture struct {
	a      *API
	alice  *models.User
	bob    *models.User
	apollo *models.Project // Alice is a member
	zeus   *models.Project // Bob is a member
	spy    *agentProjectsSpy
	// Alice's
	aliceAgent  *models.App // standalone, owned by Alice
	alicePinned *models.App // owned by Alice, charged to Zeus (not her project)
	aliceApp    *models.App // not an agent
	// Bob's
	bobAgent  *models.App // standalone, owned by Bob
	bobPinned *models.App // owned by Bob, charged to Apollo (Alice's project)
	// The projects'
	apolloAgent *models.App // Apollo's agent member, suspended
	zeusAgent   *models.App // Zeus's project-owned agent
	secrets     []string
}

func newMyAgentsFixture(t *testing.T) *myAgentsFixture {
	t.Helper()
	db := apitest.SetupTestDB(t)
	require.NoError(t, analytics.Migrate(db))
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	cfg.TestMode = false
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	f := &myAgentsFixture{a: NewAPI(service, true, authService, cfg, nil, emptyFile, nil)}

	mkUser := func(email, name string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, name, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	f.alice = mkUser("alice@example.com", "Alice")
	f.bob = mkUser("bob@example.com", "Bob")
	f.apollo = &models.Project{Name: "Apollo", BudgetCode: "APL-69", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(f.apollo).Error)
	f.zeus = &models.Project{Name: "Zeus", BudgetCode: "ZEU-69", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(f.zeus).Error)

	budgetOf := 20.0
	start := time.Now().AddDate(0, 0, -3)
	mk := func(app *models.App) *models.App {
		app.MonthlyBudget, app.BudgetStartDate = &budgetOf, &start
		require.NoError(t, app.Create(db))
		require.NoError(t, app.ActivateCredential(db))
		var cred models.Credential
		require.NoError(t, db.First(&cred, app.CredentialID).Error)
		f.secrets = append(f.secrets, cred.Secret)
		return app
	}
	agent := func(name string, owner *models.User, ownerType string, project *models.Project, member bool, agentType string) *models.App {
		app := &models.App{Name: name, UserID: owner.ID, Kind: models.AppKindAgent, OwnerType: ownerType,
			ManagedByProject: member, AgentType: agentType, MinAssurance: "jwt"}
		if project != nil {
			app.ProjectID = &project.ID
		}
		return mk(app)
	}
	f.aliceAgent = agent("Alice's agent", f.alice, models.AppOwnerUser, nil, false, "claude_code")
	f.alicePinned = agent("Alice's pinned agent", f.alice, models.AppOwnerUser, f.zeus, false, "codex")
	f.aliceApp = mk(&models.App{Name: "Alice's App", UserID: f.alice.ID})
	f.bobAgent = agent("Bob's agent", f.bob, models.AppOwnerUser, nil, false, "claude_code")
	f.bobPinned = agent("Bob's agent in Apollo", f.bob, models.AppOwnerUser, f.apollo, false, "claude_code")
	f.apolloAgent = agent("Apollo: triage bot", f.bob, models.AppOwnerProject, f.apollo, true, "codex")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", f.apolloAgent.ID).
		UpdateColumn("agent_status", models.AgentStatusSuspended).Error)
	f.zeusAgent = agent("Zeus: release bot", f.alice, models.AppOwnerProject, f.zeus, false, "codex")

	// Bindings: the key binding names the credential id, never its secret.
	for _, app := range []*models.App{f.aliceAgent, f.bobAgent, f.apolloAgent} {
		require.NoError(t, models.CreateAppBinding(db, &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingKey,
			ClientID: strconv.FormatUint(uint64(app.CredentialID), 10)}))
	}

	// Spend: real analytics records (cost is in ten-thousandths).
	now := time.Now()
	for _, r := range []models.LLMChatRecord{
		{AppID: f.aliceAgent.ID, TimeStamp: now.Add(-time.Hour), TotalTokens: 10, Cost: 30000, Currency: "USD"},
		{AppID: f.apolloAgent.ID, TimeStamp: now.Add(-2 * time.Hour), TotalTokens: 10, Cost: 70000, Currency: "USD"},
		{AppID: f.bobAgent.ID, TimeStamp: now.Add(-time.Hour), TotalTokens: 10, Cost: 990000, Currency: "USD"},
		{AppID: f.bobPinned.ID, TimeStamp: now.Add(-time.Hour), TotalTokens: 10, Cost: 880000, Currency: "USD"},
	} {
		r := r
		require.NoError(t, db.Create(&r).Error)
	}

	f.spy = &agentProjectsSpy{
		memberships: map[uint][]projects.MyProject{
			f.alice.ID: {{Project: *f.apollo, Status: models.ProjectMemberActive}},
			f.bob.ID:   {{Project: *f.zeus, Status: models.ProjectMemberActive}},
		},
		roles: map[uint]map[uint]string{},
	}
	service.Projects = f.spy
	return f
}

func (f *myAgentsFixture) list(t *testing.T, user *models.User, query string) (int, PortalAgentsBody, string) {
	t.Helper()
	w := apitest.PerformAuthRequest(f.a.router, "GET", "/common/agent-identities"+query, nil, user.APIKey)
	var body PortalAgentsBody
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	}
	return w.Code, body, w.Body.String()
}

func (f *myAgentsFixture) get(t *testing.T, user *models.User, id uint) (int, PortalAgentBody, string) {
	t.Helper()
	w := apitest.PerformAuthRequest(f.a.router, "GET", fmt.Sprintf("/common/agent-identities/%d", id), nil, user.APIKey)
	var body PortalAgentBody
	if w.Code == http.StatusOK {
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body), w.Body.String())
	}
	return w.Code, body, w.Body.String()
}

func agentIDs(agents []PortalAgent) []uint {
	out := make([]uint, 0, len(agents))
	for _, a := range agents {
		out = append(out, a.ID)
	}
	return out
}

// Two users in different projects see only their own agents and their
// projects' agents, through the list, every filter and the detail.
func TestMyAgents_ScopedToTheCaller(t *testing.T) {
	f := newMyAgentsFixture(t)

	t.Run("list", func(t *testing.T) {
		code, body, raw := f.list(t, f.alice, "")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []uint{f.apolloAgent.ID, f.alicePinned.ID, f.aliceAgent.ID}, agentIDs(body.Data), "newest first")
		assert.Equal(t, int64(3), body.Meta.Total)
		assert.NotContains(t, raw, "Bob's agent", "never another user's agent, even one charged to a shared project")
		assert.NotContains(t, raw, "Zeus: release bot", "never another project's agent, even one its creator made")

		code, body, raw = f.list(t, f.bob, "")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []uint{f.zeusAgent.ID, f.bobPinned.ID, f.bobAgent.ID}, agentIDs(body.Data))
		assert.NotContains(t, raw, "Alice's")
		assert.NotContains(t, raw, "Apollo: triage bot", "Bob created Apollo's agent but Apollo owns it and he is not in Apollo")
	})

	for _, tc := range []struct {
		name  string
		user  func() *models.User
		query func() string
		want  func() []uint
	}{
		{"scope own", func() *models.User { return f.alice }, func() string { return "?scope=own" },
			func() []uint { return []uint{f.alicePinned.ID, f.aliceAgent.ID} }},
		{"scope project", func() *models.User { return f.alice }, func() string { return "?scope=project" },
			func() []uint { return []uint{f.apolloAgent.ID} }},
		{"my project", func() *models.User { return f.alice }, func() string { return fmt.Sprintf("?project_id=%d", f.apollo.ID) },
			func() []uint { return []uint{f.apolloAgent.ID} }},
		{"another project: only my own agent charged to it", func() *models.User { return f.alice },
			func() string { return fmt.Sprintf("?project_id=%d", f.zeus.ID) },
			func() []uint { return []uint{f.alicePinned.ID} }},
		{"another project's agents", func() *models.User { return f.alice },
			func() string { return fmt.Sprintf("?scope=project&project_id=%d", f.zeus.ID) },
			func() []uint { return []uint{} }},
		{"status", func() *models.User { return f.alice }, func() string { return "?status=suspended" },
			func() []uint { return []uint{f.apolloAgent.ID} }},
		{"status active", func() *models.User { return f.bob }, func() string { return "?status=active" },
			func() []uint { return []uint{f.zeusAgent.ID, f.bobPinned.ID, f.bobAgent.ID} }},
		{"agent type", func() *models.User { return f.alice }, func() string { return "?agent_type=codex" },
			func() []uint { return []uint{f.apolloAgent.ID, f.alicePinned.ID} }},
		{"agent type of another user's agents", func() *models.User { return f.bob }, func() string { return "?agent_type=codex" },
			func() []uint { return []uint{f.zeusAgent.ID} }},
		{"filters together", func() *models.User { return f.alice }, func() string { return "?scope=own&agent_type=claude_code&status=active" },
			func() []uint { return []uint{f.aliceAgent.ID} }},
	} {
		t.Run("filter "+tc.name, func(t *testing.T) {
			code, body, raw := f.list(t, tc.user(), tc.query())
			require.Equal(t, http.StatusOK, code, raw)
			assert.Equal(t, tc.want(), agentIDs(body.Data))
			assert.Equal(t, int64(len(tc.want())), body.Meta.Total)
		})
	}

	t.Run("paging", func(t *testing.T) {
		code, body, raw := f.list(t, f.alice, "?page=2&page_size=2")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []uint{f.aliceAgent.ID}, agentIDs(body.Data))
		assert.Equal(t, PortalAgentsMeta{Total: 3, Page: 2, PageSize: 2}, body.Meta)
	})

	for _, q := range []string{"?scope=all", "?status=deleted", "?project_id=x", "?project_id=0", "?page=0", "?page_size=101"} {
		t.Run("bad "+q, func(t *testing.T) {
			code, _, raw := f.list(t, f.alice, q)
			assert.Equal(t, http.StatusBadRequest, code, raw)
		})
	}

	t.Run("detail", func(t *testing.T) {
		for _, app := range []*models.App{f.aliceAgent, f.alicePinned, f.apolloAgent} {
			code, body, raw := f.get(t, f.alice, app.ID)
			require.Equal(t, http.StatusOK, code, raw)
			assert.Equal(t, app.ID, body.Data.ID)
		}
		for name, app := range map[string]*models.App{
			"another user's agent": f.bobAgent, "another user's agent in my project": f.bobPinned,
			"another project's agent": f.zeusAgent, "not an agent": f.aliceApp,
		} {
			code, _, raw := f.get(t, f.alice, app.ID)
			assert.Equal(t, http.StatusNotFound, code, "%s: %s", name, raw)
			assert.NotContains(t, raw, app.Name, name)
		}
		code, _, _ := f.get(t, f.alice, 999999)
		assert.Equal(t, http.StatusNotFound, code)
	})

	t.Run("a suspended membership shows none of the project's agents", func(t *testing.T) {
		f.spy.memberships[f.alice.ID][0].Status = models.ProjectMemberSuspended
		defer func() { f.spy.memberships[f.alice.ID][0].Status = models.ProjectMemberActive }()
		_, body, _ := f.list(t, f.alice, "")
		assert.Equal(t, []uint{f.alicePinned.ID, f.aliceAgent.ID}, agentIDs(body.Data))
		code, _, _ := f.get(t, f.alice, f.apolloAgent.ID)
		assert.Equal(t, http.StatusNotFound, code)
	})
}

// The detail carries owner, project, type, assurance, status, bindings
// (identifiers, never a secret), and spend and last seen from the agent's
// own analytics records only.
func TestMyAgents_Detail(t *testing.T) {
	f := newMyAgentsFixture(t)

	code, body, raw := f.get(t, f.alice, f.apolloAgent.ID)
	require.Equal(t, http.StatusOK, code, raw)
	got := body.Data
	assert.Equal(t, "Apollo: triage bot", got.Name)
	assert.Equal(t, models.AppOwnerProject, got.OwnerType)
	require.NotNil(t, got.ProjectID)
	assert.Equal(t, f.apollo.ID, *got.ProjectID)
	assert.Equal(t, "Apollo", got.ProjectName)
	assert.Equal(t, "codex", got.AgentType)
	assert.Equal(t, "jwt", got.MinAssurance)
	assert.Equal(t, models.AgentStatusSuspended, got.AgentStatus)
	assert.False(t, got.CanManage, "a member who does not lead the project sees it read-only")
	require.Len(t, got.Bindings, 1)
	assert.Equal(t, models.AppBindingKey, got.Bindings[0].Kind)
	assert.Equal(t, strconv.FormatUint(uint64(f.apolloAgent.CredentialID), 10), got.Bindings[0].Value)
	for _, s := range f.secrets {
		assert.NotContains(t, raw, s, "no secret value")
	}

	require.NotNil(t, got.Usage)
	require.NotNil(t, got.Usage.MonthlyBudget)
	assert.Equal(t, 20.0, *got.Usage.MonthlyBudget, "the allocation")
	require.NotNil(t, got.Usage.LastAccessAt, "last seen from its records")
	assert.Equal(t, int64(1), got.Usage.Requests30d)
	if budget.IsEnterpriseAvailable() {
		assert.True(t, body.SpendTracked)
		assert.InDelta(t, 7.0, got.Usage.CurrentSpend, 0.0001)
		require.NotNil(t, got.Usage.Percentage)
		assert.InDelta(t, 35.0, *got.Usage.Percentage, 0.0001)
	} else {
		assert.False(t, body.SpendTracked)
		assert.Zero(t, got.Usage.CurrentSpend)
	}

	t.Run("own agent", func(t *testing.T) {
		code, body, raw := f.get(t, f.alice, f.aliceAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.True(t, body.Data.CanManage, "its owner manages it")
		assert.Equal(t, models.AppOwnerUser, body.Data.OwnerType)
		assert.Nil(t, body.Data.ProjectID)
		if budget.IsEnterpriseAvailable() {
			assert.InDelta(t, 3.0, body.Data.Usage.CurrentSpend, 0.0001, "Bob's spend is not Alice's")
		}
	})

	t.Run("own agent charged to a project I am not in", func(t *testing.T) {
		code, body, raw := f.get(t, f.alice, f.alicePinned.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, "Zeus", body.Data.ProjectName)
		assert.True(t, body.Data.CanManage)
		assert.Empty(t, body.Data.Bindings)
		assert.Nil(t, body.Data.Usage.LastAccessAt, "no records")
	})

	t.Run("the list carries the same figures", func(t *testing.T) {
		_, list, raw := f.list(t, f.alice, "?scope=project")
		require.Len(t, list.Data, 1)
		assert.Equal(t, got.Usage, list.Data[0].Usage)
		assert.Empty(t, list.Data[0].Bindings, "bindings are on the detail only")
		for _, spend := range []string{`"current_spend":99`, `"current_spend":88`} {
			assert.NotContains(t, raw, spend, "none of Bob's spend")
		}
	})

	t.Run("a project lead manages its agents", func(t *testing.T) {
		f.spy.roles[f.alice.ID] = map[uint]string{f.apollo.ID: authz.ProjectLead}
		defer delete(f.spy.roles, f.alice.ID)
		_, body, _ := f.get(t, f.alice, f.apolloAgent.ID)
		assert.True(t, body.Data.CanManage)

		f.spy.roles[f.alice.ID] = map[uint]string{f.apollo.ID: authz.ProjectCoordinator}
		_, body, _ = f.get(t, f.alice, f.apolloAgent.ID)
		assert.False(t, body.Data.CanManage, "a Coordinator does not")
	})

	t.Run("a lead who is not a member sees the project's agents", func(t *testing.T) {
		f.spy.roles[f.alice.ID] = map[uint]string{f.zeus.ID: authz.ProjectLead}
		defer delete(f.spy.roles, f.alice.ID)
		code, body, raw := f.get(t, f.alice, f.zeusAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, "Zeus", body.Data.ProjectName)
		assert.True(t, body.Data.CanManage)
		_, list, _ := f.list(t, f.alice, "?scope=project")
		assert.Equal(t, []uint{f.zeusAgent.ID, f.apolloAgent.ID}, agentIDs(list.Data))
		_, list, _ = f.list(t, f.alice, "")
		assert.NotContains(t, agentIDs(list.Data), f.bobPinned.ID, "still not another user's agent")
	})
}

// Without projects (the Community Edition) a user sees their own agents.
func TestMyAgents_NoProjects(t *testing.T) {
	f := newMyAgentsFixture(t)
	f.a.service.Projects = projects.NewCommunityService()
	code, body, raw := f.list(t, f.alice, "")
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, []uint{f.alicePinned.ID, f.aliceAgent.ID}, agentIDs(body.Data))
	code, _, _ = f.list(t, f.alice, "?scope=project")
	assert.Equal(t, http.StatusOK, code)
}
