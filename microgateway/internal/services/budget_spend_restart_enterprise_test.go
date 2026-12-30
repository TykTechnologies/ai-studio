//go:build enterprise
// +build enterprise

package services

import (
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spendRestartTest is an identityBudgetTest on the databases the spend is
// stored in, with an LLM that has a budget of $1.
type spendRestartTest struct {
	*identityBudgetTest
	llm *database.LLM
	w   *AnalyticsWriter
}

func newSpendRestartTest(t *testing.T, db *gorm.DB) *spendRestartTest {
	x := &spendRestartTest{identityBudgetTest: newIdentityBudgetTest(t)}
	x.svc.db, x.h.db = db, db
	if db.Name() == "sqlite" { // each connection has a database of its own
		pool, err := db.DB()
		require.NoError(t, err)
		pool.SetMaxOpenConns(1)
	}
	x.llm = &database.LLM{Name: "l", Slug: "l", Vendor: "openai", MonthlyBudget: 1, IsActive: true}
	require.NoError(t, db.Create(x.llm).Error)
	x.writer()
	return x
}

func (x *spendRestartTest) writer() {
	x.w = NewAnalyticsWriter(x.svc.db, 0, 0, 0)
	x.w.SetBudgetSpend(x.svc.llmSpend, x.svc.identity)
}

// restart gives the gateway new, empty sets, as a new process has. It has no
// control plane.
func (x *spendRestartTest) restart() {
	x.t.Helper()
	x.svc.llmSpend, x.svc.identity = NewLLMBudgetSpend(), NewIdentityBudgets()
	x.svc.identity.now = func() time.Time { return x.now }
	x.svc.llmSpend.now = x.svc.identity.now
	x.svc.llmBlocks, x.svc.details = &BudgetBlocks{blocks: map[uint]string{}}, &BudgetDetails{}
	x.h = &BudgetSyncHandler{db: x.svc.db, blocks: &BudgetBlocks{blocks: map[uint]string{}}, llmBlocks: x.svc.llmBlocks,
		llmSpend: x.svc.llmSpend, identity: x.svc.identity, details: x.svc.details}
	x.svc.budgetBlocks = x.h.blocks
	x.h.restoreBudgets(5 * time.Millisecond)
	x.t.Cleanup(x.h.Stop)
	x.writer()
}

// spend is a request of user 5 to the LLM, through the analytics handler.
func (x *spendRestartTest) spend(dollars float64) { x.record(x.app.ID, 5, "verified", "", "", dollars) }

// spent is the spend of the LLM and of user 5.
func (x *spendRestartTest) spent() [2]float64 {
	b := x.svc.identity
	b.mu.Lock()
	defer b.mu.Unlock()
	var user float64
	if e := b.current(identityBudgetKey{models.IdentityBudgetUser, "5"}, x.now); e != nil {
		user = e.spent
	}
	return [2]float64{x.svc.llmSpend.Spent(x.llm.ID, budgetPeriodConfig{}), user}
}

func (x *spendRestartTest) requireSpent(want float64, msg string) {
	x.t.Helper()
	for i, got := range x.spent() {
		require.InDelta(x.t, want, got, 1e-9, "%s (%s)", msg, []string{"LLM", "user"}[i])
	}
}

func (x *spendRestartTest) requireRefused(refused bool, msg string) {
	x.t.Helper()
	require.Equal(x.t, refused, x.svc.CheckLLMBudget(x.llm.ID) != nil, "%s (LLM)", msg)
	require.Equal(x.t, refused, x.svc.CheckIdentityBudget(5, "") != nil, "%s (user)", msg)
}

// figures is a sync with the same figure for both budgets, each of $1.
func (x *spendRestartTest) figures(usage float64, recalculated bool) {
	x.t.Helper()
	x.sync(BudgetSyncPayload{SpendRecalculated: recalculated, IdentityIncluded: true,
		IdentityBudgets: []budget.IdentityBudgetData{x.data(models.IdentityBudgetUser, "5", 1, usage, "")},
		LLMBudgets:      map[uint32]AppBudgetData{uint32(x.llm.ID): {Usage: usage, Limit: limitOf(1), PeriodStart: x.from, PeriodEnd: x.to}}})
}

// The spend before and after a restart counts together, without the control
// plane; its figure then raises the count, or replaces it after a price
// recalculation, also for the next restart.
func TestBudgetSpend_CountsOverARestart(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.figures(0.2, false)
		x.spend(0.4)
		x.w.flush(nil)
		x.restart()
		x.requireSpent(0.6, "after the restart")
		x.requireRefused(false, "0.6 of 1")
		x.spend(0.4)
		x.requireRefused(true, "0.6 before and 0.4 after the restart")
		x.w.flush(nil)
		x.restart()
		x.requireRefused(true, "after a second restart")

		x.seq = 100
		x.figures(0.7, false)
		x.requireSpent(1, "an older figure does not lower the count")
		x.figures(0.3, true)
		x.requireSpent(0.3, "recalculated")
		x.w.flush(nil)
		x.restart()
		x.requireSpent(0.3, "the lower figure is what was stored")
	})
}

