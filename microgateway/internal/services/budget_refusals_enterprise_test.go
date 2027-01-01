//go:build enterprise
// +build enterprise

package services

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type refusalTest struct {
	*spendRestartTest
	next time.Time // when a monthly period starts again
}

func newRefusalTest(t *testing.T, db *gorm.DB) *refusalTest {
	x := &refusalTest{spendRestartTest: newSpendRestartTest(t, db)}
	x.next = x.to.Add(time.Second)
	x.restart()
	return x
}

func (x *refusalTest) addApp(app database.App) uint {
	x.t.Helper()
	app.IsActive = true
	require.NoError(x.t, x.svc.db.Create(&app).Error)
	return app.ID
}

// refused checks that err is the refusal of a budget with this text.
func (x *refusalTest) refused(err error, text string, want budget.Refusal) {
	x.t.Helper()
	var r *budget.Refusal
	require.ErrorAs(x.t, err, &r)
	assert.Equal(x.t, text, err.Error())
	assert.True(x.t, want.ResetsAt.Equal(r.ResetsAt), "resets at %v, not %v", r.ResetsAt, want.ResetsAt)
	got := *r
	got.Err, got.ResetsAt, want.ResetsAt = nil, time.Time{}, time.Time{}
	assert.Equal(x.t, want, got)
}

func (x *refusalTest) check(app uint, llm *uint, estimated float64) error {
	_, _, err := x.svc.CheckBudgetStatus(app, llm, estimated)
	return err
}

