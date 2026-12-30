//go:build enterprise
// +build enterprise

package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func modeOf(scope models.BudgetScope, id uint, mode string, limit float64) budget.EdgeBudgetSettings {
	return budget.EdgeBudgetSettings{Scope: scope, ScopeID: id, Mode: mode, Limit: &limit,
		BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}
}

// budgetsOf names the budgets of refusals.
func budgetsOf(t *testing.T, logOnly []*budget.Refusal) []string {
	t.Helper()
	out := []string{}
	for _, r := range logOnly {
		assert.Equal(t, models.BudgetModeLogOnly, r.Mode)
		assert.False(t, r.ResetsAt.IsZero())
		assert.NotZero(t, r.ScopeID)
		out = append(out, r.Budget)
	}
	return out
}

// Over a log-only budget requests go on and the refusal is returned. It hides
// no budget that refuses, and the hub's limit and mode hold over the
// configuration, also after a restart.
func TestBudgetLogOnly_OnTheEdge_Postgres(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newRefusalTest(t, db)
		x.svc.repo = database.NewRepository(db)
		x.now = time.Now()
		// 0 is what the configuration has while they are log-only.
		own, member := x.addApp(database.App{Name: "own"}), x.addApp(database.App{Name: "member", Kind: models.AppKindProjectMember})
		untouched, zero := x.addApp(database.App{Name: "untouched", MonthlyBudget: 1}), x.addApp(database.App{Name: "zero"})
		free := x.addApp(database.App{Name: "free"})
		llm := x.llm.ID
		usage := func(ids ...uint) map[uint32]AppBudgetData {
			out := map[uint32]AppBudgetData{}
			for _, id := range ids {
				out[uint32(id)] = AppBudgetData{Usage: 5, PeriodStart: x.from, PeriodEnd: x.to}
			}
			return out
		}
		const logOnly, enforce = models.BudgetModeLogOnly, models.BudgetModeEnforce
		payload := func(appMode, llmMode string) BudgetSyncPayload {
			p := BudgetSyncPayload{LLMIncluded: true, BlocksIncluded: true, IdentityIncluded: true,
				AppBudgets: usage(own, member, untouched),
				LLMBudgets: map[uint32]AppBudgetData{uint32(llm): {Usage: 5, PeriodStart: x.from, PeriodEnd: x.to, Limit: limitOf(0)}},
				Settings: &budget.EdgeSettings{Members: map[uint32]uint{uint32(member): 31}, Budgets: []budget.EdgeBudgetSettings{
					modeOf(models.BudgetScopeApp, own, appMode, 1), modeOf(models.BudgetScopeProjectMember, 31, appMode, 1),
					modeOf(models.BudgetScopeApp, zero, appMode, 0), modeOf(models.BudgetScopeLLM, llm, llmMode, 1),
				}}}
			if llmMode == enforce {
				p.LLMBudgets[uint32(llm)] = AppBudgetData{Usage: 5, PeriodStart: x.from, PeriodEnd: x.to, Limit: limitOf(1)}
			}
			return p
		}
		check := func(app uint, llmID *uint) ([]string, error) {
			t.Helper()
			refusals, err := x.svc.CheckBudgetLogOnly(app, llmID)
			_, _, statusErr := x.svc.CheckBudgetStatus(app, llmID, 0)
			assert.Equal(t, err == nil, statusErr == nil, "both ways to ask agree")
			return budgetsOf(t, refusals), err
		}
		passes := func(app uint, llmID *uint, want ...string) {
			t.Helper()
			got, err := check(app, llmID)
			require.NoError(t, err)
			assert.ElementsMatch(t, want, got)
		}

		x.sync(payload(logOnly, logOnly))
		trial := func(t *testing.T) {
			passes(own, nil, "app monthly budget")
			passes(member, nil, "monthly project allocation")
			passes(zero, nil, "app monthly budget")
			passes(own, &llm, "app monthly budget", "LLM monthly budget")
			passes(free, &llm, "LLM monthly budget")
			passes(free, nil)
			assert.NoError(t, x.svc.CheckLLMBudget(llm), "a judge's call")
			_, err := check(untouched, &llm)
			assert.ErrorContains(t, err, "budget exceeded", "a budget without a mode refuses")
		}
		trial(t)
		x.w.flush(nil) // stores the hub's figures
		x.restart()
		trial(t)

		// A log-only App budget does not hide the LLM's.
		x.sync(payload(logOnly, enforce))
		_, err := check(own, &llm)
		assert.ErrorContains(t, err, "LLM monthly budget exceeded")
		assert.Error(t, x.svc.CheckLLMBudget(llm))
		passes(own, nil, "app monthly budget")

		// Enforcing again, before the configuration says so.
		x.sync(payload(enforce, enforce))
		again := func(t *testing.T) {
			for _, app := range []uint{own, member} {
				_, err := check(app, nil)
				assert.ErrorContains(t, err, "current=5.00, estimated=0.00, limit=1.00", "at once, with the hub's spend")
			}
			_, err = check(free, &llm)
			assert.Error(t, err)
		}
		again(t)
		x.w.flush(nil)
		x.restart()
		again(t)

		// The block of a team refuses whatever the App's own budget does.
		p := payload(logOnly, logOnly)
		p.Blocks = map[uint32]string{uint32(own): "team monthly budget exceeded"}
		p.BlockBudgets = map[uint32]budget.BlockingBudget{uint32(own): {Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: 4, ResetsAt: x.next}}
		x.sync(p)
		_, err = check(own, nil)
		assert.EqualError(t, err, "budget exceeded: team monthly budget exceeded")

		// Spend in several currencies would refuse too.
		p = payload(logOnly, logOnly)
		p.AppBudgets, p.LLMBudgets = nil, nil
		p.Settings.Budgets = append(p.Settings.Budgets, modeOf(models.BudgetScopeApp, free, logOnly, 1000))
		p.Settings.Budgets[len(p.Settings.Budgets)-1].Block = "several currencies"
		x.sync(p)
		passes(free, nil, "app monthly budget")
	})
}

