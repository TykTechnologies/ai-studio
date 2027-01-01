package grpc

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEdgeRefuser is a budget service that says which budget a block is of.
type fakeEdgeRefuser struct {
	fakeEdgeBudget
	refusals map[uint]error
}

func (f *fakeEdgeRefuser) EdgeRefusals() (map[uint]error, error) { return f.refusals, f.err }

func (s *identitySyncTest) restart(src EdgeBudgetSource) {
	s.svc = NewBudgetSyncService(s.db, s.svc.eventBus)
	s.svc.now = func() time.Time { return s.now }
	s.svc.SetEdgeBudgetSource(src)
}

// A block comes with the budget that is used up, unless there is none: its
// spend is in several currencies.
func TestBudgetSyncService_BlockBudgets(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.AutoMigrate(&models.LLM{}))
	zero, one := 0.0, 1.0
	apps := []models.App{{Name: "zero", MonthlyBudget: &zero}, {Name: "member", ManagedByProject: true, MonthlyBudget: &zero},
		{Name: "team"}, {Name: "mixed"}}
	for i := range apps {
		require.NoError(t, s.db.Create(&apps[i]).Error)
	}
	for _, llm := range []models.LLM{{ID: 1, Name: "zero", MonthlyBudget: &zero}, {ID: 2, Name: "spent", MonthlyBudget: &one, BudgetPeriod: "weekly"},
		{ID: 3, Name: "mixed", MonthlyBudget: &one}, {ID: 4, Name: "within", MonthlyBudget: &one}} {
		require.NoError(t, s.db.Create(&llm).Error)
	}
	at := s.now.Add(-time.Hour)
	s.add(models.LLMChatRecord{AppID: 90, LLMID: 2, Cost: 10000, TimeStamp: at})
	s.add(models.LLMChatRecord{AppID: 90, LLMID: 3, Cost: 10000, TimeStamp: at})
	s.add(models.LLMChatRecord{AppID: 90, LLMID: 3, Cost: 10000, Currency: "EUR", TimeStamp: at})

	next := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	refusal := func(name string, scope models.BudgetScope, id uint, text string) error {
		return &budget.Refusal{Budget: name, Scope: scope, ScopeID: id, ResetsAt: next, Mode: models.BudgetModeLogOnly, Err: errors.New(text)}
	}
	src := &fakeEdgeRefuser{refusals: map[uint]error{
		apps[0].ID: refusal("app monthly budget", models.BudgetScopeApp, apps[0].ID, "app monthly budget is 0"),
		apps[1].ID: refusal("app monthly budget", models.BudgetScopeProjectMember, 31, "app monthly budget is 0"),
		apps[2].ID: fmt.Errorf("checking: %w", refusal("team monthly budget", models.BudgetScopeTeam, 4, "team monthly budget exceeded")),
		apps[3].ID: errors.New("several currencies"),
	}}
	s.restart(src)
	p, _ := s.sync()
	id := func(i int) uint32 { return uint32(apps[i].ID) }
	assert.Equal(t, map[uint32]string{id(0): "app monthly budget is 0", id(1): "monthly project allocation is 0",
		id(2): "checking: team monthly budget exceeded", id(3): "several currencies"}, p.Blocks)
	assert.Equal(t, map[uint32]budget.BlockingBudget{
		id(0): {Budget: "app monthly budget", Scope: models.BudgetScopeApp, ScopeID: apps[0].ID, ResetsAt: next},
		id(1): {Budget: "monthly project allocation", Scope: models.BudgetScopeProjectMember, ScopeID: 31, ResetsAt: next},
		id(2): {Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: 4, ResetsAt: next},
	}, p.BlockBudgets)

	require.Len(t, p.LLMBlocks, 3)
	require.Len(t, p.LLMBlockBudgets, 2)
	assert.WithinDuration(t, next, p.LLMBlockBudgets[1].ResetsAt, 0)
	assert.WithinDuration(t, time.Date(2026, 9, 21, 0, 0, 0, 0, time.UTC), p.LLMBlockBudgets[2].ResetsAt, 0)
	weekly := p.LLMBlockBudgets[2]
	weekly.ResetsAt = time.Time{}
	assert.Equal(t, budget.BlockingBudget{Budget: "LLM weekly budget", Scope: models.BudgetScopeLLM, ScopeID: 2}, weekly)

	src.err = errors.New("db down")
	p, _ = s.sync()
	assert.False(t, p.BlocksIncluded)
	assert.Empty(t, p.BlockBudgets)
	assert.Len(t, p.LLMBlockBudgets, 2)

	// A budget service without details sends blocks alone.
	s.restart(&fakeEdgeBudget{blocks: map[uint]string{apps[0].ID: "app monthly budget is 0"}})
	p, _ = s.sync()
	assert.Len(t, p.Blocks, 1)
	assert.Empty(t, p.BlockBudgets)
}

