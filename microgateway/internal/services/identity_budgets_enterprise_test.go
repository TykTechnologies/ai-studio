//go:build enterprise
// +build enterprise

package services

import (
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type identityBudgetTest struct {
	t    *testing.T
	svc  *DatabaseBudgetService
	h    *BudgetSyncHandler
	a    *MicrogatewaAnalyticsHandler
	app  *database.App
	seq  uint64
	now  time.Time
	from time.Time
	to   time.Time
}

func newIdentityBudgetTest(t *testing.T) *identityBudgetTest {
	svc, h, app := newLLMBudgetTestService(t)
	x := &identityBudgetTest{t: t, svc: svc, h: h, app: app, now: time.Now()}
	x.from = time.Date(x.now.Year(), x.now.Month(), 1, 0, 0, 0, 0, x.now.Location())
	x.to = x.from.AddDate(0, 1, 0).Add(-time.Second)
	svc.budgetBlocks = h.blocks
	svc.identity = NewIdentityBudgets()
	svc.identity.now = func() time.Time { return x.now }
	h.identity = svc.identity
	x.a = &MicrogatewaAnalyticsHandler{budgetService: svc}
	return x
}

func (x *identityBudgetTest) data(scope, key string, limit, usage float64, block string) budget.IdentityBudgetData {
	return budget.IdentityBudgetData{Scope: scope, Key: key, Limit: limit, Usage: usage, PeriodStart: x.from, PeriodEnd: x.to, Block: block}
}

func (x *identityBudgetTest) sync(p BudgetSyncPayload) {
	x.t.Helper()
	p.BlocksIncluded, p.LLMIncluded = true, true
	x.syncOnly(p)
}

// syncOnly is sync without the blocks, unless p says that it has them.
func (x *identityBudgetTest) syncOnly(p BudgetSyncPayload) {
	x.t.Helper()
	x.seq++
	p.SequenceNumber = x.seq
	ev, err := eventbridge.NewEvent(BudgetSyncTopic, "control", eventbridge.DirDown, p)
	require.NoError(x.t, err)
	x.h.HandleBudgetSync(ev)
}

func (x *identityBudgetTest) syncBudgets(list ...budget.IdentityBudgetData) {
	x.t.Helper()
	x.sync(BudgetSyncPayload{IdentityBudgets: list, IdentityIncluded: true})
}

// record is a priced call through App appID, in dollars.
func (x *identityBudgetTest) record(appID, userID uint, verification, agentType, source string, dollars float64) {
	r := &models.LLMChatRecord{AppID: appID, LLMID: 1, Cost: dollars * 10000, TimeStamp: x.now}
	if userID != 0 {
		r.IdentityUserID = &userID
	}
	r.SubjectVerification, r.AgentTypeID, r.AgentTypeSource = verification, agentType, source
	x.a.recordBudgetUsage(r)
}

// A user's budget blocks that user, whatever the App, and nobody else; an
// agent type's budget blocks that type only.
func TestIdentityBudgets_Enforced(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(
		x.data(models.IdentityBudgetUser, "5", 1, 0.5, ""),
		x.data(models.IdentityBudgetUser, "6", 1, 0, ""),
		x.data(models.IdentityBudgetAgentType, "codex", 1, 0, ""),
	)
	check := x.svc.CheckIdentityBudget
	require.NoError(t, check(5, "codex"))

	// What does not count: App keys, asserted subjects, declared types.
	x.record(1, 0, "", "", "", 9)
	x.record(1, 5, "asserted", "codex", "declared", 9)
	require.NoError(t, check(5, "codex"))

	x.record(1, 5, "verified", "", "", 0.6)
	x.record(2, 5, "verified", "", "", 0.6) // another App
	err := check(5, "")
	require.Error(t, err)
	assert.EqualError(t, err, "budget exceeded: user monthly budget exceeded")
	require.NoError(t, check(6, ""), "another user")
	require.NoError(t, check(0, ""), "an App key names no user")
	require.NoError(t, check(6, "codex"))

	x.record(1, 6, "verified", "codex", "token", 0.9)
	require.NoError(t, check(6, "codex"))
	x.record(1, 7, "verified", "codex", "registry", 0.2)
	assert.EqualError(t, check(7, "codex"), "budget exceeded: agent type monthly budget exceeded")
	require.NoError(t, check(7, "claude_code"))
}

// A guardrail's judge call counts towards the judge LLM, not towards the user
// and agent type of the request it judged.
func TestIdentityBudgets_JudgeCallNotCharged(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 1, 0, ""), x.data(models.IdentityBudgetAgentType, "codex", 1, 0, ""))
	user := uint(5)
	call := func(typ models.InteractionType, dollars float64) {
		r := &models.LLMChatRecord{LLMID: 1, Cost: dollars * 10000, TimeStamp: x.now, InteractionType: typ}
		r.IdentityUserID, r.SubjectVerification = &user, "verified"
		r.AgentTypeID, r.AgentTypeSource = "codex", "token"
		x.a.recordBudgetUsage(r)
	}
	call(models.ProxyInteraction, 0.5)
	call(models.GuardrailJudgeInteraction, 9)
	require.NoError(t, x.svc.CheckIdentityBudget(5, "codex"))
	assert.InDelta(t, 9.5, x.svc.llmBudgetSpend().Spent(1, budgetPeriodConfig{}), 1e-9, "both count towards the LLM")
	call(models.ProxyInteraction, 0.6)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"))
}