// A budget of 0 that enforces again refuses with the settings alone, exactly as
// with its block: the control plane may have failed to work out the blocks of
// that sync.
func TestBudgetOfZero_WithoutItsBlock_Postgres(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newRefusalTest(t, db)
		x.now = time.Now()
		own, member := x.addApp(database.App{Name: "own"}), x.addApp(database.App{Name: "member", Kind: models.AppKindProjectMember})
		agent, free := x.addApp(database.App{Name: "agent member"}), x.addApp(database.App{Name: "free"})
		llm := x.llm.ID
		payload := func(mode string) BudgetSyncPayload {
			none := budget.EdgeBudgetSettings{Scope: models.BudgetScopeApp, ScopeID: free, Mode: mode}
			return BudgetSyncPayload{Settings: &budget.EdgeSettings{
				Members: map[uint32]uint{uint32(member): 31, uint32(agent): 32},
				Budgets: []budget.EdgeBudgetSettings{none, modeOf(models.BudgetScopeApp, own, mode, 0), modeOf(models.BudgetScopeLLM, llm, mode, 0),
					modeOf(models.BudgetScopeProjectMember, 31, mode, 0), modeOf(models.BudgetScopeProjectMember, 32, mode, 0)},
			}}
		}
		logOnly := payload(models.BudgetModeLogOnly)
		logOnly.BlocksIncluded, logOnly.LLMIncluded = true, true // empty: nothing refuses
		logOnly.LLMBudgets = map[uint32]AppBudgetData{uint32(llm): {PeriodStart: x.from, PeriodEnd: x.to, Limit: limitOf(0)}}
		x.syncOnly(logOnly)
		for _, app := range []uint{own, member, agent} {
			refusals, err := x.svc.CheckBudgetLogOnly(app, &llm)
			require.NoError(t, err)
			assert.Len(t, budgetsOf(t, refusals), 2, "the App's and the LLM's are recorded")
		}
		assert.NoError(t, x.svc.CheckLLMBudget(llm))

		// refuses compares every refusal with the one of the block.
		refuses := func(t *testing.T) {
			t.Helper()
			want := func(name string, scope models.BudgetScope, id uint) budget.Refusal {
				return budget.Refusal{Budget: name, Scope: scope, ScopeID: id, ResetsAt: x.next, Mode: models.BudgetModeEnforce,
					BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}
			}
			x.refused(x.check(own, nil, 0), "budget exceeded: app monthly budget is 0", want("app monthly budget", models.BudgetScopeApp, own))
			x.refused(x.check(member, nil, 0), "budget exceeded: monthly project allocation is 0", want("monthly project allocation", models.BudgetScopeProjectMember, 31))
			x.refused(x.check(agent, nil, 0), "budget exceeded: app monthly budget is 0", want("app monthly budget", models.BudgetScopeProjectMember, 32))
			ofLLM := want("LLM monthly budget", models.BudgetScopeLLM, llm)
			x.refused(x.check(free, &llm, 0), "budget exceeded: LLM monthly budget exceeded (budget is 0)", ofLLM)
			x.refused(x.svc.CheckLLMBudget(llm), "budget exceeded: LLM monthly budget exceeded (budget is 0)", ofLLM)
			assert.NoError(t, x.check(free, nil, 0), "a mode without an amount is no limit")
		}
		enforce := payload(models.BudgetModeEnforce)
		x.syncOnly(enforce) // neither the App blocks nor the LLM blocks
		refuses(t)
		x.restart()
		refuses(t)

		enforce.BlocksIncluded, enforce.LLMIncluded = true, true
		enforce.Blocks = map[uint32]string{uint32(own): "app monthly budget is 0", uint32(member): "monthly project allocation is 0", uint32(agent): "app monthly budget is 0"}
		enforce.BlockBudgets = map[uint32]budget.BlockingBudget{
			uint32(own):    {Budget: "app monthly budget", Scope: models.BudgetScopeApp, ScopeID: own, ResetsAt: x.next},
			uint32(member): {Budget: "monthly project allocation", Scope: models.BudgetScopeProjectMember, ScopeID: 31, ResetsAt: x.next},
			uint32(agent):  {Budget: "app monthly budget", Scope: models.BudgetScopeProjectMember, ScopeID: 32, ResetsAt: x.next},
		}
		enforce.LLMBlocks = map[uint32]string{uint32(llm): "LLM monthly budget exceeded (budget is 0)"}
		enforce.LLMBlockBudgets = map[uint32]budget.BlockingBudget{uint32(llm): {Budget: "LLM monthly budget", Scope: models.BudgetScopeLLM, ScopeID: llm, ResetsAt: x.next}}
		x.syncOnly(enforce)
		refuses(t)

		// Without a budget, nothing refuses.
		open := payload(models.BudgetModeEnforce)
		for i := range open.Settings.Budgets {
			open.Settings.Budgets[i].Limit = nil
		}
		open.BlocksIncluded, open.LLMIncluded = true, true
		x.syncOnly(open)
		for _, app := range []uint{own, member, agent, free} {
			assert.NoError(t, x.check(app, &llm, 0))
		}
	})
}