// A budget that switches to a cheaper model is still a block, which is all that an
// older edge reads. Newer ones read beside it that it only switches, and every such
// budget of the App. One that blocks holds over the others.
func TestBudgetSyncService_BlocksThatSwitch(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.AutoMigrate(&models.LLM{}))
	one, hard := 1.0, 3.0
	switches := models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &hard}
	for id, spent := range map[uint]float64{1: 2, 2: 3, 3: 2} { // under the hard limit, at it, and a budget that blocks
		require.NoError(t, s.db.Create(&models.LLM{ID: id, Name: fmt.Sprint("llm ", id), MonthlyBudget: &one}).Error)
		s.add(models.LLMChatRecord{AppID: 90, LLMID: id, Cost: spent * 10000, TimeStamp: s.now.Add(-time.Hour)})
		if id != 3 {
			require.NoError(t, s.db.Create(&models.BudgetBehaviour{Scope: models.BudgetScopeLLM, ScopeID: id, BudgetExhaustion: switches}).Error)
		}
	}
	refusal := func(scope models.BudgetScope, e models.BudgetExhaustion) *budget.Refusal {
		return &budget.Refusal{Budget: string(scope) + " monthly budget", Scope: scope, ScopeID: 4, BudgetExhaustion: e, Err: errors.New(string(scope) + " monthly budget exceeded")}
	}
	block := models.BudgetExhaustion{Action: models.BudgetActionBlock}
	s.restart(&fakeEdgeRefuser{refusals: map[uint]error{
		1: refusal(models.BudgetScopeTeam, switches),
		2: budget.Combine(refusal(models.BudgetScopeTeam, switches), refusal(models.BudgetScopeProject, switches)),
		3: budget.Combine(refusal(models.BudgetScopeTeam, block), refusal(models.BudgetScopeProject, switches)),
		4: budget.Combine(refusal(models.BudgetScopeTeam, switches), refusal(models.BudgetScopeProject, block)),
	}})
	p, _ := s.sync()

	assert.Equal(t, map[uint32]string{1: "team monthly budget exceeded", 2: "team monthly budget exceeded",
		3: "team monthly budget exceeded", 4: "project monthly budget exceeded"}, p.Blocks, "an older edge refuses them all")
	of := func(scope models.BudgetScope, switches bool, more ...budget.BlockingBudget) budget.BlockingBudget {
		return budget.BlockingBudget{Budget: string(scope) + " monthly budget", Scope: scope, ScopeID: 4, Downgrade: switches, More: more}
	}
	assert.Equal(t, map[uint32]budget.BlockingBudget{
		1: of(models.BudgetScopeTeam, true),
		2: of(models.BudgetScopeTeam, true, of(models.BudgetScopeProject, true)),
		3: of(models.BudgetScopeTeam, false),
		4: of(models.BudgetScopeProject, false),
	}, p.BlockBudgets)

	assert.Len(t, p.LLMBlocks, 3, "an older edge refuses them all")
	for id, want := range map[uint32]bool{1: true, 2: false, 3: false} {
		assert.Equal(t, want, p.LLMBlockBudgets[id].Downgrade, "LLM %d", id)
	}
}

// Edges get the settings that change a refusal, and which member an App is of.
func TestBudgetSyncService_Settings(t *testing.T) {
	s := newIdentitySyncTest(t)
	p, _ := s.sync()
	assert.Equal(t, &budget.EdgeSettings{}, p.Settings, "sent when empty: earlier ones are gone")

	limit := 20.0
	downgrade := models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}
	block := models.BudgetExhaustion{Action: models.BudgetActionBlock}
	for _, b := range []models.BudgetBehaviour{
		{Scope: models.BudgetScopeApp, ScopeID: 1, Thresholds: []int{50}, BudgetExhaustion: block},
		{Scope: models.BudgetScopeApp, ScopeID: 2, Mode: models.BudgetModeEnforce, BudgetExhaustion: block},
		{Scope: models.BudgetScopeIdentity, ScopeID: 3, Mode: models.BudgetModeLogOnly, BudgetExhaustion: block},
		{Scope: models.BudgetScopeTeam, ScopeID: 1, BudgetExhaustion: downgrade},
	} {
		require.NoError(t, s.db.Create(&b).Error)
	}
	ten, project := 10.0, uint(7)
	apps := []models.App{{Name: "member", ManagedByProject: true, ProjectID: &project, MonthlyBudget: &ten},
		{Name: "no budget", ManagedByProject: true, ProjectID: &project}, {Name: "pinned", ProjectID: &project, MonthlyBudget: &ten}}
	for i := range apps {
		require.NoError(t, s.db.Create(&apps[i]).Error)
	}
	var members []uint
	for _, m := range []models.ProjectMember{{ProjectID: 7, UserID: 1, AppID: &apps[0].ID}, {ProjectID: 7, UserID: 1, AppID: &apps[0].ID},
		{ProjectID: 8, UserID: 1, AppID: &apps[0].ID}, {ProjectID: 7, UserID: 2, AppID: &apps[1].ID}, {ProjectID: 7, UserID: 3, AppID: &apps[2].ID}} {
		require.NoError(t, s.db.Create(&m).Error)
		members = append(members, m.ID)
	}
	p, _ = s.sync()
	require.NotNil(t, p.Settings)
	assert.Equal(t, map[uint32]uint{uint32(apps[0].ID): members[1]}, p.Settings.Members)
	assert.ElementsMatch(t, []budget.EdgeBudgetSettings{
		{Scope: models.BudgetScopeIdentity, ScopeID: 3, Mode: models.BudgetModeLogOnly, BudgetExhaustion: block},
		{Scope: models.BudgetScopeTeam, ScopeID: 1, BudgetExhaustion: downgrade},
	}, p.Settings.Budgets)

	// Without the settings a log-only budget could be sent as one to enforce,
	// so edges keep all they have.
	s.add(models.LLMChatRecord{AppID: apps[0].ID, Cost: 10000, TimeStamp: s.now.Add(-time.Hour)})
	require.NoError(t, s.db.Migrator().DropTable(&models.BudgetBehaviour{}))
	p, _ = s.sync()
	assert.Nil(t, p.Settings)
	assert.Len(t, p.AppBudgets, 1, "the spend is sent")
	assert.False(t, p.BlocksIncluded || p.LLMIncluded || p.IdentityIncluded)
}

