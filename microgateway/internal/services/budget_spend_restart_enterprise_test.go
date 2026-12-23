//go:build enterprise
// +build enterprise

package services

import (
	"errors"
	"slices"
	"strconv"
	"sync"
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
	x.svc.llmBlocks = &BudgetBlocks{blocks: map[uint]string{}}
	x.h = &BudgetSyncHandler{db: x.svc.db, blocks: &BudgetBlocks{blocks: map[uint]string{}}, llmBlocks: x.svc.llmBlocks,
		llmSpend: x.svc.llmSpend, identity: x.svc.identity}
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
// and its row is deleted.
func TestBudgetSpend_EndedPeriodIsNotRestored(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		x := newSpendRestartTest(t, db)
		x.figures(0.9, false)
		x.w.flush(nil)
		x.now = x.to.Add(time.Minute)
		x.restart()
		x.requireSpent(0, "a new period")
		var n int64
		require.NoError(t, db.Model(&database.BudgetSpend{}).Count(&n).Error)
		assert.Zero(t, n)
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
	x.w.flush(nil)
	assert.Equal(t, map[string]float64{"llm": 0.4, "user": 0.4}, stored())

	require.NoError(t, x.svc.db.Where("1 = 1").Delete(table).Error)
	x.figures(0.4, false)
	x.w.flush(nil)
	assert.Empty(t, stored(), "unchanged: not written again")
}

// Gateways that share a database: a write raises the stored spend of its
// period and does not lower it.
func TestBudgetSpend_SharedDatabase(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		a, b := NewLLMBudgetSpend(), NewLLMBudgetSpend()
		a.Record(7, budgetPeriodConfig{}, 5)
		b.Record(7, budgetPeriodConfig{}, 2)
		for _, s := range []*LLMBudgetSpend{a, b} {
			w := NewAnalyticsWriter(db, 0, 0, 0)
			w.SetBudgetSpend(s)
			w.flush(nil)
		}
		rows, err := readBudgetSpend(db, time.Now(), budgetSpendLLM)
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, 5.0, rows[0].Spent)
	})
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
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.figures(0.2, false)
	x.w.flush(nil)
	table := &database.BudgetSpend{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.h.mu.Lock() // keeps the retry out until the flush is done
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	x.svc.llmSpend.Record(x.llm.ID, budgetPeriodConfig{}, 0.4)
	x.w.flush(nil)
	x.h.mu.Unlock()
	spent := func() float64 { return x.svc.llmSpend.Spent(x.llm.ID, budgetPeriodConfig{}) }
	require.Eventually(t, func() bool { return spent() != 0.4 }, 5*time.Second, 5*time.Millisecond)
	require.InDelta(t, 0.6, spent(), 1e-9)
	x.w.flush(nil)
	x.restart()
	require.InDelta(t, 0.6, spent(), 1e-9, "stored once it was read")
}

// Every flush writes its rows in the order of their keys, also when some
// replace the stored figure and others raise it, so that two gateways on one
// database cannot deadlock.
func TestBudgetSpend_WritesInKeyOrder(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		var keys []string
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:spend_order", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.(*[]database.BudgetSpend); ok {
				for _, r := range *rows {
					keys = append(keys, r.Scope+" "+r.SpendKey)
				}
			}
		}))
		start, end := time.Now(), time.Now().Add(time.Hour)
		var llms, users []spendRow
		for i := 250; i > 0; i-- {
			llms = append(llms, newSpendRow(budgetSpendLLM, llmSpendKey(uint(i)), start, end, float64(i), i%50 == 0))
		}
		users = append(users, newSpendRow(models.IdentityBudgetUser, "9", start, end, 9, false), newSpendRow(models.IdentityBudgetUser, "5", start, end, 5, true))
		f := &budgetSpendFlush{rows: [][]spendRow{users, llms}}
		require.NoError(t, db.Transaction(f.write))
		assert.Len(t, keys, 252)
		assert.True(t, slices.IsSorted(keys), "%v", keys)
		rows, err := readBudgetSpend(db, time.Now(), budgetSpendLLM, models.IdentityBudgetUser)
		require.NoError(t, err)
		require.Len(t, rows, 252)
		for _, r := range rows {
			assert.Equal(t, r.SpendKey, strconv.Itoa(int(r.Spent)))
		}

		// Lower figures: each row is written its own way.
		f.rows = [][]spendRow{{newSpendRow(models.IdentityBudgetUser, "9", start, end, 1, false), newSpendRow(models.IdentityBudgetUser, "5", start, end, 1, true)}}
		require.NoError(t, db.Transaction(f.write))
		rows, err = readBudgetSpend(db, time.Now(), models.IdentityBudgetUser)
		require.NoError(t, err)
		got := map[string]float64{}
		for _, r := range rows {
			got[r.SpendKey] = r.Spent
		}
		assert.Equal(t, map[string]float64{"5": 1, "9": 9}, got)
	})
}