// An older control plane does not say which budget blocks, nor whether its
// spend is in several currencies: the block is refused, but not as a budget
// that is used up.
func TestIdentityBudgets_OlderControlPlaneBlock(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 1, "several currencies"))
	err := x.svc.identity.Check(5, "")
	require.ErrorContains(t, err, "budget exceeded: several currencies")
	assert.NotErrorAs(t, err, new(*budget.Refusal))

	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 0, 0, "user monthly budget exceeded (budget is 0)"))
	assert.ErrorAs(t, x.svc.identity.Check(5, ""), new(*budget.Refusal))
}

// A budget of 0 refuses at once.
func TestIdentityBudgets_Zero(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 0, 0, ""))
	assert.EqualError(t, x.svc.CheckIdentityBudget(5, ""), "budget exceeded: user monthly budget exceeded (budget is 0)")
}

// Raising a budget, or deleting it, lifts a block in force; a sync that says
// nothing about identity budgets (an older control plane, or one that could
// not read them) changes nothing.
func TestIdentityBudgets_SyncLiftsBlocks(t *testing.T) {
	x := newIdentityBudgetTest(t)
	spent := x.data(models.IdentityBudgetUser, "5", 1, 2, "user monthly budget exceeded")
	x.syncBudgets(spent)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))

	x.sync(BudgetSyncPayload{})
	require.Error(t, x.svc.CheckIdentityBudget(5, ""), "a sync without identity budgets keeps the set")

	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 2, ""))
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""), "raised")

	x.syncBudgets(spent)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	x.syncBudgets()
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""), "deleted")
	var n int64
	require.NoError(t, x.svc.db.Model(&database.IdentityBudget{}).Count(&n).Error)
	assert.Zero(t, n, "the stored set too")
}

// A restarted edge keeps refusing what it was last told to refuse.
func TestIdentityBudgets_Restart(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(
		x.data(models.IdentityBudgetUser, "5", 1, 2, "user monthly budget exceeded"),
		x.data(models.IdentityBudgetUser, "6", 0, 0, ""),
		x.data(models.IdentityBudgetAgentType, "codex", 1, 0.5, ""),
	)
	old := edgeIdentityBudgets
	t.Cleanup(func() { edgeIdentityBudgets = old })
	edgeIdentityBudgets = NewIdentityBudgets()
	NewBudgetSyncHandler(x.svc.db)
	restarted := edgeIdentityBudgets
	require.Error(t, restarted.Check(5, ""))
	require.Error(t, restarted.Check(6, ""))
	require.NoError(t, restarted.Check(7, "codex"))
	restarted.Record(0, "codex", 1)
	require.Error(t, restarted.Check(7, "codex"), "counts from what it records itself")
}

