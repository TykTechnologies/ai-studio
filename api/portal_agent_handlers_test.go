package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentProjectsSpy answers each user's memberships, standing in for the
// Enterprise projects service. Project roles are read from the stored rows
// as the Enterprise service reads them (models.ProjectRolesOfUser), so the
// rule in force (a suspended or removed membership voids the role) applies.
type agentProjectsSpy struct {
	projects.Service
	db          *gorm.DB
	memberships map[uint][]projects.MyProject
}

func (s *agentProjectsSpy) Enabled() bool { return true }

func (s *agentProjectsSpy) RolesOf(ctx context.Context, userID uint) (map[uint]string, error) {
	rows, err := models.ProjectRolesOfUser(s.db.WithContext(ctx), userID)
	if err != nil {
		return nil, err
	}
	out := make(map[uint]string, len(rows))
	for _, r := range rows {
		out[r.ProjectID] = r.Role
	}
	return out, nil
}

// setRoles replaces the user's stored project roles until the test ends.
func (f *myAgentsFixture) setRoles(t *testing.T, user *models.User, roles map[uint]string) {
	t.Helper()
	db := f.a.service.DB
	require.NoError(t, db.Where("user_id = ?", user.ID).Delete(&models.ProjectRole{}).Error)
	for pid, role := range roles {
		require.NoError(t, db.Create(&models.ProjectRole{ProjectID: pid, UserID: user.ID, Role: role}).Error)
	}
	t.Cleanup(func() { db.Where("user_id = ?", user.ID).Delete(&models.ProjectRole{}) })
}

// membership stores the user's membership row of the project, with status,
// until the test ends.
func (f *myAgentsFixture) membership(t *testing.T, user *models.User, project *models.Project, status string) {
	t.Helper()
	db := f.a.service.DB
	row := models.ProjectMember{ProjectID: project.ID, Kind: models.ProjectMemberKindUser, UserID: user.ID, Status: status}
	require.NoError(t, db.Create(&row).Error)
	t.Cleanup(func() { db.Delete(&row) })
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
	bobPinned *models.App // owned by Bob, charged to Apollo (Alice's project), not a member
	bobMember *models.App // owned by Bob, an agent member of Apollo
	// The projects'
	apolloAgent *models.App // Apollo's agent member, suspended
	apolloGone  *models.App // Apollo's removed agent member, revoked
	zeusAgent   *models.App // Zeus's project-owned agent
	secrets     []string
	proxySeen   time.Time
	mcpSeen     time.Time
	// Run before every create and update, once set (onWrites).
	beforeCreate, beforeUpdate atomic.Pointer[func(*gorm.DB)]
}

// onWrites adds the hooks before anything uses db: the audit writer uses it
// in the background, and GORM's callbacks must not change then.
func (f *myAgentsFixture) onWrites(t *testing.T, db *gorm.DB) {
	t.Helper()
	run := func(hook *atomic.Pointer[func(*gorm.DB)]) func(*gorm.DB) {
		return func(tx *gorm.DB) {
			if h := hook.Load(); h != nil {
				(*h)(tx)
			}
		}
	}
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:before_create", run(&f.beforeCreate)))
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:before_update", run(&f.beforeUpdate)))
}