// A write for an ended period never touches the row of the next one, neither
// raising nor replacing; a period that overlaps the stored one takes its place.
func TestBudgetSpend_LateWriteOfAnEndedPeriod(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		now := time.Now()
		week := 7 * 24 * time.Hour
		write := func(start, end time.Time, spent float64, replace bool) {
			t.Helper()
			f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, "1", start, end, spent, replace)}}}
			require.NoError(t, db.Transaction(f.write))
		}
		requireRow := func(start, end time.Time, spent float64) {
			t.Helper()
			var rows []database.BudgetSpend
			require.NoError(t, db.Find(&rows).Error)
			require.Len(t, rows, 1)
			assert.True(t, samePeriod(rows[0], start, end), "%+v", rows[0])
			assert.Equal(t, spent, rows[0].Spent)
		}
		start, end := now, now.Add(week)
		write(start.Add(-week), start, 9, false)
		requireRow(start.Add(-week), start, 9)
		write(start, end, 1, false)
		requireRow(start, end, 1)
		for _, replace := range []bool{false, true} {
			write(start.Add(-week), start, 9, replace)
			requireRow(start, end, 1)
			write(start.Add(-week), start.Add(-time.Nanosecond), 9, replace)
			requireRow(start, end, 1)
		}
		// The budget's period changed: the new one started before the old one.
		write(start.Add(-2*week), end.Add(week), 4, false)
		requireRow(start.Add(-2*week), end.Add(week), 4)
	})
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

	x.h.mu.Lock()
	err = x.h.loadLLMSpend(x.svc.db)
	x.h.mu.Unlock()
	require.NoError(t, err)
	require.InDelta(t, 0.2, x.spent()[0], 1e-9, "a later try")
	x.svc.llmSpend.restore(old, map[uint]budgetPeriodConfig{x.llm.ID: {}})
	require.InDelta(t, 0.2, x.spent()[0], 1e-9, "a read under way")
}

// The stored App blocks could not be read, and those a sync brought could not
// be stored: a later try does not bring the old ones back.
func TestBudgetRestore_RetryKeepsSyncedBlocks(t *testing.T) {
	x := newSpendRestartTest(t, setupEdgeSyncTestDB(t))
	pool, err := x.svc.db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	x.sync(BudgetSyncPayload{Blocks: map[uint32]string{3: "old"}})
	table := &database.BudgetBlock{}
	require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
	x.restart()
	x.sync(BudgetSyncPayload{Blocks: map[uint32]string{4: "new"}})
	require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
	var stored []database.BudgetBlock
	require.NoError(t, x.svc.db.Find(&stored).Error)
	require.Len(t, stored, 1)
	require.EqualValues(t, 3, stored[0].AppID, "the old set is what is stored")

	x.h.mu.Lock()
	err = x.h.loadAppBlocks(x.svc.db)
	x.h.mu.Unlock()
	require.NoError(t, err)
	_, blocked := x.h.blocks.Reason(3)
	assert.False(t, blocked, "the old block")
	_, blocked = x.h.blocks.Reason(4)
	assert.True(t, blocked, "the new block")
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

// Requests served while the stored budgets are restored: whatever was recorded
// on a budget counts on top of its stored spend.
func TestIdentityBudgets_RecordDuringRestore(t *testing.T) {
	now := time.Now()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	key := identityBudgetKey{models.IdentityBudgetUser, "5"}
	list := []budget.IdentityBudgetData{{Scope: key.scope, Key: key.key, Limit: 9, PeriodStart: start, PeriodEnd: end}}
	stored := []database.BudgetSpend{newSpendRow(key.scope, key.key, start, end, 2, false).BudgetSpend}
	for range 300 {
		b := NewIdentityBudgets()
		recorded := 0
		b.now = func() time.Time { // called with the lock held, by each Record once
			if b.entries[key] != nil {
				recorded++
			}
			return now
		}
		b.any.Store(true)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 200 {
					b.Record(5, "", 1)
				}
			})
		}
		b.restore(list, stored)
		wg.Wait()
		require.Equal(t, 2+float64(recorded), b.entries[key].spent)
	}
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
				old := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, llmSpendKey(x.llm.ID), start, end, 0.9, false)}}}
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
					x.h.mu.Lock()
					err = x.h.loadLLMSpend(x.svc.db)
					x.h.mu.Unlock()
					require.NoError(t, err)
				}
				require.InDelta(t, 0.2, spent(), 1e-9)
				x.w.flush(nil)
				var rows []database.BudgetSpend
				require.NoError(t, x.svc.db.Find(&rows).Error)
				require.Len(t, rows, 1)
				start, end = calculateBudgetPeriod(period.kind, period.start, now)
				assert.True(t, samePeriod(rows[0], start, end), "%+v", rows[0])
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
			f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, llmSpendKey(x.llm.ID), x.from, x.to, 0.5, false)}}}
			require.NoError(t, x.svc.db.Transaction(f.write))
			table := &database.BudgetSpend{}
			if late {
				require.NoError(t, x.svc.db.Migrator().RenameTable(table, "away"))
			}
			x.restart()
			x.spend(0.2)
			if late {
				require.NoError(t, x.svc.db.Migrator().RenameTable("away", table))
				x.h.mu.Lock()
				err = x.h.loadLLMSpend(x.svc.db)
				x.h.mu.Unlock()
				require.NoError(t, err)
			}
			require.InDelta(t, 0.7, x.spent()[0], 1e-9)
			x.figures(0.6, false)
			require.InDelta(t, 0.7, x.spent()[0], 1e-9, "a lower figure of the same period")
		})
	}
}