func TestBudgetRefusals_OnTheEdge_Postgres(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newRefusalTest(t, db)
		own := x.addApp(database.App{Name: "own", MonthlyBudget: 10, BudgetPeriod: "daily"})
		member := x.addApp(database.App{Name: "member", MonthlyBudget: 10, Kind: models.AppKindProjectMember})
		agent := x.addApp(database.App{Name: "agent member", MonthlyBudget: 10})
		blocked := x.addApp(database.App{Name: "team"})
		inProject := x.addApp(database.App{Name: "project"})
		mixed := x.addApp(database.App{Name: "mixed"})
		x.now = time.Now()
		_, dayEnds := calculateBudgetPeriod("daily", nil, x.now)

		// Before any sync, and with an older control plane, a refusal has what
		// the edge knows itself.
		x.refused(x.check(own, nil, 11), "budget exceeded: current=0.00, estimated=11.00, limit=10.00",
			budget.Refusal{Budget: "app daily budget", Scope: models.BudgetScopeApp, ScopeID: own, ResetsAt: dayEnds.Add(time.Second)})
		x.refused(x.check(member, nil, 11), "budget exceeded: project allocation exceeded: current=0.00, estimated=11.00, limit=10.00",
			budget.Refusal{Budget: "monthly project allocation", Scope: models.BudgetScopeProjectMember, ResetsAt: x.next})
		x.sync(BudgetSyncPayload{Blocks: map[uint32]string{uint32(blocked): "team monthly budget exceeded"}})
		err := x.check(blocked, nil, 0)
		assert.EqualError(t, err, "budget exceeded: team monthly budget exceeded")
		assert.NotErrorAs(t, err, new(*budget.Refusal))

		limit := 20.0
		downgrade := models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}
		llm := uint32(x.llm.ID)
		payload := BudgetSyncPayload{
			Blocks: map[uint32]string{uint32(blocked): "team monthly budget exceeded", uint32(inProject): "project monthly budget exceeded",
				uint32(mixed): "several currencies"},
			BlockBudgets: map[uint32]budget.BlockingBudget{
				uint32(blocked):   {Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: 4, ResetsAt: x.next, Downgrade: true},
				uint32(inProject): {Budget: "project monthly budget", Scope: models.BudgetScopeProject, ScopeID: 5, ResetsAt: x.next},
			},
			LLMBlocks:        map[uint32]string{77: "LLM weekly budget exceeded"},
			LLMBlockBudgets:  map[uint32]budget.BlockingBudget{77: {Budget: "LLM weekly budget", Scope: models.BudgetScopeLLM, ScopeID: 77, ResetsAt: x.next}},
			LLMBudgets:       map[uint32]AppBudgetData{llm: {Usage: 1, PeriodStart: x.from, PeriodEnd: x.to, Limit: limitOf(1)}},
			IdentityIncluded: true,
			IdentityBudgets: []budget.IdentityBudgetData{
				{ID: 21, Scope: models.IdentityBudgetUser, Key: "5", Limit: 1, Usage: 1, PeriodStart: x.from, PeriodEnd: x.to, Block: "user monthly budget exceeded"},
				{ID: 22, Scope: models.IdentityBudgetAgentType, Key: "codex", Limit: 0, PeriodStart: x.from, PeriodEnd: x.to, MixedCurrency: true,
					Block: "agent type monthly budget exceeded (budget is 0)"},
				{ID: 23, Scope: models.IdentityBudgetUser, Key: "6", Limit: 1, PeriodStart: x.from, PeriodEnd: x.to, Block: "several currencies", MixedCurrency: true},
			},
			Settings: &budget.EdgeSettings{
				Members: map[uint32]uint{uint32(member): 31, uint32(agent): 32},
				Budgets: []budget.EdgeBudgetSettings{
					{Scope: models.BudgetScopeApp, ScopeID: own, BudgetExhaustion: downgrade},
					{Scope: models.BudgetScopeProjectMember, ScopeID: 31, BudgetExhaustion: downgrade},
					{Scope: models.BudgetScopeTeam, ScopeID: 4, BudgetExhaustion: downgrade},
					{Scope: models.BudgetScopeIdentity, ScopeID: 21, BudgetExhaustion: downgrade},
				},
			},
		}
		verify := func(t *testing.T, user models.BudgetExhaustion) {
			x.refused(x.check(own, nil, 11), "budget exceeded: current=0.00, estimated=11.00, limit=10.00",
				budget.Refusal{Budget: "app daily budget", Scope: models.BudgetScopeApp, ScopeID: own, ResetsAt: dayEnds.Add(time.Second), BudgetExhaustion: downgrade})
			x.refused(x.check(member, nil, 11), "budget exceeded: project allocation exceeded: current=0.00, estimated=11.00, limit=10.00",
				budget.Refusal{Budget: "monthly project allocation", Scope: models.BudgetScopeProjectMember, ScopeID: 31, ResetsAt: x.next, BudgetExhaustion: downgrade})
			x.refused(x.check(agent, nil, 11), "budget exceeded: current=0.00, estimated=11.00, limit=10.00",
				budget.Refusal{Budget: "app monthly budget", Scope: models.BudgetScopeProjectMember, ScopeID: 32, ResetsAt: x.next})
			x.refused(x.check(blocked, nil, 0), "budget exceeded: team monthly budget exceeded",
				budget.Refusal{Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: 4, ResetsAt: x.next, BudgetExhaustion: downgrade})
			x.refused(x.check(inProject, nil, 0), "budget exceeded: project monthly budget exceeded",
				budget.Refusal{Budget: "project monthly budget", Scope: models.BudgetScopeProject, ScopeID: 5, ResetsAt: x.next})
			err := x.check(mixed, nil, 0)
			assert.Error(t, err)
			assert.NotErrorAs(t, err, new(*budget.Refusal), "no budget is used up")
			x.refused(x.svc.CheckLLMBudget(77), "budget exceeded: LLM weekly budget exceeded",
				budget.Refusal{Budget: "LLM weekly budget", Scope: models.BudgetScopeLLM, ScopeID: 77, ResetsAt: x.next})
			x.refused(x.svc.CheckIdentityBudget(5, ""), "budget exceeded: user monthly budget exceeded",
				budget.Refusal{Budget: "user monthly budget", Scope: models.BudgetScopeIdentity, ScopeID: 21, ResetsAt: x.next, BudgetExhaustion: user})
			x.refused(x.svc.CheckIdentityBudget(0, "codex"), "budget exceeded: agent type monthly budget exceeded (budget is 0)",
				budget.Refusal{Budget: "agent type monthly budget", Scope: models.BudgetScopeIdentity, ScopeID: 22, ResetsAt: x.next})
			err = x.svc.CheckIdentityBudget(6, "")
			assert.EqualError(t, err, "budget exceeded: several currencies")
			assert.NotErrorAs(t, err, new(*budget.Refusal))
		}
		x.sync(payload)
		verify(t, downgrade)
		x.refused(x.svc.CheckLLMBudget(x.llm.ID), "budget exceeded: LLM monthly budget exceeded: current=1.00, estimated=0.00, limit=1.00",
			budget.Refusal{Budget: "LLM monthly budget", Scope: models.BudgetScopeLLM, ScopeID: x.llm.ID, ResetsAt: x.next})

		// A restarted edge without its control plane has the same details.
		x.restart()
		// Its spend was not stored: it can be over the hard limit.
		verify(t, models.BudgetExhaustion{Action: models.BudgetActionBlock})

		// A sync that could not read the settings leaves them; one with an
		// empty set takes them back.
		payload.Settings = nil
		x.sync(payload)
		verify(t, downgrade)
		x.sync(BudgetSyncPayload{Settings: &budget.EdgeSettings{}})
		x.refused(x.check(member, nil, 11), "budget exceeded: project allocation exceeded: current=0.00, estimated=11.00, limit=10.00",
			budget.Refusal{Budget: "monthly project allocation", Scope: models.BudgetScopeProjectMember, ResetsAt: x.next})
		var stored database.BudgetDetails
		require.NoError(t, x.svc.db.Take(&stored).Error)
		assert.Equal(t, "{}", stored.Data)
	})
}