// The leader hands the figures it sends to the alerts, outside the sync.
func TestBudgetSyncService_IdentityAlerts(t *testing.T) {
	s := newIdentitySyncTest(t)
	got := make(chan []budget.IdentityBudgetData, 4)
	hold := make(chan struct{})
	s.svc.SetIdentityAlerts(func(all []budget.IdentityBudgetData) { got <- all; <-hold })
	s.set(models.IdentityBudgetUser, "5", 1, "")
	s.set(models.IdentityBudgetAgentType, "codex", 1, "")
	at := s.now.Add(-time.Hour)
	s.add(identityRecord(1, 5, "verified", "codex", "token", 5000, at))
	eur := identityRecord(1, 0, "", "codex", "token", 5000, at)
	eur.Currency = "EUR"
	s.add(eur)

	_, data := s.sync()
	user, codex := data["user:5"], data["agent_type:codex"]
	assert.NotZero(t, user.ID)
	assert.NotEqual(t, user.ID, codex.ID)
	assert.False(t, user.MixedCurrency)
	assert.True(t, codex.MixedCurrency)
	assert.Len(t, <-got, 2)

	// A mail server that does not answer holds up no sync, and one run is enough.
	s.sync()
	assert.Empty(t, got)
	close(hold)
	require.Eventually(t, func() bool { s.sync(); return len(got) > 0 }, time.Second, time.Millisecond)
	// The last sync may have started another run.
	require.Eventually(t, func() bool { return !s.svc.identityAlerting.Load() }, time.Second, time.Millisecond)

	replicas.SetBackend(&fakeLeadership{})
	t.Cleanup(func() { replicas.SetBackend(nil) })
	for len(got) > 0 {
		<-got
	}
	s.svc.aggregateAndPublish()
	assert.Never(t, func() bool { return len(got) > 0 }, 50*time.Millisecond, 10*time.Millisecond, "another replica leads")
}

// Edges get every session cap with the Enterprise budget service, also none,
// and also when the blocks cannot be read.
func TestBudgetSyncService_SessionCaps(t *testing.T) {
	s := newIdentitySyncTest(t)
	require.NoError(t, s.db.AutoMigrate(&models.SessionCap{}))
	p, _ := s.sync()
	assert.True(t, p.SessionCapsIncluded, "sent when empty: earlier ones are gone")
	assert.Empty(t, p.SessionCaps)

	for _, c := range []models.SessionCap{{Scope: models.SessionCapProject, ScopeID: "7", Amount: 2},
		{Scope: models.SessionCapAgentType, ScopeID: "codex", Amount: 0.5},
		{Scope: models.SessionCapProject, ScopeID: "7", Amount: 1, AutonomyClass: models.AutonomyAutonomous}} {
		require.NoError(t, s.db.Create(&c).Error)
	}
	s.restart(&fakeEdgeBudget{err: errors.New("db down")})
	p, _ = s.sync()
	assert.True(t, p.SessionCapsIncluded)
	block := models.BudgetExhaustion{Action: models.BudgetActionBlock}
	assert.Equal(t, []budget.SessionCapData{{Scope: "project", ScopeID: "7", Amount: 2, BudgetExhaustion: block},
		{Scope: "agent_type", ScopeID: "codex", Amount: 0.5, BudgetExhaustion: block}}, p.SessionCaps, "an older edge takes all of these for every session")
	assert.Equal(t, []budget.SessionCapData{{Scope: "project", ScopeID: "7", Amount: 1, AutonomyClass: "autonomous", BudgetExhaustion: block}}, p.SessionClassCaps)

	require.NoError(t, s.db.Migrator().DropTable(&models.SessionCap{}))
	p, _ = s.sync()
	assert.False(t, p.SessionCapsIncluded, "edges keep the ones they have")
}