// The spend of a period that ended while the gateway was down does not count,
// and its row is deleted two days later.
func TestBudgetSpend_EndedPeriodIsNotRestored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.figures(0.9, false)
		x.w.flush(nil)
		x.now = x.to.Add(time.Minute)
		x.restart()
		x.requireSpent(0, "a new period")
		count := func() (n int64) {
			require.NoError(t, db.Model(&database.BudgetSpend{}).Count(&n).Error)
			return n
		}
		assert.EqualValues(t, 2, count(), "another gateway's clock can be behind")
		x.now = x.to.Add(endedSpendKept + time.Minute)
		x.restart()
		assert.Zero(t, count())
	})
}

// Only spend that changed is written, never on the request path, and what
// could not be written is written later.
func TestBudgetSpend_Writes(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	stored := func() map[string]float64 {
		var rows []database.BudgetSpend
		require.NoError(t, x.svc.db.Find(&rows).Error)
		got := map[string]float64{}
		for _, r := range rows {
			got[r.Scope] = r.Spent
		}
		return got
	}
	x.figures(0, false)
	x.w.flush(nil)
	x.spend(0.4)
	assert.Equal(t, map[string]float64{"llm": 0, "user": 0}, stored(), "a request writes nothing")

	table := &database.BudgetSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	event := &database.AnalyticsEvent{RequestID: "r1", TimeStamp: x.now}
	x.w.flush([]*database.AnalyticsEvent{event})
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	assert.EqualValues(t, 1, x.w.Stats().Written, "the events do not wait for the spend")
	x.w.spendFailing.noTableUntil = time.Time{} // a minute later
	x.w.flush(nil)
	assert.Equal(t, map[string]float64{"llm": 0.4, "user": 0.4}, stored())

	require.NoError(t, x.svc.db.Where("1 = 1").Delete(table).Error)
	x.figures(0.4, false)
	x.w.flush(nil)
	assert.Empty(t, stored(), "unchanged: not written again")
}

// A stored spend read only at a later try is added to what was recorded
// meanwhile.
func TestBudgetSpend_FailedLoadIsRetried(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.figures(0.6, false)
	x.w.flush(nil)
	table := &database.BudgetSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.spend(0.4)
	require.NoError(t, x.svc.CheckLLMBudget(x.llm.ID))
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	require.Eventually(t, func() bool { return x.svc.CheckLLMBudget(x.llm.ID) != nil }, 5*time.Second, 5*time.Millisecond)
}

// While the stored spend was not read, a flush does not store what was
// recorded since the start: it would count twice once it is read.
func TestBudgetSpend_NotStoredBeforeItIsRead(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	x.figures(0.2, false)
	x.w.flush(nil)
	var fail atomic.Bool
	fail.Store(true)
	require.NoError(t, x.svc.db.Callback().Query().Before("gorm:query").Register("test:fail", func(tx *gorm.DB) {
		if fail.Load() && tx.Statement.Table == "budget_spends" {
			_ = tx.AddError(errors.New("not now"))
		}
	}))
	x.restart()
	x.spend(0.4)
	x.w.flush(nil)
	fail.Store(false)
	require.Eventually(t, func() bool { got := x.spent(); return got[0] != 0.4 && got[1] != 0.4 }, 5*time.Second, 5*time.Millisecond)
	x.requireSpent(0.6, "read")
	x.w.flush(nil)
	x.restart()
	x.requireSpent(0.6, "stored once it was read")
}