// Blocks of teams and projects that only switch the model pass, each with its model;
// one that blocks refuses, wherever it stands. An older edge reads the blocks only and
// refuses, and so does a newer one without the settings that say what to switch to.
func TestBudgetRefusals_BlocksThatSwitch(t *testing.T) {
	next := time.Now().Add(time.Hour)
	hard := 20.0
	exhaustion := func(model string) models.BudgetExhaustion {
		return models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: model, HardLimit: &hard}
	}
	team := budget.BlockingBudget{Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: 4, ResetsAt: next, Downgrade: true}
	project := budget.BlockingBudget{Budget: "project monthly budget", Scope: models.BudgetScopeProject, ScopeID: 5, ResetsAt: next, Downgrade: true}
	blocks := func(b budget.BlockingBudget) budget.BlockingBudget { b.Downgrade = false; return b }
	and := func(b, more budget.BlockingBudget) budget.BlockingBudget {
		b.More = []budget.BlockingBudget{more}
		return b
	}
	settings := &budget.EdgeSettings{Budgets: []budget.EdgeBudgetSettings{
		{Scope: models.BudgetScopeTeam, ScopeID: 4, BudgetExhaustion: exhaustion("t")},
		{Scope: models.BudgetScopeProject, ScopeID: 5, BudgetExhaustion: exhaustion("p")},
	}}
	for name, c := range map[string]struct {
		of   budget.BlockingBudget
		want []string // the models, none: refused
	}{
		"team":                      {team, []string{"t"}},
		"project":                   {project, []string{"p"}},
		"both":                      {and(team, project), []string{"t", "p"}},
		"both, the team blocks":     {and(blocks(team), project), nil},
		"both, the project blocks":  {and(team, blocks(project)), nil},
		"team at its hard limit":    {blocks(team), nil},
		"project at its hard limit": {blocks(project), nil},
	} {
		t.Run(name, func(t *testing.T) {
			// check is a request on a new edge that read only what read keeps of the sync.
			check := func(read func(*BudgetSyncPayload)) ([]*budget.Refusal, error) {
				t.Helper()
				x := newRefusalTest(t, setupEdgeSyncTestDB(t))
				app := x.addApp(database.App{Name: "app"})
				p := BudgetSyncPayload{Blocks: map[uint32]string{uint32(app): "monthly budget exceeded"},
					BlockBudgets: map[uint32]budget.BlockingBudget{uint32(app): c.of}, Settings: settings}
				if read != nil {
					read(&p)
				}
				x.sync(p)
				assert.Error(t, x.check(app, nil, 0), "who cannot switch refuses")
				return x.svc.CheckBudgetLogOnly(app, nil)
			}
			passed, err := check(nil)
			if c.want == nil {
				var r *budget.Refusal
				require.ErrorAs(t, err, &r)
				assert.False(t, r.Downgrades())
			} else {
				require.NoError(t, err)
				var got []string
				for _, r := range passed {
					assert.True(t, r.Downgrades())
					got = append(got, r.Model)
				}
				assert.Equal(t, c.want, got)
			}

			_, err = check(func(p *BudgetSyncPayload) { p.BlockBudgets, p.Settings = nil, nil })
			assert.Error(t, err, "an older edge")
			_, err = check(func(p *BudgetSyncPayload) { p.Settings = nil })
			assert.Error(t, err, "no settings")
		})
	}
}