func newMyAgentsFixture(t *testing.T) *myAgentsFixture {
	t.Helper()
	db := apitest.SetupTestDB(t)
	f := &myAgentsFixture{}
	f.onWrites(t, db)
	require.NoError(t, analytics.Migrate(db))
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	cfg.TestMode = false
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	f.a = NewAPI(service, true, authService, cfg, nil, emptyFile, nil)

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
	f.apolloGone = agent("Apollo: old bot", f.bob, models.AppOwnerProject, f.apollo, true, "codex")
	require.NoError(t, db.Model(&models.App{}).Where("id = ?", f.apolloGone.ID).
		Updates(map[string]interface{}{"agent_status": models.AgentStatusRevoked, "is_active": false}).Error)
	// A user's agent in a project's records as an agent member (a membership
	// row naming it), not owned by the project.
	f.bobMember = agent("Bob's member agent", f.bob, models.AppOwnerUser, nil, false, "claude_code")
	removed := time.Now().Add(-time.Hour)
	for _, m := range []models.ProjectMember{
		{ProjectID: f.apollo.ID, Kind: models.ProjectMemberKindAgent, Status: models.ProjectMemberActive, AppID: &f.bobMember.ID},
		{ProjectID: f.apollo.ID, Kind: models.ProjectMemberKindAgent, Status: models.ProjectMemberSuspended, AppID: &f.apolloAgent.ID},
		{ProjectID: f.apollo.ID, Kind: models.ProjectMemberKindAgent, Status: models.ProjectMemberRemoved, AppID: &f.apolloGone.ID, RemovedAt: &removed},
	} {
		m := m
		require.NoError(t, db.Create(&m).Error)
	}

	// Bindings: the key binding names the credential id, never its secret.
	for _, app := range []*models.App{f.aliceAgent, f.bobAgent, f.apolloAgent, f.apolloGone, f.bobMember} {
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

	// Last seen counts every kind of call: Apollo's agent was last seen on
	// a tool route (proxy_logs) after its last LLM call, and Zeus's agent
	// only made MCP calls through a Tyk Gateway (mcp_call_records).
	f.proxySeen = now.Add(-30 * time.Minute).UTC().Truncate(time.Second)
	require.NoError(t, db.Create(&models.ProxyLog{AppID: f.apolloAgent.ID, TimeStamp: f.proxySeen, ResponseCode: 200}).Error)
	f.mcpSeen = now.Add(-10 * time.Minute).UTC().Truncate(time.Second)
	require.NoError(t, db.Create(&models.MCPCallRecord{AppID: &f.zeusAgent.ID, ConnectionID: 1, Timestamp: f.mcpSeen}).Error)

	f.spy = &agentProjectsSpy{
		memberships: map[uint][]projects.MyProject{
			f.alice.ID: {{Project: *f.apollo, Status: models.ProjectMemberActive}},
			f.bob.ID:   {{Project: *f.zeus, Status: models.ProjectMemberActive}},
		},
		db: db,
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
		assert.Equal(t, []uint{f.bobMember.ID, f.apolloGone.ID, f.apolloAgent.ID, f.alicePinned.ID, f.aliceAgent.ID}, agentIDs(body.Data),
			"newest first; Bob's agent member of Apollo and Apollo's removed member are in Apollo's records")
		assert.Equal(t, int64(5), body.Meta.Total)
		assert.NotContains(t, raw, "Bob's agent", "never another user's agent that is only charged to a shared project")
		assert.NotContains(t, raw, "Zeus: release bot", "never another project's agent, even one its creator made")

		code, body, raw = f.list(t, f.bob, "")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []uint{f.bobMember.ID, f.zeusAgent.ID, f.bobPinned.ID, f.bobAgent.ID}, agentIDs(body.Data))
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
			func() []uint { return []uint{f.bobMember.ID, f.apolloGone.ID, f.apolloAgent.ID} }},
		{"my project", func() *models.User { return f.alice }, func() string { return fmt.Sprintf("?project_id=%d", f.apollo.ID) },
			func() []uint { return []uint{f.bobMember.ID, f.apolloGone.ID, f.apolloAgent.ID} }},
		{"scope project for Bob: only his project's agents", func() *models.User { return f.bob }, func() string { return "?scope=project" },
			func() []uint { return []uint{f.zeusAgent.ID} }},
		{"another project: only my own agent charged to it", func() *models.User { return f.alice },
			func() string { return fmt.Sprintf("?project_id=%d", f.zeus.ID) },
			func() []uint { return []uint{f.alicePinned.ID} }},
		{"another project's agents", func() *models.User { return f.alice },
			func() string { return fmt.Sprintf("?scope=project&project_id=%d", f.zeus.ID) },
			func() []uint { return []uint{} }},
		{"status", func() *models.User { return f.alice }, func() string { return "?status=suspended" },
			func() []uint { return []uint{f.apolloAgent.ID} }},
		{"status revoked", func() *models.User { return f.alice }, func() string { return "?status=revoked" },
			func() []uint { return []uint{f.apolloGone.ID} }},
		{"status active", func() *models.User { return f.bob }, func() string { return "?status=active" },
			func() []uint { return []uint{f.bobMember.ID, f.zeusAgent.ID, f.bobPinned.ID, f.bobAgent.ID} }},
		{"agent type", func() *models.User { return f.alice }, func() string { return "?agent_type=codex" },
			func() []uint { return []uint{f.apolloGone.ID, f.apolloAgent.ID, f.alicePinned.ID} }},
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
		code, body, raw := f.list(t, f.alice, "?page=3&page_size=2")
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, []uint{f.aliceAgent.ID}, agentIDs(body.Data))
		assert.Equal(t, PortalAgentsMeta{Total: 5, Page: 3, PageSize: 2}, body.Meta)
	})

	for _, q := range []string{"?scope=all", "?status=deleted", "?project_id=x", "?project_id=0", "?page=0", "?page_size=101"} {
		t.Run("bad "+q, func(t *testing.T) {
			code, _, raw := f.list(t, f.alice, q)
			assert.Equal(t, http.StatusBadRequest, code, raw)
		})
	}

	t.Run("detail", func(t *testing.T) {
		for _, app := range []*models.App{f.aliceAgent, f.alicePinned, f.apolloAgent, f.apolloGone, f.bobMember} {
			code, body, raw := f.get(t, f.alice, app.ID)
			require.Equal(t, http.StatusOK, code, raw)
			assert.Equal(t, app.ID, body.Data.ID)
		}
		for name, app := range map[string]*models.App{
			"another user's agent": f.bobAgent, "another user's agent charged to my project, not a member": f.bobPinned,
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
		for _, app := range []*models.App{f.apolloAgent, f.bobMember} {
			code, _, _ := f.get(t, f.alice, app.ID)
			assert.Equal(t, http.StatusNotFound, code)
		}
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
	require.NotNil(t, got.Usage.LastAccessAt, "its last LLM call")
	require.NotNil(t, got.LastSeenAt)
	assert.True(t, got.LastSeenAt.Equal(f.proxySeen), "last seen is its latest call of any kind: %v", got.LastSeenAt)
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
		assert.True(t, body.Data.Mine)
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
		assert.Equal(t, []AppBindingOutput{{Kind: models.AppBindingKey, Value: strconv.FormatUint(uint64(f.alicePinned.CredentialID), 10),
			ApprovalStatus: models.TokenBindingApproved, AssuranceLevels: []string{"key"}}}, body.Data.Bindings, "its own key")
		assert.Nil(t, body.Data.Usage.LastAccessAt, "no records")
		assert.Nil(t, body.Data.LastSeenAt)
	})

	t.Run("an agent that only calls MCP servers is seen", func(t *testing.T) {
		code, body, raw := f.get(t, f.bob, f.zeusAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Nil(t, body.Data.Usage.LastAccessAt, "no LLM call")
		require.NotNil(t, body.Data.LastSeenAt)
		assert.True(t, body.Data.LastSeenAt.Equal(f.mcpSeen), "%v", body.Data.LastSeenAt)
	})

	t.Run("another user's agent member of my project: read-only, identifiers only", func(t *testing.T) {
		code, body, raw := f.get(t, f.alice, f.bobMember.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.False(t, body.Data.CanManage)
		assert.False(t, body.Data.Mine)
		assert.Equal(t, models.AppOwnerUser, body.Data.OwnerType)
		require.Len(t, body.Data.Bindings, 1)
		assert.Equal(t, strconv.FormatUint(uint64(f.bobMember.CredentialID), 10), body.Data.Bindings[0].Value)
		for _, s := range f.secrets {
			assert.NotContains(t, raw, s, "no secret value")
		}
		_, body, _ = f.get(t, f.bob, f.bobMember.ID)
		assert.True(t, body.Data.CanManage, "its owner manages it")

		// Charged to Zeus, which Alice is not in: she does not get its name.
		require.NoError(t, f.a.service.DB.Model(&models.App{}).Where("id = ?", f.bobMember.ID).UpdateColumn("project_id", f.zeus.ID).Error)
		defer f.a.service.DB.Model(&models.App{}).Where("id = ?", f.bobMember.ID).UpdateColumn("project_id", nil)
		_, body, raw = f.get(t, f.alice, f.bobMember.ID)
		assert.Empty(t, body.Data.ProjectName)
		assert.Nil(t, body.Data.ProjectID, "nor its id")
		assert.NotContains(t, raw, "Zeus")
		_, list, _ := f.list(t, f.alice, "")
		var inList bool
		for _, a := range list.Data {
			if a.ID == f.bobMember.ID {
				inList = true
				assert.Nil(t, a.ProjectID)
				assert.Empty(t, a.ProjectName)
			}
		}
		assert.True(t, inList)
		_, list, _ = f.list(t, f.alice, fmt.Sprintf("?project_id=%d", f.zeus.ID))
		assert.Equal(t, []uint{f.alicePinned.ID}, agentIDs(list.Data), "filtering by Zeus does not reveal the tie")
		_, body, _ = f.get(t, f.bob, f.bobMember.ID)
		assert.Equal(t, "Zeus", body.Data.ProjectName, "its owner sees it")
		require.NotNil(t, body.Data.ProjectID)
		assert.Equal(t, f.zeus.ID, *body.Data.ProjectID)

		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		_, body, _ = f.get(t, f.alice, f.bobMember.ID)
		assert.True(t, body.Data.CanManage, "the Lead of a project it is a member of manages it")
	})

	t.Run("a removed agent member stays, revoked, identifiers only", func(t *testing.T) {
		code, body, raw := f.get(t, f.alice, f.apolloGone.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, models.AgentStatusRevoked, body.Data.AgentStatus)
		assert.False(t, body.Data.AppActive)
		require.Len(t, body.Data.Bindings, 1)
		assert.Equal(t, models.AppBindingKey, body.Data.Bindings[0].Kind)
		assert.Equal(t, strconv.FormatUint(uint64(f.apolloGone.CredentialID), 10), body.Data.Bindings[0].Value)
		for _, s := range f.secrets {
			assert.NotContains(t, raw, s, "no secret value")
		}
	})

	t.Run("the list carries the same figures", func(t *testing.T) {
		_, list, raw := f.list(t, f.alice, "?scope=project&status=suspended")
		require.Len(t, list.Data, 1)
		require.NotNil(t, list.Data[0].LastSeenAt)
		assert.True(t, got.LastSeenAt.Equal(*list.Data[0].LastSeenAt))
		assert.Equal(t, got.Usage, list.Data[0].Usage)
		assert.Empty(t, list.Data[0].Bindings, "bindings are on the detail only")
		for _, spend := range []string{`"current_spend":99`, `"current_spend":88`} {
			assert.NotContains(t, raw, spend, "none of Bob's spend")
		}
	})

	t.Run("a project lead manages its agents", func(t *testing.T) {
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		_, body, _ := f.get(t, f.alice, f.apolloAgent.ID)
		assert.True(t, body.Data.CanManage)

		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectCoordinator})
		_, body, _ = f.get(t, f.alice, f.apolloAgent.ID)
		assert.False(t, body.Data.CanManage, "a Coordinator does not")
	})

	t.Run("a lead who is not a member sees the project's agents", func(t *testing.T) {
		f.setRoles(t, f.alice, map[uint]string{f.zeus.ID: authz.ProjectLead})
		code, body, raw := f.get(t, f.alice, f.zeusAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, "Zeus", body.Data.ProjectName)
		assert.True(t, body.Data.CanManage)
		_, list, _ := f.list(t, f.alice, "?scope=project")
		assert.Equal(t, []uint{f.bobMember.ID, f.apolloGone.ID, f.zeusAgent.ID, f.apolloAgent.ID}, agentIDs(list.Data))
		_, list, _ = f.list(t, f.alice, "")
		assert.NotContains(t, agentIDs(list.Data), f.bobPinned.ID, "still not another user's agent")
	})
}