// When the stored blocks and budgets could not be read at the start, a sync
// that has none clears them: they do not come back with the next restart.
func TestBudgetRestore_EmptySyncClearsUnreadRows(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.sync(BudgetSyncPayload{IdentityIncluded: true, Blocks: map[uint32]string{3: "spent"}, LLMBlocks: map[uint32]string{uint32(x.llm.ID): "spent"},
		IdentityBudgets: []budget.IdentityBudgetData{x.data(models.IdentityBudgetUser, "5", 0, 0, "")}})
	tables := map[string]any{"away1": &database.BudgetBlock{}, "away2": &database.LLMBudgetBlock{}, "away3": &database.IdentityBudget{}}
	for away, table := range tables {
		require.NoError(t, x.svc.db.Migrator().RenameTable(table, away))
	}
	x.restart()
	x.h.mu.Lock() // keeps the retry out until the sync is in
	for away, table := range tables {
		require.NoError(t, x.svc.db.Migrator().RenameTable(away, table))
	}
	x.h.blocksSynced, x.h.llmSynced, x.h.identitySynced = true, true, true
	x.h.mu.Unlock()
	x.seq = 100
	x.sync(BudgetSyncPayload{IdentityIncluded: true})
	x.restart()
	_, blocked := x.h.blocks.Reason(3)
	assert.False(t, blocked)
	x.requireRefused(false, "removed")
}

// The stored spend could not be read and a sync brought the control plane's:
// from then on the spend is stored again.
func TestBudgetSpend_StoredAgainAfterASync(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	table := &database.BudgetSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.figures(0.2, false)
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	x.spend(0.4)
	x.w.flush(nil)
	x.restart()
	x.requireSpent(0.6, "the sync's 0.2 and 0.4 after it")
}

// What a sync changed is stored without a further call: a higher figure in the
// same period, and the 0 of an LLM that a recalculation leaves out.
func TestBudgetSpend_SyncedFiguresAreStored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.figures(0.2, false)
		x.w.flush(nil)
		x.figures(0.7, false)
		x.w.flush(nil)
		x.restart()
		x.requireSpent(0.7, "the higher figure")

		x.seq = 100
		x.sync(BudgetSyncPayload{SpendRecalculated: true})
		x.w.flush(nil)
		x.restart()
		require.Zero(t, x.spent()[0], "the LLM the recalculation left out")
	})
}

// A sync came before the stored spend could be read: the control plane's
// figures stand, whatever a later try or a read under way brings.
func TestBudgetSpend_RetryKeepsSyncedFigures(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.figures(0.6, false)
	x.w.flush(nil)
	old, err := readBudgetSpend(x.svc.db, x.now, budgetSpendLLM)
	require.NoError(t, err)
	require.Len(t, old, 1)
	table := &database.BudgetSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.figures(0.2, false)
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))

	err = x.h.loadLLMSpend(x.svc.db)
	require.NoError(t, err)
	require.InDelta(t, 0.2, x.spent()[0], 1e-9, "a later try")
	x.svc.llmSpend.restore(old, map[uint]budgetPeriodConfig{x.llm.ID: {}})
	x.svc.identity.restoreSpend([]database.BudgetSpend{newSpendRow(models.IdentityBudgetUser, "5", x.from, x.to, 0.6, time.Time{}).BudgetSpend})
	x.requireSpent(0.2, "a read under way")
}

// The stored App blocks could not be read, and those a sync brought could not
// be stored: a later try does not bring the old ones back.
func TestBudgetRestore_RetryKeepsSyncedBlocks(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.sync(BudgetSyncPayload{Blocks: map[uint32]string{3: "old"}, LLMBlocks: map[uint32]string{3: "old"}})
	table := &database.BudgetBlock{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	old, err := readLLMBudgetBlocks(x.svc.db)
	require.NoError(t, err)
	x.sync(BudgetSyncPayload{Blocks: map[uint32]string{4: "new"}, LLMBlocks: map[uint32]string{4: "new"}})
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	var stored []database.BudgetBlock
	require.NoError(t, x.svc.db.Find(&stored).Error)
	require.Len(t, stored, 1)
	require.EqualValues(t, 3, stored[0].AppID, "the old set is what is stored")

	err = x.h.loadAppBlocks(x.svc.db)
	require.NoError(t, err)
	_, blocked := x.h.blocks.Reason(3)
	assert.False(t, blocked, "the old block")
	_, blocked = x.h.blocks.Reason(4)
	assert.True(t, blocked, "the new block")

	require.NoError(t, persistLLMBudgetBlocks(x.svc.db, old))
	require.NoError(t, x.h.loadLLMBlocks(x.svc.db))
	require.NoError(t, x.svc.CheckLLMBudget(3), "the old LLM block")
	require.Error(t, x.svc.CheckLLMBudget(4), "the new LLM block")
}

// A budget's period changed and the gateway restarted before the next flush:
// the spend stored for the old period, which has not ended, does not count.
func TestBudgetSpend_OtherPeriodIsNotRestored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.figures(0.9, false)
		x.w.flush(nil)
		d := x.data(models.IdentityBudgetUser, "5", 1, 0, "")
		d.PeriodEnd = x.to.Add(24 * time.Hour)
		x.syncBudgets(d)
		x.restart()
		require.NoError(t, x.svc.CheckIdentityBudget(5, ""))
		require.Zero(t, x.spent()[1])
		x.spend(0.2)
		require.InDelta(t, 0.2, x.spent()[1], 1e-9)
	})
}