// Details are written when they change, and again after a failed write.
func TestBudgetDetails_StoredOnChange(t *testing.T) {
	x := newRefusalTest(t, setupEdgeSyncTestDB(t))
	payload := func(id uint) BudgetSyncPayload {
		return BudgetSyncPayload{Settings: &budget.EdgeSettings{Members: map[uint32]uint{1: id}}}
	}
	stored := func() (data string) {
		require.NoError(t, x.svc.db.Model(&database.BudgetDetails{}).Pluck("data", &data).Error)
		return data
	}
	x.sync(BudgetSyncPayload{})
	assert.Empty(t, stored(), "nothing to store")
	x.sync(payload(1))
	first := stored()
	assert.NotEmpty(t, first)
	require.NoError(t, x.svc.db.Model(&database.BudgetDetails{}).Where("1 = 1").Update("data", "marker").Error)
	x.sync(payload(1))
	assert.Equal(t, "marker", stored(), "unchanged")

	require.NoError(t, x.svc.db.Migrator().RenameTable("budget_details", "away"))
	x.sync(payload(2))
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", "budget_details"))
	x.sync(payload(2))
	assert.Contains(t, stored(), `"1":2`)
}

// Stored details that cannot be read at first neither replace what a sync has
// brought meanwhile nor are lost.
func TestBudgetDetails_FailedLoad(t *testing.T) {
	x := newRefusalTest(t, setupEdgeSyncTestDB(t))
	team := func(id uint) map[uint32]budget.BlockingBudget {
		return map[uint32]budget.BlockingBudget{1: {Budget: "team monthly budget", Scope: models.BudgetScopeTeam, ScopeID: id, ResetsAt: x.next}}
	}
	blocks := map[uint32]string{1: "team monthly budget exceeded"}
	x.sync(BudgetSyncPayload{Blocks: blocks, BlockBudgets: team(1), Settings: &budget.EdgeSettings{Members: map[uint32]uint{9: 90}}})
	require.NoError(t, x.svc.db.Migrator().RenameTable("budget_details", "away"))
	x.restart()
	x.sync(BudgetSyncPayload{Blocks: blocks, BlockBudgets: team(2)})
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", "budget_details"))
	require.Eventually(t, func() bool { _, ok := x.svc.details.member(9); return ok }, 5*time.Second, 5*time.Millisecond)
	var r *budget.Refusal
	require.ErrorAs(t, x.check(1, nil, 0), &r)
	assert.EqualValues(t, 2, r.ScopeID)
}

// An edge from before the details reads the rest of the payload.
func TestBudgetSyncPayload_OlderEdge(t *testing.T) {
	full := BudgetSyncPayload{SequenceNumber: 3, BlocksIncluded: true, Blocks: map[uint32]string{1: "x"},
		BlockBudgets: map[uint32]budget.BlockingBudget{1: {ScopeID: 1}}, LLMBlockBudgets: map[uint32]budget.BlockingBudget{1: {ScopeID: 1}},
		Settings: &budget.EdgeSettings{Members: map[uint32]uint{1: 1}}}
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	var older struct {
		SequenceNumber uint64            `json:"sequence_number"`
		Blocks         map[uint32]string `json:"blocks"`
		BlocksIncluded bool              `json:"blocks_included"`
		LLMBlocks      map[uint32]string `json:"llm_blocks"`
	}
	require.NoError(t, json.Unmarshal(raw, &older))
	assert.EqualValues(t, 3, older.SequenceNumber)
	assert.Equal(t, full.Blocks, older.Blocks)
	assert.True(t, older.BlocksIncluded)
	assert.Empty(t, older.LLMBlocks)
}