func TestIsConfiguredPeriod(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	require.NoError(t, err)
	kolkata := time.FixedZone("", 5*3600+1800)
	date := func(m time.Month, d, h int, loc *time.Location) *time.Time {
		v := time.Date(2026, m, d, h, 0, 0, 0, loc)
		return &v
	}
	noon := *date(time.December, 16, 12, time.UTC)
	kolkataMidnight := date(time.October, 10, 0, kolkata).UTC()
	for _, tc := range []struct {
		name string
		now  time.Time
		row  budgetPeriodConfig // as the control plane has it
		zone *time.Location     // the control plane's
		p    budgetPeriodConfig
		want bool
	}{
		{"the same", noon, budgetPeriodConfig{}, time.UTC, budgetPeriodConfig{kind: "monthly"}, true},
		{"west", noon, budgetPeriodConfig{}, ny, budgetPeriodConfig{}, true},
		{"east, half an hour", noon, budgetPeriodConfig{}, kolkata, budgetPeriodConfig{}, true},
		{"clocks change within the month", *date(time.March, 16, 12, time.UTC), budgetPeriodConfig{}, ny, budgetPeriodConfig{}, true},
		{"day of the month, read as UTC here", noon, budgetPeriodConfig{start: date(time.October, 10, 0, kolkata)}, kolkata,
			budgetPeriodConfig{start: &kolkataMidnight}, true},
		{"start day", noon, budgetPeriodConfig{start: date(time.October, 10, 0, time.UTC)}, ny, budgetPeriodConfig{start: date(time.October, 10, 0, time.UTC)}, true},
		{"reset in the period", noon, budgetPeriodConfig{start: date(time.December, 5, 9, time.UTC)}, ny, budgetPeriodConfig{start: date(time.December, 5, 9, time.UTC)}, true},
		{"weekly", noon, budgetPeriodConfig{kind: "weekly"}, ny, budgetPeriodConfig{kind: "weekly"}, true},
		{"daily", noon, budgetPeriodConfig{kind: "daily"}, ny, budgetPeriodConfig{kind: "daily"}, true},

		{"kind changed", noon, budgetPeriodConfig{}, time.UTC, budgetPeriodConfig{kind: "weekly"}, false},
		{"start day changed by one", noon, budgetPeriodConfig{start: date(time.October, 10, 0, time.UTC)}, time.UTC, budgetPeriodConfig{start: date(time.October, 11, 0, time.UTC)}, false},
		{"reset hours after the period began", *date(time.December, 1, 12, time.UTC), budgetPeriodConfig{}, time.UTC, budgetPeriodConfig{start: date(time.December, 1, 10, time.UTC)}, false},
		{"week day changed", noon, budgetPeriodConfig{kind: "weekly"}, time.UTC, budgetPeriodConfig{kind: "weekly", start: date(time.December, 1, 0, time.UTC)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, end := calculateBudgetPeriod(tc.row.kind, tc.row.start, tc.now.In(tc.zone))
			row := newSpendRow(budgetSpendLLM, "1", start, end, 1, false).BudgetSpend
			assert.Equal(t, tc.want, isConfiguredPeriod(row, tc.p, tc.now))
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
	f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, "9", x.now.Add(-2*time.Hour), x.now.Add(-time.Hour), 1, false)}}}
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