// The LLM's period in the config changed while the gateway was down: the spend
// stored for the old one does not count, and what is recorded is stored under
// the new one, also when it was recorded before the stored spend could be read.
func TestBudgetSpend_LLMPeriodChanged(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC) // a Wednesday
	reset := now.Add(-time.Hour)
	for name, period := range map[string]budgetPeriodConfig{
		"kind":       {kind: "daily"},
		"start date": {start: &reset},
	} {
		for _, late := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "", true: ", read after a request"}[late], func(t *testing.T) {
				x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
				pool, err := x.svc.db.DB()
				require.NoError(t, err)
				pool.SetMaxOpenConns(1)
				x.now = now
				start, end := calculateBudgetPeriod("", nil, now)
				old := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, llmSpendKey(x.llm.ID), start, end, 0.9, time.Time{})}}}
				require.NoError(t, x.svc.db.Transaction(old.write))
				require.NoError(t, x.svc.db.Model(x.llm).Updates(map[string]any{"budget_period": period.kind, "budget_start_date": period.start}).Error)
				spent := func() float64 { return x.svc.llmSpend.Spent(x.llm.ID, period) }

				table := &database.BudgetSpend{}
				if late {
					require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
				}
				x.restart()
				x.svc.llmSpend.Record(x.llm.ID, period, 0.2)
				if late {
					require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
					err = x.h.loadLLMSpend(x.svc.db)
					require.NoError(t, err)
				}
				require.InDelta(t, 0.2, spent(), 1e-9)
				x.w.flush(nil)
				var rows []database.BudgetSpend
				start, end = calculateBudgetPeriod(period.kind, period.start, now)
				require.NoError(t, x.svc.db.Where("period_start = ? AND period_end = ?", start.Unix(), end.Unix()).Find(&rows).Error)
				require.Len(t, rows, 1)
				assert.InDelta(t, 0.2, rows[0].Spent, 1e-9)
				x.restart()
				require.InDelta(t, 0.2, spent(), 1e-9, "the next restart")
			})
		}
	}
}

// The stored row has the control plane's period, the config gives that of this
// gateway's time zone. The spend counts, with the control plane's bounds: the
// next sync brings the same ones, so it raises the spend and does not replace
// it with a lower figure.
func TestBudgetSpend_ControlPlaneInAnotherTimeZone(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "read at the start", true: "read after a request"}[late], func(t *testing.T) {
			x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
			pool, err := x.svc.db.DB()
			require.NoError(t, err)
			pool.SetMaxOpenConns(1)
			hubNow := time.Date(2026, 12, 16, 12, 0, 0, 0, time.FixedZone("", -8*3600))
			x.now = hubNow.In(time.FixedZone("", 5*3600+1800))
			x.from, x.to = calculateBudgetPeriod("", nil, hubNow)
			f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, llmSpendKey(x.llm.ID), x.from, x.to, 0.5, time.Time{})}}}
			require.NoError(t, x.svc.db.Transaction(f.write))
			table := &database.BudgetSpend{}
			if late {
				require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
			}
			x.restart()
			x.spend(0.2)
			if late {
				require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
				err = x.h.loadLLMSpend(x.svc.db)
				require.NoError(t, err)
			}
			require.InDelta(t, 0.7, x.spent()[0], 1e-9)
			x.figures(0.6, false)
			require.InDelta(t, 0.7, x.spent()[0], 1e-9, "a lower figure of the same period")
		})
	}
}

// A second restore into sets that are in use neither loses the spend that is
// not stored yet nor counts the stored spend twice.
func TestBudgetSpend_RestoredTwice(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	x.figures(0.2, false)
	x.w.flush(nil)
	x.restart()
	x.spend(0.4)
	x.h.restoreBudgets(time.Hour)
	x.requireSpent(0.6, "restored again")
	x.w.flush(nil)
	x.restart()
	x.requireSpent(0.6, "still marked to be stored")
}