// A stored set that cannot be read at startup is read again until it can be,
// or until a sync has brought the set.
func TestIdentityBudgets_FailedLoadIsRetried(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 0, 0, ""))
	table := &database.IdentityBudget{}
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	restart := func() *BudgetSyncHandler {
		require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
		h := &BudgetSyncHandler{db: x.svc.db, identity: NewIdentityBudgets()}
		h.restoreBudgets(5 * time.Millisecond)
		require.NoError(t, h.identity.Check(5, ""), "unreadable: not known yet")
		return h
	}

	h := restart()
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	require.Eventually(t, func() bool { return h.identity.Check(5, "") != nil }, 5*time.Second, 5*time.Millisecond)

	h = restart()
	h.mu.Lock()
	h.syncIdentityBudgets(nil, false)
	h.mu.Unlock()
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	require.NoError(t, h.loadIdentityBudgets(h.db))
	require.NoError(t, h.identity.Check(5, ""), "the sync's set stays, though the stored one can be read again")
}

// The figures after a price recalculation stand alone, but those of a period
// that has ended here leave the new one's spend alone.
func TestIdentityBudgets_LateRecalculatedFigures(t *testing.T) {
	x := newIdentityBudgetTest(t)
	list := x.data(models.IdentityBudgetUser, "5", 1, 0.2, "")
	x.syncBudgets(list)
	x.now = x.to.Add(time.Minute)
	x.svc.identity.Record(5, "", 1)
	x.sync(BudgetSyncPayload{IdentityBudgets: []budget.IdentityBudgetData{list}, IdentityIncluded: true, SpendRecalculated: true})
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
}

// What Studio and the other edges spent counts here too.
func TestIdentityBudgets_ControlPlaneSpendCounts(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 1, 1.2, ""))
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
}

// A set that could not be stored is stored with the next sync, though it did
// not change again; an unchanged one is not rewritten.
func TestIdentityBudgets_FailedStoreIsRetried(t *testing.T) {
	x := newIdentityBudgetTest(t)
	list := x.data(models.IdentityBudgetUser, "5", 1, 0, "")
	stored := func() (n int64) {
		require.NoError(t, x.svc.db.Model(&database.IdentityBudget{}).Count(&n).Error)
		return n
	}
	require.NoError(t, x.svc.db.Migrator().RenameTable(&database.IdentityBudget{}, "away"))
	x.syncBudgets(list)
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", &database.IdentityBudget{}))
	require.Zero(t, stored())
	x.syncBudgets(list)
	require.EqualValues(t, 1, stored())

	require.NoError(t, x.svc.db.Where("1 = 1").Delete(&database.IdentityBudget{}).Error)
	x.syncBudgets(list)
	require.Zero(t, stored(), "unchanged and stored: not written again")
}

// The period ends without a sync: the next one starts from nothing.
func TestIdentityBudgets_PeriodRollover(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 1, 2, "user monthly budget exceeded"))
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	x.now = x.to.Add(time.Minute)
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""))
	x.record(1, 5, "verified", "", "", 1.5)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
}

// What this edge spends after a sync is added to the control plane's figure,
// which has what Studio and the other edges spent.
func TestIdentityBudgets_SpendAfterASyncIsAddedToTheFigure(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 5, ""))
	x.record(1, 5, "verified", "", "", 1)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 6, ""))
	x.record(1, 5, "verified", "", "", 3.9)
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""), "9.9 of 10")
	x.record(1, 5, "verified", "", "", 0.1)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""), "others 5, this edge 5")
}

// A higher figure in the same period, with what Studio and the other edges
// spent since the last sync, raises the count.
func TestIdentityBudgets_HigherFigureRaisesTheCount(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 5, ""))
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""))
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 10, 10, ""))
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
}

// A figure from before the control plane received this edge's last spend does
// not lower the count.
func TestIdentityBudgets_OlderFigureDoesNotLowerTheCount(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 6, ""))
	x.record(1, 0, "", "codex", "token", 3)
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 6, ""))
	require.NoError(t, x.svc.CheckIdentityBudget(0, "codex"))
	x.record(1, 0, "", "codex", "token", 1)
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"))
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 7, ""))
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"))
}