// A suspended or removed membership gives no visibility and no management,
// whatever role the user holds on that project.
func TestMyAgents_SuspendedLeadSeesNothing(t *testing.T) {
	f := newMyAgentsFixture(t)
	own := []uint{f.alicePinned.ID, f.aliceAgent.ID}
	projectAgents := []*models.App{f.bobMember, f.apolloGone, f.apolloAgent}

	check := func(t *testing.T, hidden []*models.App) {
		t.Helper()
		_, body, _ := f.list(t, f.alice, "")
		assert.Equal(t, own, agentIDs(body.Data))
		for _, a := range body.Data {
			if a.OwnerType == models.AppOwnerProject {
				t.Errorf("project agent %d listed", a.ID)
			}
		}
		_, body, _ = f.list(t, f.alice, "?scope=project")
		assert.Empty(t, body.Data)
		for _, app := range hidden {
			code, _, raw := f.get(t, f.alice, app.ID)
			assert.Equal(t, http.StatusNotFound, code, "%s: %s", app.Name, raw)
		}
	}

	t.Run("suspended Lead", func(t *testing.T) {
		f.spy.memberships[f.alice.ID][0].Status = models.ProjectMemberSuspended
		defer func() { f.spy.memberships[f.alice.ID][0].Status = models.ProjectMemberActive }()
		f.membership(t, f.alice, f.apollo, models.ProjectMemberSuspended)
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		check(t, projectAgents)
	})

	t.Run("removed Lead", func(t *testing.T) {
		// MyProjects leaves a removed membership out; the role remains.
		f.spy.memberships[f.alice.ID] = nil
		defer func() {
			f.spy.memberships[f.alice.ID] = []projects.MyProject{{Project: *f.apollo, Status: models.ProjectMemberActive}}
		}()
		removed := time.Now()
		row := models.ProjectMember{ProjectID: f.apollo.ID, Kind: models.ProjectMemberKindUser, UserID: f.alice.ID,
			Status: models.ProjectMemberRemoved, RemovedAt: &removed}
		require.NoError(t, f.a.service.DB.Create(&row).Error)
		defer f.a.service.DB.Delete(&row)
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		check(t, projectAgents)
	})

	t.Run("a suspended Lead manages nothing, even an agent seen through another project", func(t *testing.T) {
		// Bob's agent is also a member of Zeus, where Alice is a suspended Lead.
		row := models.ProjectMember{ProjectID: f.zeus.ID, Kind: models.ProjectMemberKindAgent,
			Status: models.ProjectMemberActive, AppID: &f.bobMember.ID}
		require.NoError(t, f.a.service.DB.Create(&row).Error)
		defer f.a.service.DB.Delete(&row)
		f.spy.memberships[f.alice.ID] = append(f.spy.memberships[f.alice.ID],
			projects.MyProject{Project: *f.zeus, Status: models.ProjectMemberSuspended})
		defer func() { f.spy.memberships[f.alice.ID] = f.spy.memberships[f.alice.ID][:1] }()
		f.membership(t, f.alice, f.zeus, models.ProjectMemberSuspended)
		f.setRoles(t, f.alice, map[uint]string{f.zeus.ID: authz.ProjectLead})

		code, body, raw := f.get(t, f.alice, f.bobMember.ID)
		require.Equal(t, http.StatusOK, code, "seen through Apollo: %s", raw)
		assert.False(t, body.Data.CanManage)
		code, _, _ = f.get(t, f.alice, f.zeusAgent.ID)
		assert.Equal(t, http.StatusNotFound, code)
	})

	t.Run("an active Lead still sees and manages them", func(t *testing.T) {
		f.setRoles(t, f.alice, map[uint]string{f.apollo.ID: authz.ProjectLead})
		_, body, _ := f.get(t, f.alice, f.apolloAgent.ID)
		assert.True(t, body.Data.CanManage)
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

// The detail says what the agent can reach, for whoever sees the agent, and
// where it is suspended; the list leaves both out.
func TestMyAgents_Access(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	grant := func(app *models.App, assoc string, v any) {
		t.Helper()
		require.NoError(t, db.Model(&models.App{Model: gorm.Model{ID: app.ID}, ID: app.ID}).Association(assoc).Append(v))
	}
	idp := &models.MCPServer{Name: "Tickets", Slug: "tickets", DashboardState: models.MCPDashboardActive, AuthMode: models.MCPAuthJWT}
	idp.SetAuthDetails(models.MCPAuthDetails{TokenValidation: &models.MCPTokenValidation{Issuers: []string{"https://idp.example"}}})
	idp.UpstreamURL = "https://upstream.internal/mcp"
	require.NoError(t, db.Create(idp).Error)
	llm := &models.LLM{Name: "Claude EU", Vendor: models.ANTHROPIC, APIKey: "vendor-secret", Active: true, AllowedModels: []string{"claude-*"}, DefaultModel: "claude-x"}
	require.NoError(t, db.Create(llm).Error)
	tool := &models.Tool{Name: "Search", Slug: "search", ToolType: models.ToolTypeREST, Active: true, AvailableOperations: "find,get", AuthKey: "tool-secret", MCPAccessDisabled: true}
	require.NoError(t, db.Create(tool).Error)

	// Alice's agent reaches the IdP-governed server alone.
	grant(f.aliceAgent, "MCPServers", idp)
	code, body, raw := f.get(t, f.alice, f.aliceAgent.ID)
	require.Equal(t, http.StatusOK, code, raw)
	require.NotNil(t, body.Data.Access, raw)
	assert.Equal(t, []services.AgentMCPServer{{ID: idp.ID, Name: "Tickets", Slug: "tickets",
		Governance: models.MCPGovernance{Mode: models.MCPGovernanceIdP, Issuers: []string{"https://idp.example"}}}}, body.Data.Access.MCPServers)
	assert.Empty(t, body.Data.Access.Models)
	assert.Equal(t, services.AgentSuspendInIdP, body.Data.SuspendIn)

	// Apollo's agent also holds an LLM and a tool: Alice, a member, sees them.
	grant(f.apolloAgent, "MCPServers", idp)
	grant(f.apolloAgent, "LLMs", llm)
	grant(f.apolloAgent, "Tools", tool)
	code, body, raw = f.get(t, f.alice, f.apolloAgent.ID)
	require.Equal(t, http.StatusOK, code, raw)
	assert.Equal(t, []services.AgentModelRoute{{Kind: services.AgentRouteLLM, ID: llm.ID, Name: "Claude EU", Slug: "claude-eu", Models: []string{"claude-*"}, DefaultModel: "claude-x"}}, body.Data.Access.Models)
	assert.Equal(t, []services.AgentTool{{ID: tool.ID, Name: "Search", Slug: "search", RESTAccessEnabled: true, Operations: []string{"find", "get"}}}, body.Data.Access.Tools)
	assert.Equal(t, services.AgentSuspendInStudio, body.Data.SuspendIn)
	for _, secret := range []string{"vendor-secret", "tool-secret", "upstream.internal"} {
		assert.NotContains(t, raw, secret)
	}

	_, list, raw := f.list(t, f.alice, "")
	require.NotEmpty(t, list.Data)
	assert.NotContains(t, raw, "suspend_in")
	assert.NotContains(t, raw, "Claude EU")

	// What it reaches cannot be read: the agent still shows, and nobody can
	// tell where it is suspended.
	require.NoError(t, db.Migrator().DropTable(&models.AppPluginResource{}))
	code, body, raw = f.get(t, f.alice, f.aliceAgent.ID)
	require.Equal(t, http.StatusOK, code, raw)
	assert.Nil(t, body.Data.Access)
	assert.Equal(t, services.AgentSuspendInUnknown, body.Data.SuspendIn)
}

// The App's switch and the key's are told apart, in the detail and the list.
func TestMyAgents_AppAndKeySwitch(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	for _, tc := range []struct{ app, key bool }{{true, true}, {true, false}, {false, true}, {false, false}} {
		t.Run(fmt.Sprintf("app %t key %t", tc.app, tc.key), func(t *testing.T) {
			require.NoError(t, db.Model(&models.App{}).Where("id = ?", f.aliceAgent.ID).UpdateColumn("is_active", tc.app).Error)
			require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", f.aliceAgent.CredentialID).UpdateColumn("active", tc.key).Error)
			code, body, raw := f.get(t, f.alice, f.aliceAgent.ID)
			require.Equal(t, http.StatusOK, code, raw)
			assert.Equal(t, tc.app, body.Data.AppActive)
			assert.Equal(t, tc.key, body.Data.KeyActive)
			require.Len(t, body.Data.Bindings, 1)
			assert.Equal(t, !tc.key, body.Data.Bindings[0].SwitchedOff)
			_, list, _ := f.list(t, f.alice, "?scope=own")
			i := slices.IndexFunc(list.Data, func(a PortalAgent) bool { return a.ID == f.aliceAgent.ID })
			require.GreaterOrEqual(t, i, 0)
			assert.Equal(t, tc.app, list.Data[i].AppActive)
			assert.Equal(t, tc.key, list.Data[i].KeyActive)
		})
	}
}

// The agent's own key is one of its identities, switched off or not, without
// a stored binding: once, by its id only.
func TestMyAgents_OwnKeyIsAnIdentity(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	app := &models.App{Name: "keyed", Kind: models.AppKindAgent, AgentStatus: models.AgentStatusActive, OwnerType: models.AppOwnerUser, UserID: f.alice.ID, IsActive: true}
	cred, err := models.NewCredential()
	require.NoError(t, err)
	require.NoError(t, db.Create(cred).Error)
	app.CredentialID = cred.ID
	require.NoError(t, db.Create(app).Error)
	bindings := func() ([]AppBindingOutput, string) {
		t.Helper()
		code, body, raw := f.get(t, f.alice, app.ID)
		require.Equal(t, http.StatusOK, code, raw)
		return body.Data.Bindings, raw
	}
	setOn := func(on bool) {
		t.Helper()
		require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", cred.ID).UpdateColumn("active", on).Error)
	}

	value := strconv.FormatUint(uint64(cred.ID), 10)
	setOn(false)
	got, _ := bindings()
	assert.Equal(t, []AppBindingOutput{{Kind: models.AppBindingKey, Value: value, SwitchedOff: true, AssuranceLevels: []string{"key"}}}, got)

	setOn(true)
	got, raw := bindings()
	assert.Equal(t, []AppBindingOutput{{Kind: models.AppBindingKey, Value: value, ApprovalStatus: models.TokenBindingApproved, AssuranceLevels: []string{"key"}}}, got)
	assert.NotContains(t, raw, cred.Secret)

	// With a stored binding for the same key it shows once, as that one;
	// a binding of another kind with the same value is another identity.
	stored := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingKey, ClientID: value}
	require.NoError(t, models.CreateAppBinding(db, stored))
	client := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingOAuthClient, ClientID: value}
	require.NoError(t, models.CreateAppBinding(db, client))
	got, _ = bindings()
	require.Len(t, got, 2)
	assert.Equal(t, []uint{stored.ID, client.ID}, []uint{got[0].ID, got[1].ID})
	assert.False(t, got[0].SwitchedOff)
	_, err = f.a.service.SetAgentStatus(app.ID, models.AgentStatusSuspended, 0)
	require.NoError(t, err)
	got, _ = bindings()
	require.Len(t, got, 2)
	assert.True(t, got[0].SwitchedOff, "a suspended agent's key is off")
	assert.False(t, got[1].SwitchedOff)
	_, err = f.a.service.SetAgentStatus(app.ID, models.AgentStatusActive, 0)
	require.NoError(t, err)
	require.NoError(t, db.Unscoped().Delete(stored).Error)
	got, _ = bindings()
	require.Len(t, got, 2)
	assert.Equal(t, []string{models.AppBindingKey, models.AppBindingOAuthClient}, []string{got[0].Kind, got[1].Kind})
}

// Each identity of an agent says which assurance levels a call with it gets,
// to a read-only member and to a Lead alike.
func TestMyAgents_AssuranceLevels(t *testing.T) {
	f := newMyAgentsFixture(t)
	db := f.a.service.DB
	want := map[string][]string{
		models.AppBindingKey:         {"key"},
		models.AppBindingTokenClient: {"jwt", "delegated"},
		models.AppBindingOAuthClient: {"delegated"},
		models.AppBindingSPIFFE:      {"attested"},
	}
	for _, b := range []models.AppTokenBinding{
		{Kind: models.AppBindingTokenClient, IssuerID: 1, TenantID: "tenant-1", ClientID: "client-1"},
		{Kind: models.AppBindingOAuthClient, ClientID: "oauth-1"},
		{Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/agent", ApprovalStatus: models.TokenBindingPending},
	} {
		b.AppID = f.zeusAgent.ID
		require.NoError(t, models.CreateAppBinding(db, &b))
	}
	check := func(manages bool) {
		t.Helper()
		code, body, raw := f.get(t, f.bob, f.zeusAgent.ID)
		require.Equal(t, http.StatusOK, code, raw)
		assert.Equal(t, manages, body.Data.CanManage)
		got := map[string][]string{}
		for _, b := range body.Data.Bindings {
			got[b.Kind] = b.AssuranceLevels
		}
		assert.Equal(t, want, got)
	}
	check(false)
	f.setRoles(t, f.bob, map[uint]string{f.zeus.ID: models.ProjectRoleLead})
	check(true)
}