func TestIdentityBudgetLogOnly_OnTheEdge(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newRefusalTest(t, db)
		x.svc.repo = database.NewRepository(db)
		of := func(id uint, scope, key string) budget.IdentityBudgetData {
			return budget.IdentityBudgetData{ID: id, Scope: scope, Key: key, Limit: 1, Usage: 1, PeriodStart: x.from, PeriodEnd: x.to, Block: "spent"}
		}
		user, codex, mixed := of(21, models.IdentityBudgetUser, "5"), of(22, models.IdentityBudgetAgentType, "codex"), of(23, models.IdentityBudgetUser, "6")
		mixed.MixedCurrency = true
		x.sync(BudgetSyncPayload{IdentityIncluded: true, IdentityBudgets: []budget.IdentityBudgetData{codex},
			LogOnlyIdentityBudgets: []budget.IdentityBudgetData{user, mixed},
			Settings: &budget.EdgeSettings{Budgets: []budget.EdgeBudgetSettings{
				{Scope: models.BudgetScopeIdentity, ScopeID: 21, Mode: models.BudgetModeLogOnly}, {Scope: models.BudgetScopeIdentity, ScopeID: 23, Mode: models.BudgetModeLogOnly}}}})
		verify := func(t *testing.T) {
			for _, id := range []uint{5, 6} {
				require.NoError(t, x.svc.CheckIdentityBudget(id, ""))
				got, err := x.svc.CheckIdentityBudgetLogOnly(id, "")
				require.NoError(t, err)
				assert.Equal(t, []string{"user monthly budget"}, budgetsOf(t, got))
			}
			_, err := x.svc.CheckIdentityBudgetLogOnly(5, "codex")
			assert.EqualError(t, err, "budget exceeded: spent", "the agent type's budget, behind the user's")
			assert.Error(t, x.svc.CheckIdentityBudget(5, "codex"))
			got, err := x.svc.CheckIdentityBudgetLogOnly(9, "")
			assert.NoError(t, err)
			assert.Empty(t, got)
		}
		verify(t)
		x.restart()
		verify(t)
	})
}