// A spend the database refuses costs only itself: the others are stored, it is
// tried again, after a while only now and then, and stored once it can be, also
// when the spend does not change any more.
func TestBudgetSpend_RefusedRowCostsOnlyItself(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		refuse, tries := true, 0
		require.NoError(t, db.Callback().Create().Before("gorm:create").Register("test:refuse", func(tx *gorm.DB) {
			if rows, ok := tx.Statement.Dest.(*[]database.BudgetSpend); ok && refuse {
				for _, r := range *rows {
					if r.SpendKey == "2" {
						tries++
						_ = tx.AddError(errors.New("value too long"))
					}
				}
			}
		}))
		s := NewLLMBudgetSpend()
		w := NewAnalyticsWriter(db, 0, 0, 0)
		w.SetBudgetSpend(s)
		stored := func() []string {
			var keys []string
			require.NoError(t, db.Model(&database.BudgetSpend{}).Order("spend_key").Pluck("spend_key", &keys).Error)
			return keys
		}
		for id := uint(1); id <= 3; id++ {
			s.Record(id, budgetPeriodConfig{}, 1)
		}
		w.flush(nil)
		assert.Equal(t, []string{"1", "3"}, stored())
		assert.Equal(t, spendMarks[uint]{2: false}, s.unsaved, "tried again")

		k := [2]string{budgetSpendLLM, "2"}
		w.spendFailing[k] = spendFailure{since: time.Now().Add(-ledgerGiveUpAfter)}
		w.flush(nil)
		held := w.spendFailing[k].retryAt
		assert.WithinDuration(t, time.Now().Add(spendRetryEvery), held, 10*time.Second)
		assert.Equal(t, 1.0, s.Spent(2, budgetPeriodConfig{}), "it still counts")

		// Held back: the other rows are written in one batch again.
		tried := tries
		s.Record(1, budgetPeriodConfig{}, 1)
		w.flush(nil)
		w.flush(nil)
		assert.Equal(t, tried, tries)
		assert.Equal(t, held, w.spendFailing[k].retryAt)
		assert.Equal(t, spendMarks[uint]{2: false}, s.unsaved, "not dropped")

		// Its time has come: refused again, then stored, without more spend.
		due := func() { w.spendFailing[k] = spendFailure{since: w.spendFailing[k].since, retryAt: time.Now()} }
		due()
		w.flush(nil)
		assert.True(t, w.spendFailing[k].retryAt.After(time.Now()), "held back again at once")
		refuse = false
		due()
		w.flush(nil)
		assert.Equal(t, []string{"1", "2", "3"}, stored())
		assert.Empty(t, w.spendFailing)
		assert.Empty(t, s.unsaved)
	})
}

// A row that is held back is tried in the writer's last flush.
func TestBudgetSpend_HeldRowIsWrittenAtShutdown(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	s := NewLLMBudgetSpend()
	w := NewAnalyticsWriter(db, 0, 0, time.Hour)
	w.SetBudgetSpend(s)
	s.Record(2, budgetPeriodConfig{}, 1)
	w.spendFailing[[2]string{budgetSpendLLM, "2"}] = spendFailure{since: time.Now(), retryAt: time.Now().Add(time.Hour)}
	w.Start()
	w.Stop()
	var n int64
	require.NoError(t, db.Model(&database.BudgetSpend{}).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// When the database takes no row at all, a flush stops after a few tries and
// keeps everything for the next one.
func TestBudgetSpend_NothingCanBeWritten(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	require.NoError(t, db.Migrator().DropTable(&database.BudgetSpend{}))
	s := NewLLMBudgetSpend()
	for id := uint(1); id <= 50; id++ {
		s.Record(id, budgetPeriodConfig{}, 1)
	}
	f := takeBudgetSpend([]spendSource{s}, nil)
	require.Empty(t, s.unsaved)
	tries := 0
	err := f.writeEach(func(fn func(*gorm.DB) error) error { tries++; return db.Transaction(fn) }, spendFailures{})
	require.Error(t, err)
	assert.Equal(t, writerMaxRowFailures, tries)
	f.finish()
	assert.Len(t, s.unsaved, 50)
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