// A new period, from the control plane or after a budget reset, starts from its
// own figure. Figures of the ended period that arrive after this edge moved on
// do not touch what it has recorded since.
func TestIdentityBudgets_PeriodChange(t *testing.T) {
	x := newIdentityBudgetTest(t)
	old := x.data(models.IdentityBudgetUser, "5", 10, 9, "")
	x.syncBudgets(old)
	x.record(1, 5, "verified", "", "", 2)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	reset := old
	reset.PeriodStart, reset.Usage = x.from.Add(time.Hour), 0
	x.syncBudgets(reset)
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""), "a reset starts from nothing")

	x.syncBudgets(old)
	x.now = x.to.Add(time.Minute)
	x.record(1, 5, "verified", "", "", 11)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	old.Usage, old.Block = 20, "user monthly budget exceeded"
	x.syncBudgets(old)
	err := x.svc.CheckIdentityBudget(5, "")
	require.ErrorContains(t, err, "budget exceeded")
	x.svc.identity.mu.Lock()
	defer x.svc.identity.mu.Unlock()
	e := x.svc.identity.entries[identityBudgetKey{models.IdentityBudgetUser, "5"}]
	require.InDelta(t, 11, e.spent, 1e-9, "the late figure is the ended period's")
	require.Empty(t, e.block)
}

// The control plane's figure already has what this edge reported: it raises
// the count and is not added to it. After a price recalculation the control
// plane's figure stands, even when lower.
func TestIdentityBudgets_SpendIsNotCountedTwice(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 1, 0, ""))
	x.record(1, 5, "verified", "", "", 0.6)
	x.syncBudgets(x.data(models.IdentityBudgetUser, "5", 1, 0.6, ""))
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""))

	x.record(1, 5, "verified", "", "", 0.6)
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	x.sync(BudgetSyncPayload{IdentityBudgets: []budget.IdentityBudgetData{x.data(models.IdentityBudgetUser, "5", 1, 0.4, "")},
		IdentityIncluded: true, SpendRecalculated: true})
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""))
}

// A price recalculation whose sync has no user and agent type budgets, because
// the control plane could not compute them, still resets what this gateway
// recorded at the old prices when the next set arrives.
func TestIdentityBudgets_RecalculationWithoutTheSet(t *testing.T) {
	x := newIdentityBudgetTest(t)
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 0, ""))
	x.record(1, 0, "", "codex", "token", 12)
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"))
	x.sync(BudgetSyncPayload{SpendRecalculated: true})
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"), "no new figures yet")
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 4, ""))
	require.NoError(t, x.svc.CheckIdentityBudget(0, "codex"), "the recalculated spend counts")
	x.record(1, 0, "", "codex", "token", 12)
	x.syncBudgets(x.data(models.IdentityBudgetAgentType, "codex", 10, 4, ""))
	require.Error(t, x.svc.CheckIdentityBudget(0, "codex"), "reset once, not at every sync")
}

// An agent's own budget is its App's: spent, it blocks that agent and not
// another agent of the same type. (An agent is an ordinary App here; its kind
// and type arrive in the agent registry.)
func TestIdentityBudgets_AgentAppBudgetBlocksThatAgentOnly(t *testing.T) {
	x := newIdentityBudgetTest(t)
	agent := func(name string) *database.App {
		a := &database.App{Name: name, IsActive: true, MonthlyBudget: 1}
		require.NoError(t, x.svc.db.Create(a).Error)
		return a
	}
	bot, other := agent("bot"), agent("other")
	x.record(bot.ID, 0, "", "support", "registry", 1.5)
	x.record(other.ID, 0, "", "support", "registry", 0.5)
	require.Error(t, x.svc.CheckBudget(bot.ID, nil, 0))
	require.NoError(t, x.svc.CheckBudget(other.ID, nil, 0))
	require.NoError(t, x.svc.CheckIdentityBudget(0, "support"), "the type has no budget")
}

// A gateway without identity budgets takes no lock and allocates nothing for
// them on a request; the first budget counts at once, and the last one's
// removal ends it.
func TestIdentityBudgets_NoneCostNothing(t *testing.T) {
	b := NewIdentityBudgets()
	request := func() {
		assert.NoError(t, b.Check(5, "codex"))
		b.Record(5, "codex", 1)
	}
	b.mu.Lock()
	done := make(chan struct{})
	go func() { defer close(done); request() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Error("a request waits for the lock")
	}
	b.mu.Unlock()
	assert.Zero(t, testing.AllocsPerRun(100, request))

	b.Sync([]budget.IdentityBudgetData{{Scope: models.IdentityBudgetUser, Key: "5", PeriodEnd: time.Now().Add(time.Hour)}}, false)
	assert.Error(t, b.Check(5, "codex"))
	b.Sync(nil, false)
	assert.NoError(t, b.Check(5, "codex"))
}