// What plugins and the budget status say of a log-only budget is its amount,
// not the configuration's 0.
func TestBudgetLogOnly_AmountIsReported(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newRefusalTest(t, db)
		x.svc.repo = database.NewRepository(db)
		old := edgeBudgetDetails
		t.Cleanup(func() { edgeBudgetDetails = old })
		app := x.addApp(database.App{Name: "own"})
		edgeBudgetDetails = &BudgetDetails{}
		edgeBudgetDetails.store(budgetDetails{Budgets: []budget.EdgeBudgetSettings{
			modeOf(models.BudgetScopeApp, app, models.BudgetModeLogOnly, 7), modeOf(models.BudgetScopeLLM, 77, models.BudgetModeLogOnly, 8)}})
		x.svc.details = nil
		st, err := x.svc.GetBudgetStatus(app, nil)
		require.NoError(t, err)
		assert.Equal(t, 7.0, st.MonthlyBudget)
		m := &MicrogatewayManagementServer{}
		assert.Equal(t, 7.0, m.convertAppToPB(&database.App{Model: gorm.Model{ID: app}}).MonthlyBudget)
		assert.Equal(t, 8.0, *m.convertLLMToPB(&database.LLM{Model: gorm.Model{ID: 77}}).MonthlyBudget)
		assert.Equal(t, 3.0, m.convertAppToPB(&database.App{Model: gorm.Model{ID: app + 1}, MonthlyBudget: 3}).MonthlyBudget)
	})
}

// The hub sends the spend of a log-only budget with a budget of 0: an edge has
// it when the budget enforces again.
func TestEdgeSync_SeedsSpendOfALogOnlyBudget(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		require.NoError(t, NewEdgeSyncService(db, "ns").SyncConfiguration(&pb.ConfigurationSnapshot{Version: "1", Apps: []*pb.AppConfig{
			{Id: 41, Name: "trial", IsActive: true, Namespace: "ns", CurrentPeriodUsage: 5}, {Id: 42, Name: "none", IsActive: true, Namespace: "ns"}}}))
		var rows []database.BudgetUsage
		require.NoError(t, db.Where("app_id IN ?", []uint{41, 42}).Find(&rows).Error)
		require.Len(t, rows, 1)
		assert.EqualValues(t, 41, rows[0].AppID)
		assert.Equal(t, 50000.0, rows[0].TotalCost)
	})
}

// Check returns the first refusal, as a budget service without settings does.
func (b *IdentityBudgets) Check(userID uint, agentType string) error {
	for _, r := range b.Refusals(userID, agentType) {
		if r.noDetails {
			return r.Err
		}
		return &r.Refusal
	}
	return nil
}