// The spend of ended periods is deleted once a later try has read the rest.
func TestBudgetRestore_LateReadDeletesEndedPeriods(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, "9", x.now.Add(-72*time.Hour), x.now.Add(-49*time.Hour), 1, time.Time{})}}}
	require.NoError(t, x.svc.db.Transaction(f.write))
	table := &database.BudgetBlock{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	count := func() (n int64) {
		require.NoError(t, x.svc.db.Model(&database.BudgetSpend{}).Count(&n).Error)
		return n
	}
	require.EqualValues(t, 1, count())
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	<-x.h.restoreDone
	assert.Zero(t, count())
}

// Stop ends the tries to read stored budgets that stay unreadable.
func TestBudgetRestore_Stop(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	require.NoError(t, x.svc.db.Migrator().DropTable(&database.BudgetBlock{}))
	x.restart()
	select {
	case <-x.h.restoreDone:
		t.Fatal("it is still trying")
	default:
	}
	x.h.Stop()
	select {
	case <-x.h.restoreDone:
	default:
		t.Fatal("Stop returned before the last try ended")
	}
	x.h.Stop()
	(&BudgetSyncHandler{}).Stop()
}

// The stored spend was read, but not the LLMs' periods it is compared with:
// that is a failed read, tried again, and nothing is stored meanwhile.
func TestBudgetSpend_PeriodsNotReadable(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.figures(0.6, false)
	x.w.flush(nil)
	table := &database.LLM{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.svc.llmSpend.Record(x.llm.ID, budgetPeriodConfig{}, 0.2)
	assert.Empty(t, x.svc.llmSpend.takeUnsaved())
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	<-x.h.restoreDone
	require.InDelta(t, 0.8, x.svc.llmSpend.Spent(x.llm.ID, budgetPeriodConfig{}), 1e-9)
}

// The gateway's writer stores the spend of the sets the budget service and
// the sync handler share.
func TestStartAnalyticsWriter_StoresBudgetSpend(t *testing.T) {
	sc := &ServiceContainer{DB: setupEdgeSyncTestDB(t)}
	ledger := edgeBudgetLedger.Load()
	t.Cleanup(func() { edgeBudgetLedger.Store(ledger) })
	sc.StartAnalyticsWriter(nil)
	defer sc.AnalyticsWriter.Stop()
	assert.Equal(t, []spendSource{edgeLLMBudgetSpend, edgeIdentityBudgets}, sc.AnalyticsWriter.spend)

	// A budget service with sets of its own: those are stored.
	svc := &DatabaseBudgetService{llmSpend: NewLLMBudgetSpend(), identity: NewIdentityBudgets()}
	own := &ServiceContainer{DB: sc.DB, BudgetService: svc}
	own.StartAnalyticsWriter(nil)
	defer own.AnalyticsWriter.Stop()
	require.Len(t, own.AnalyticsWriter.spend, 2)
	assert.Same(t, svc.llmSpend, own.AnalyticsWriter.spend[0])
	assert.Same(t, svc.identity, own.AnalyticsWriter.spend[1])
}

// The stored spend cannot be read at the start (its table is missing, or the
// reads fail for a while): the blocks and the limits hold from the first
// request, and what is spent meanwhile counts on top of the stored spend once
// that is read.
func TestBudgetRestore_LimitsHoldWithoutTheSpend(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.sync(BudgetSyncPayload{IdentityIncluded: true, LLMIncluded: true, BlocksIncluded: true,
			Blocks: map[uint32]string{77: "team budget"}, LLMBlocks: map[uint32]string{88: "LLM budget"},
			LLMBudgets: map[uint32]AppBudgetData{uint32(x.llm.ID): {Usage: 0.5, Limit: limitOf(1), PeriodStart: x.from, PeriodEnd: x.to}},
			IdentityBudgets: []budget.IdentityBudgetData{
				x.data(models.IdentityBudgetUser, "5", 1, 0.5, ""),
				x.data(models.IdentityBudgetUser, "6", 0, 0, ""),
				x.data(models.IdentityBudgetAgentType, "codex", 1, 0, "agent type budget exceeded")}})
		x.w.flush(nil)
		table := &database.BudgetSpend{}
		require.NoError(t, db.Migrator().RenameTable(table, "away"))

		x.restart()
		require.Error(t, x.svc.CheckIdentityBudget(6, ""), "a limit of 0")
		require.Error(t, x.svc.CheckIdentityBudget(0, "codex"), "a block")
		require.Error(t, x.svc.CheckLLMBudget(88), "an LLM's block")
		_, blocked := x.h.blocks.Reason(77)
		require.True(t, blocked, "an App's block")
		x.spend(0.3)
		x.requireSpent(0.3, "before the stored spend is read")
		x.w.flush(nil)
		x.spend(0.3)
		x.requireRefused(false, "0.6 of 1 is known")

		require.NoError(t, db.Migrator().RenameTable("away", table))
		require.Eventually(t, func() bool { return x.spent() == [2]float64{1.1, 1.1} }, 5*time.Second, 5*time.Millisecond, "%v", x.spent())
		x.requireRefused(true, "0.5 stored and 0.6 since")
		x.w.flush(nil)
		x.restart()
		x.requireSpent(1.1, "after another restart")
	})
}

// While a read of the stored budgets hangs, a sync is applied, and stays when
// the read ends; Stop does not wait for the read.
func TestBudgetRestore_SlowReadHoldsNothingUp(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	x.sync(BudgetSyncPayload{IdentityIncluded: true, LLMIncluded: true, BlocksIncluded: true,
		Blocks: map[uint32]string{77: "old"}, LLMBlocks: map[uint32]string{88: "old"},
		IdentityBudgets: []budget.IdentityBudgetData{x.data(models.IdentityBudgetUser, "5", 0, 0, "")}})

	// The first reads fail; the next ones give their rows only when released.
	var failed atomic.Bool
	reached, release := make(chan struct{}, 10), make(chan struct{})
	reads := x.svc.db.Callback().Query()
	require.NoError(t, reads.Before("gorm:query").Register("test:fail", func(tx *gorm.DB) {
		if !failed.Load() {
			_ = tx.AddError(errors.New("not now"))
		}
	}))
	require.NoError(t, reads.After("gorm:query").Register("test:slow", func(tx *gorm.DB) {
		if failed.Load() && tx.Statement.Table == "budget_blocks" {
			reached <- struct{}{}
			<-release
		}
	}))
	x.restart()
	failed.Store(true)
	<-reached

	synced := make(chan struct{})
	go func() {
		defer close(synced)
		x.sync(BudgetSyncPayload{IdentityIncluded: true, Blocks: map[uint32]string{78: "new"}})
	}()
	select {
	case <-synced:
	case <-time.After(5 * time.Second):
		t.Fatal("a sync waits for the read")
	}
	start := time.Now()
	x.h.Stop()
	require.Less(t, time.Since(start), budgetStopWait+2*time.Second)
	close(release)
	<-x.h.restoreDone
	_, old := x.h.blocks.Reason(77)
	require.False(t, old, "read before the sync, applied after it")
	_, now := x.h.blocks.Reason(78)
	require.True(t, now)
	require.NoError(t, x.svc.CheckIdentityBudget(5, ""), "gone with the sync")
}

// The blocks and limits do not wait for a read of the spend that hangs.
func TestBudgetRestore_LimitsComeBeforeTheSpend(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	x.sync(BudgetSyncPayload{IdentityIncluded: true, Blocks: map[uint32]string{77: "b"}, LLMBlocks: map[uint32]string{88: "b"},
		IdentityBudgets: []budget.IdentityBudgetData{x.data(models.IdentityBudgetUser, "5", 0, 0, "")}})
	reached, release := make(chan struct{}, 10), make(chan struct{})
	require.NoError(t, x.svc.db.Callback().Query().After("gorm:query").Register("test:slow", func(tx *gorm.DB) {
		if tx.Statement.Table == "budget_spends" {
			reached <- struct{}{}
			<-release
		}
	}))
	started := make(chan struct{})
	go func() {
		defer close(started)
		x.restart()
	}()
	<-reached
	require.Error(t, x.svc.CheckIdentityBudget(5, ""))
	require.Error(t, x.svc.CheckLLMBudget(88))
	_, blocked := x.h.blocks.Reason(77)
	require.True(t, blocked)
	// Nor is what is spent meanwhile stored: the stored spend is to come.
	x.svc.identity.Record(5, "", 0.1)
	w := NewAnalyticsWriter(x.svc.db, 0, 0, 0)
	w.SetBudgetSpend(x.svc.identity)
	w.flush(nil)
	var n int64
	require.NoError(t, x.svc.db.Raw("SELECT count(*) FROM budget_spends").Scan(&n).Error)
	require.Zero(t, n)
	close(release)
	<-started
}
