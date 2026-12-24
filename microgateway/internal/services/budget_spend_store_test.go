package services

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// spendGateway is a gateway's sets with the budgets of LLM 5 and of user 5,
// and its writer, on a database that others may share.
type spendGateway struct {
	t    *testing.T
	llm  *LLMBudgetSpend
	user *IdentityBudgets
	w    *AnalyticsWriter
}

func newSpendGateway(t *testing.T, db *gorm.DB, now *time.Time) *spendGateway {
	g := &spendGateway{t: t, llm: NewLLMBudgetSpend(), user: NewIdentityBudgets(), w: NewAnalyticsWriter(db, 0, 0, 0)}
	g.llm.now = func() time.Time { return *now }
	g.user.now = g.llm.now
	g.w.SetBudgetSpend(g.llm, g.user)
	return g
}

// sync brings the control plane's figure for both budgets.
func (g *spendGateway) sync(p [2]time.Time, usage float64, recalculated bool) {
	g.llm.Sync(map[uint32]AppBudgetData{5: {Usage: usage, PeriodStart: p[0], PeriodEnd: p[1]}}, recalculated)
	g.user.Sync([]budget.IdentityBudgetData{{Scope: models.IdentityBudgetUser, Key: "5", Limit: 9, Usage: usage, PeriodStart: p[0], PeriodEnd: p[1]}}, recalculated)
}

func (g *spendGateway) spend(dollars float64) {
	g.llm.Record(5, budgetPeriodConfig{}, dollars)
	g.user.Record(5, "", dollars)
}

func (g *spendGateway) flush() { g.w.flush(nil) }

// Gateways that share a database: whatever the order of their syncs and
// writes, a figure within a period only goes up, but for a recalculation.
func TestBudgetSpend_TwoGateways(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	first := [2]time.Time{now.Add(-24 * time.Hour), now.Add(time.Hour)}
	next := [2]time.Time{first[1].Add(time.Second), first[1].Add(24 * time.Hour)}
	reset := [2]time.Time{now.Add(-time.Hour), now.Add(48 * time.Hour)}
	for name, tc := range map[string]struct {
		period [2]time.Time
		want   float64
		run    func(a, b *spendGateway, now *time.Time)
	}{
		"a new period": {next, 0.5, func(a, b *spendGateway, now *time.Time) {
			a.sync(first, 0.9, false)
			b.sync(first, 0.9, false)
			a.flush()
			b.flush()
			*now = next[0].Add(time.Minute)
			a.sync(next, 0.1, false)
			a.spend(0.4)
			a.flush()
			b.sync(next, 0.1, false)
			b.flush()
		}},
		"a new period, spend before the sync": {next, 0.7, func(a, b *spendGateway, now *time.Time) {
			b.sync(first, 0.9, false)
			b.flush()
			a.sync(next, 0.3, false)
			*now = next[0].Add(time.Minute)
			a.spend(0.4)
			a.flush()
			b.spend(0.2) // in the period b begins itself
			b.flush()
			b.sync(next, 0.3, false)
			b.flush()
		}},
		"a gateway without a figure yet": {first, 0.9, func(a, b *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			a.flush()
			b.sync(first, 0.2, false)
			b.spend(0.1)
			b.flush()
		}},
		"a recalculation": {first, 0.3, func(a, b *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			b.sync(first, 0.9, false)
			a.flush()
			a.sync(first, 0.3, true)
			a.flush()
			b.spend(0.1) // at the old prices
			b.flush()
			b.sync(first, 0.3, true)
			b.flush()
		}},
		"a recalculated figure written after newer spend": {first, 0.5, func(a, b *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			a.flush()
			a.sync(first, 0.3, true)
			b.sync(first, 0.3, true)
			b.spend(0.2)
			b.flush()
			a.flush()
		}},
		"a recalculated figure written after a lower one": {first, 0.3, func(a, b *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			a.flush()
			a.sync(first, 0.3, true)
			b.sync(first, 0.2, false)
			b.flush() // leaves the 0.9, and its time
			a.flush()
		}},
		"a recalculation during a flush": {first, 0.3, func(a, _ *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			f := takeBudgetSpend(a.w.spend, newSpendFailures())
			a.sync(first, 0.3, true)
			require.NoError(a.t, a.w.db.Transaction(f.write))
			clear(f.rows)
			f.finish()
			a.flush()
		}},
		"a recalculated figure the database refused at first": {first, 0.4, func(a, _ *spendGateway, _ *time.Time) {
			a.sync(first, 0.9, false)
			a.flush()
			a.sync(first, 0.3, true)
			f := takeBudgetSpend(a.w.spend, newSpendFailures())
			a.spend(0.1)
			f.finish()
			a.flush()
		}},
		"a recalculated figure not written before the period ended": {next, 0.5, func(a, b *spendGateway, now *time.Time) {
			a.sync(first, 0.3, true)
			*now = next[0].Add(time.Minute)
			b.sync(next, 0.5, false)
			b.flush()
			a.sync(next, 0.1, false)
			a.flush()
		}},
		"a refused recalculated figure and a new period": {next, 0.5, func(a, b *spendGateway, now *time.Time) {
			a.sync(first, 0.3, true)
			f := takeBudgetSpend(a.w.spend, newSpendFailures())
			*now = next[0].Add(time.Minute)
			a.sync(next, 0.1, false)
			f.finish()
			b.sync(next, 0.5, false)
			b.flush()
			a.flush()
		}},
		"a recalculated figure of the period before a reset": {reset, 0.5, func(a, b *spendGateway, _ *time.Time) {
			b.sync(reset, 0.5, false)
			b.flush()
			a.sync(first, 0.3, true)
			a.sync(reset, 0.1, false)
			a.flush()
		}},
		"a reset one gateway has not heard of": {reset, 0.4, func(a, b *spendGateway, _ *time.Time) {
			b.sync(first, 0.9, false)
			a.sync(reset, 0.4, false)
			a.flush()
			b.spend(0.1)
			b.flush()
		}},
		"a start date moved back": {first, 0.9, func(a, b *spendGateway, _ *time.Time) {
			b.sync(reset, 0.4, false)
			a.sync(first, 0.9, false)
			a.flush()
			b.spend(0.1)
			b.flush()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
				clock := now
				tc.run(newSpendGateway(t, db, &clock), newSpendGateway(t, db, &clock), &clock)
				var rows []database.BudgetSpend
				require.NoError(t, db.Where("period_start = ? AND period_end = ?", tc.period[0].Unix(), tc.period[1].Unix()).Find(&rows).Error)
				require.Len(t, rows, 2)
				for _, r := range rows {
					assert.InDelta(t, tc.want, r.Spent, 1e-9, r.Scope)
				}
				// What a gateway that starts now takes.
				g := newSpendGateway(t, db, &clock)
				g.user.restore([]budget.IdentityBudgetData{{Scope: models.IdentityBudgetUser, Key: "5", Limit: 9, PeriodStart: tc.period[0], PeriodEnd: tc.period[1]}})
				g.user.restoreSpend(rows)
				assert.InDelta(t, tc.want, g.user.entries[identityBudgetKey{models.IdentityBudgetUser, "5"}].spent, 1e-9)
			})
		})
	}
}

// A recalculated figure of a month that has ended here says nothing about the
// new one, whose spend another gateway has stored.
func TestBudgetSpend_RecalculatedAfterThePeriodEnded(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	clock := time.Date(2026, 12, 1, 0, 1, 0, 0, time.Local)
	month := func(now time.Time) (p [2]time.Time) {
		p[0], p[1] = calculateBudgetPeriod("", nil, now)
		return p
	}
	a, b := newSpendGateway(t, db, &clock), newSpendGateway(t, db, &clock)
	b.sync(month(clock), 0.5, false)
	b.flush()
	a.sync(month(clock.AddDate(0, 0, -1)), 0.9, true)
	a.spend(0.1)
	a.flush()
	rows, err := readBudgetSpend(db, clock, budgetSpendLLM, models.IdentityBudgetUser)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	for _, r := range rows {
		assert.InDelta(t, 0.5, r.Spent, 1e-9, r.Scope)
	}
}

// The stored spend could only be read after the period it was recorded in had
// ended: that spend is not part of the period that follows, which is there
// because another gateway stored it.
func TestBudgetSpend_ReadAfterThePeriodEnded(t *testing.T) {
	for _, inNext := range []float64{0, 0.1} {
		clock := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
		s := NewLLMBudgetSpend()
		s.now = func() time.Time { return clock }
		s.notRead()
		s.Record(5, budgetPeriodConfig{}, 0.4)
		clock = clock.AddDate(0, 0, 1)
		s.notRead()
		if inNext > 0 {
			s.Record(5, budgetPeriodConfig{}, inNext)
		}
		start, end := calculateBudgetPeriod("", nil, clock)
		s.restore([]database.BudgetSpend{newSpendRow(budgetSpendLLM, "5", start, end, 0.5, time.Time{}).BudgetSpend}, map[uint]budgetPeriodConfig{5: {}})
		assert.InDelta(t, 0.5+inNext, s.Spent(5, budgetPeriodConfig{}), 1e-9)
	}
}

// Of several stored rows of an LLM one counts, never their sum: that of the
// newer period, and of one month in two time zones the higher.
func TestBudgetSpend_OneRowCounts(t *testing.T) {
	mid := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	firstHour := time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC) // still November further west
	reset := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	row := func(now time.Time, start *time.Time, zone int, spent float64) database.BudgetSpend {
		from, to := calculateBudgetPeriod("", start, now.In(time.FixedZone("", zone*3600)))
		return newSpendRow(budgetSpendLLM, "5", from, to, spent, time.Time{}).BudgetSpend
	}
	for name, tc := range map[string]struct {
		now  time.Time
		p    budgetPeriodConfig
		rows []database.BudgetSpend
		want float64
	}{
		"two time zones":             {mid, budgetPeriodConfig{}, []database.BudgetSpend{row(mid, nil, 0, 0.9), row(mid, nil, -8, 0.2)}, 0.9},
		"two time zones, the other":  {mid, budgetPeriodConfig{}, []database.BudgetSpend{row(mid, nil, 0, 0.2), row(mid, nil, -8, 0.9)}, 0.9},
		"the zones furthest apart":   {mid, budgetPeriodConfig{}, []database.BudgetSpend{row(mid, nil, 14, 0.9), row(mid, nil, -12, 0.2)}, 0.9},
		"last month, open elsewhere": {firstHour, budgetPeriodConfig{}, []database.BudgetSpend{row(firstHour, nil, 0, 0.2), row(firstHour, nil, -8, 0.9)}, 0.2},
		"a reset in the month":       {mid, budgetPeriodConfig{start: &reset}, []database.BudgetSpend{row(mid, nil, 0, 0.9), row(mid, &reset, 0, 0.2)}, 0.2},
		"the reset taken back":       {mid, budgetPeriodConfig{}, []database.BudgetSpend{row(mid, nil, 0, 0.9), row(mid, &reset, 0, 0.2)}, 0.9},
	} {
		t.Run(name, func(t *testing.T) {
			for range 2 {
				s := NewLLMBudgetSpend()
				s.now = func() time.Time { return tc.now }
				s.restore(tc.rows, map[uint]budgetPeriodConfig{5: tc.p})
				require.NotNil(t, s.llms[5])
				assert.InDelta(t, tc.want, s.llms[5].spent, 1e-9)
				slices.Reverse(tc.rows)
			}
		})
	}
}

// A recalculated figure replaces a higher one taken before it or at the same
// time, and one whose time is still to come, but not one taken since. No time
// is as old as can be.
func TestBudgetSpend_RecalculationTimes(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		start, end := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
		at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
		for i, tc := range []struct {
			stored time.Time
			want   float64
		}{
			{at.Add(-time.Microsecond), 0.3},
			{at, 0.3},
			{at.Add(time.Microsecond), 0.9},
			{time.Now().UTC().Add(time.Hour), 0.3},
			{time.Time{}.Add(time.Second), 0.3},
			// An ordinary figure never replaces a higher one.
			{at, 0.9},
			{time.Now().UTC().Add(time.Hour), 0.9},
		} {
			key := strconv.Itoa(i)
			recalculated := at
			if i >= 5 {
				recalculated = time.Time{}
			}
			old, r := newSpendRow(budgetSpendLLM, key, start, end, 0.9, time.Time{}), newSpendRow(budgetSpendLLM, key, start, end, 0.3, recalculated)
			old.UpdatedAt = tc.stored
			for _, w := range []spendRow{old, r} {
				require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return writeSpend(tx, []spendRow{w}) }))
			}
			var got database.BudgetSpend
			require.NoError(t, db.Where("spend_key = ?", key).First(&got).Error)
			assert.InDelta(t, tc.want, got.Spent, 1e-9, "stored at %s, recalculated at %s", tc.stored, recalculated)
		}
	})
}

// A refused figure that is put back does not undo the mark of a recalculation
// that came meanwhile.
func TestSpendMarks_NewerRecalculationStays(t *testing.T) {
	at := time.Now()
	newer := spendMark{at, 20, 30}
	m := spendMarks[uint]{}
	m.addFigure(5, at, 20, 30)
	m.addFigure(5, at.Add(-time.Second), 10, 20)
	m.addFigure(5, time.Time{}, 10, 20)
	m.add(5)
	assert.Equal(t, spendMarks[uint]{5: newer}, m)
}

// The gateway's clock is set back between a spend and a recalculation: its
// times still have their order.
func TestSpendClock_SetBack(t *testing.T) {
	wall := time.Now().In(time.FixedZone("", 5*3600))
	c := &monotonicClock{wall: func() time.Time { return wall }}
	first := c.now()
	assert.Equal(t, time.UTC, first.Location(), "SQLite compares times as text")
	same := c.now()
	wall = wall.Add(-time.Hour)
	back := c.now()
	wall = wall.Add(2 * time.Hour)
	assert.True(t, same.After(first))
	assert.True(t, back.After(same))
	assert.True(t, c.now().Equal(wall), "it follows the clock again")
}

// A running gateway deletes the spend of ended periods, too, but not of one that
// another gateway, with its clock behind, can still be in.
func TestBudgetSpend_WriterDeletesEndedPeriods(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	now := time.Now()
	f := &budgetSpendFlush{rows: [][]spendRow{{newSpendRow(budgetSpendLLM, "1", now.Add(-72*time.Hour), now.Add(-49*time.Hour), 1, time.Time{}),
		newSpendRow(budgetSpendLLM, "2", now.Add(-72*time.Hour), now.Add(-47*time.Hour), 1, time.Time{})}}}
	require.NoError(t, db.Transaction(f.write))
	w := NewAnalyticsWriter(db, 0, 0, time.Millisecond)
	w.SetBudgetSpend(NewLLMBudgetSpend())
	w.nextSpendCleanup = now
	w.Start()
	t.Cleanup(w.Stop)
	var keys []string
	require.Eventually(t, func() bool {
		return db.Model(&database.BudgetSpend{}).Pluck("spend_key", &keys).Error == nil && len(keys) == 1
	}, 5*time.Second, 5*time.Millisecond)
	assert.Equal(t, []string{"2"}, keys)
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
			llms = append(llms, newSpendRow(budgetSpendLLM, llmSpendKey(uint(i)), start, end, float64(i), recalculatedNow(i%50 == 0)))
		}
		users = append(users, newSpendRow(models.IdentityBudgetUser, "9", start, end, 9, time.Time{}), newSpendRow(models.IdentityBudgetUser, "5", start, end, 5, recalculatedNow(true)))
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
		f.rows = [][]spendRow{{newSpendRow(models.IdentityBudgetUser, "9", start, end, 1, time.Time{}), newSpendRow(models.IdentityBudgetUser, "5", start, end, 1, recalculatedNow(true))}}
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

// Requests served while the stored budgets are restored: whatever was recorded
// on a budget counts on top of its stored spend.
func TestIdentityBudgets_RecordDuringRestore(t *testing.T) {
	now := time.Now()
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	key := identityBudgetKey{models.IdentityBudgetUser, "5"}
	list := []budget.IdentityBudgetData{{Scope: key.scope, Key: key.key, Limit: 9, PeriodStart: start, PeriodEnd: end}}
	stored := []database.BudgetSpend{newSpendRow(key.scope, key.key, start, end, 2, time.Time{}).BudgetSpend}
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
		b.restore(list)
		b.restoreSpend(stored)
		wg.Wait()
		require.Equal(t, 2+float64(recorded), b.entries[key].spent)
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
			row := newSpendRow(budgetSpendLLM, "1", start, end, 1, time.Time{}).BudgetSpend
			assert.Equal(t, tc.want, isConfiguredPeriod(row, tc.p, tc.now))
		})
	}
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
		assert.Equal(t, spendMarks[uint]{2: {}}, s.unsaved, "tried again")

		start, end := calculateBudgetPeriod("", nil, time.Now())
		k := spendRowID{budgetSpendLLM, "2", start.Unix(), end.Unix()}
		w.spendFailing.rows[k] = spendFailure{since: time.Now().Add(-ledgerGiveUpAfter)}
		w.flush(nil)
		held := w.spendFailing.rows[k].retryAt
		assert.WithinDuration(t, time.Now().Add(spendRetryEvery), held, 10*time.Second)
		assert.Equal(t, 1.0, s.Spent(2, budgetPeriodConfig{}), "it still counts")

		// Held back: the other rows are written in one batch again.
		tried := tries
		s.Record(1, budgetPeriodConfig{}, 1)
		w.flush(nil)
		w.flush(nil)
		assert.Equal(t, tried, tries)
		assert.Equal(t, held, w.spendFailing.rows[k].retryAt)
		assert.Equal(t, spendMarks[uint]{2: {}}, s.unsaved, "not dropped")

		// Its time has come: refused again, then stored, without more spend.
		due := func() {
			w.spendFailing.rows[k] = spendFailure{since: w.spendFailing.rows[k].since, retryAt: time.Now()}
		}
		due()
		w.flush(nil)
		assert.True(t, w.spendFailing.rows[k].retryAt.After(time.Now()), "held back again at once")
		refuse = false
		due()
		w.flush(nil)
		assert.Equal(t, []string{"1", "2", "3"}, stored())
		assert.Empty(t, w.spendFailing.rows)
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
	start, end := calculateBudgetPeriod("", nil, time.Now())
	w.spendFailing.rows[spendRowID{budgetSpendLLM, "2", start.Unix(), end.Unix()}] = spendFailure{since: time.Now(), retryAt: time.Now().Add(time.Hour)}
	w.Start()
	w.Stop()
	var n int64
	require.NoError(t, db.Model(&database.BudgetSpend{}).Count(&n).Error)
	assert.EqualValues(t, 1, n)
}

// A flush stops when the database, not a row, is the problem: at once if the
// error says so, else after a few failures in a row, whatever was written
// before. It keeps everything that was not written for the next one.
func TestBudgetSpend_StopsWhenTheDatabaseFails(t *testing.T) {
	refused := errors.New("refused")
	always := func(err error) func(int) error { return func(int) error { return err } }
	for name, tc := range map[string]struct {
		fails          func(try int) error
		tries, written int
	}{
		"every row":              {always(refused), writerMaxRowFailures, 0},
		"after some rows":        {func(try int) error { return map[bool]error{true: refused}[try > 5] }, 5 + writerMaxRowFailures, 5},
		"every second row":       {func(try int) error { return map[bool]error{true: refused}[try%2 == 0] }, 50, 25},
		"full":                   {always(errors.New("database or disk is full")), 1, 0},
		"full after some rows":   {func(try int) error { return map[bool]error{true: errors.New("SQLSTATE 53100")}[try > 5] }, 6, 5},
		"locked":                 {always(errors.New("database is locked")), 1, 0},
		"no connection":          {always(&net.OpError{Op: "dial", Err: refused}), 1, 0},
		"a connection that ends": {always(fmt.Errorf("write: %w", io.ErrUnexpectedEOF)), 1, 0},
		"closed":                 {always(errors.New("sql: database is closed")), 1, 0},
	} {
		t.Run(name, func(t *testing.T) {
			var logs bytes.Buffer
			old := log.Logger
			log.Logger = zerolog.New(&logs)
			t.Cleanup(func() { log.Logger = old })
			s, failing := NewLLMBudgetSpend(), newSpendFailures()
			for id := uint(1); id <= 50; id++ {
				s.Record(id, budgetPeriodConfig{}, 1)
			}
			f := takeBudgetSpend([]spendSource{s}, failing)
			require.Empty(t, s.unsaved)
			tries := 0
			err := f.writeEach(func(func(*gorm.DB) error) error { tries++; return tc.fails(tries) }, failing)
			require.Error(t, err)
			assert.Equal(t, tc.tries, tries)
			f.finish()
			assert.Len(t, s.unsaved, 50-tc.written)
			assert.Empty(t, logs.String())
		})
	}
}

// Spend that a full database refuses is tried again with every flush, however
// long that lasts, and the condition stays until it is stored. Spend stored in
// place does not end the condition of refused events.
func TestBudgetSpend_DatabaseFull(t *testing.T) {
	for name, open := range map[string]func(*testing.T) (*gorm.DB, func(bool)){"sqlite": sizeLimitedEdgeDB, "postgres": fullablePostgresDB} {
		t.Run(name, func(t *testing.T) {
			db, limit := open(t)
			_ = database.NoteWrite(database.WriteAnalytics, nil)
			t.Cleanup(func() { _ = database.NoteWrite(database.WriteAnalytics, nil) })
			logs := &lockedBuffer{}
			prev := log.Logger
			log.Logger = zerolog.New(logs)
			t.Cleanup(func() { log.Logger = prev })

			app := &database.App{Name: "app", IsActive: true}
			require.NoError(t, db.Create(app).Error)
			s := NewLLMBudgetSpend()
			w := NewAnalyticsWriter(db, 0, 0, 0) // not started: the test flushes
			w.SetBudgetSpend(s)
			const llms = 1000 // more new rows than the pages the table has hold
			events := func(prefix string, n int) (batch []*database.AnalyticsEvent) {
				for i := range n {
					batch = append(batch, &database.AnalyticsEvent{RequestID: fmt.Sprintf("%s-%d", prefix, i), AppID: app.ID, TimeStamp: time.Now(), RequestBody: strings.Repeat("b", 5000)})
				}
				return batch
			}
			storedSpend := func() (first float64, rows int64) {
				var row database.BudgetSpend
				require.NoError(t, db.Where("spend_key = ?", "1").Take(&row).Error)
				require.NoError(t, db.Model(&database.BudgetSpend{}).Count(&rows).Error)
				return row.Spent, rows
			}
			check := func(full bool, began, ended int, step string) {
				t.Helper()
				_, _, failing := database.StorageStatus()
				assert.Equal(t, full, slices.Contains(failing, database.WriteAnalytics), step)
				assert.Equal(t, began, logs.count("The gateway's database has no room left"), "logged as begun: %s", step)
				assert.Equal(t, ended, logs.count("The gateway's database has room again"), "logged as ended: %s", step)
			}

			s.Record(1, budgetPeriodConfig{}, 1)
			w.flush(nil)
			check(false, 0, 0, "there is room")

			limit(true)
			for id := uint(2); id <= llms; id++ {
				s.Record(id, budgetPeriodConfig{}, 1)
			}
			for range 3 {
				failures := database.StorageFullFailures()[database.WriteAnalytics]
				w.flush(nil)
				check(true, 1, 0, "new rows are refused")
				assert.Equal(t, failures+1, database.StorageFullFailures()[database.WriteAnalytics], "tried again")
				assert.NotEmpty(t, s.unsaved)
				assert.Empty(t, w.spendFailing.rows, "not held back")
			}
			limit(false)
			w.flush(nil)
			check(false, 1, 1, "the refused spend is stored, without more spend")
			assert.Empty(t, s.unsaved)
			_, rows := storedSpend()
			assert.EqualValues(t, llms, rows)

			limit(true)
			w.flush(events("refused", 20))
			check(true, 2, 1, "events are refused")
			s.Record(1, budgetPeriodConfig{}, 1)
			w.flush(nil)
			first, _ := storedSpend()
			assert.Equal(t, 2.0, first)
			check(true, 2, 1, "spend is stored in place")
			limit(false)
			w.flush(events("stored", 1))
			check(false, 2, 2, "events are stored again")
		})
	}
}

// Rows that are refused for long are reported once, together, without the keys
// (a user's id), and then tried once a minute; the next period's row is not
// held back with them.
func TestBudgetSpend_RowsRefusedForLong(t *testing.T) {
	var logs bytes.Buffer
	old := log.Logger
	log.Logger = zerolog.New(&logs)
	t.Cleanup(func() { log.Logger = old })
	now := time.Now()
	b, failing := NewIdentityBudgets(), newSpendFailures()
	b.now = func() time.Time { return now }
	start, end := now.Add(-time.Hour), now.Add(time.Hour)
	b.Sync([]budget.IdentityBudgetData{
		{Scope: models.IdentityBudgetUser, Key: "987654", Limit: 9, Usage: 1, Period: budget.PeriodDaily, PeriodStart: start, PeriodEnd: end},
		{Scope: models.IdentityBudgetUser, Key: "987655", Limit: 9, Usage: 1, Period: budget.PeriodDaily, PeriodStart: start, PeriodEnd: end},
	}, false)
	flush := func() (tries int) {
		f := takeBudgetSpend([]spendSource{b}, failing)
		_ = f.writeEach(func(func(*gorm.DB) error) error { tries++; return errors.New("refused") }, failing)
		f.finish()
		return tries
	}
	require.Equal(t, 2, flush())
	require.Empty(t, logs.String())
	for id, r := range failing.rows {
		r.since = r.since.Add(-ledgerGiveUpAfter)
		failing.rows[id] = r
	}
	require.Equal(t, 2, flush())
	require.Equal(t, 1, strings.Count(logs.String(), "\n"), logs.String())
	assert.Contains(t, logs.String(), `"budgets":2`)
	assert.NotContains(t, logs.String(), "98765")
	require.Zero(t, flush(), "held back")
	require.Len(t, b.unsaved, 2)

	now = now.Add(25 * time.Hour)
	b.Record(987654, "", 1)
	require.Equal(t, 1, flush(), "the next period")
	require.NotContains(t, failing.rows, spendRowID{models.IdentityBudgetUser, "987654", start.Unix(), end.Unix()}, "forgotten")
	require.Equal(t, 1, strings.Count(logs.String(), "\n"), logs.String())
}

// Without the table (a database that was not migrated) only one flush a minute
// tries to store spend, so the others write their rows in one transaction.
func TestBudgetSpend_NoTable(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		table := &database.BudgetSpend{}
		require.NoError(t, db.Migrator().DropTable(table))
		s := NewLLMBudgetSpend()
		for id := uint(1); id <= 50; id++ {
			s.Record(id, budgetPeriodConfig{}, 1)
		}
		w := NewAnalyticsWriter(db, 0, 0, 0)
		w.SetBudgetSpend(s)
		w.flush(nil)
		require.Len(t, s.unsaved, 50)
		require.True(t, takeBudgetSpend(w.spend, w.spendFailing).empty(), "nothing to try")
		require.Len(t, s.unsaved, 50)

		require.NoError(t, db.AutoMigrate(table))
		w.spendFailing.noTableUntil = time.Now()
		w.flush(nil)
		require.Empty(t, s.unsaved)
		var n int64
		require.NoError(t, db.Model(table).Count(&n).Error)
		require.EqualValues(t, 50, n)
	})
}

// Rows of one budget in two periods are written in the same order by every
// gateway.
func TestSpendRowID_Order(t *testing.T) {
	ids := []spendRowID{{"a", "1", 1, 2}, {"a", "1", 1, 3}, {"a", "1", 2, 1}, {"a", "2", 0, 0}, {"b", "1", 0, 0}}
	for i, a := range ids {
		for j, b := range ids {
			assert.Equal(t, cmp.Compare(i, j), a.compare(b))
		}
	}
}

// Only the LLMs that the rows name are read, however many they are.
func TestConfiguredLLMPeriods(t *testing.T) {
	db := setupEdgeSyncTestDB(t)
	n := budgetSpendBatch + 50
	llms := make([]database.LLM, n+1)
	for i := range llms {
		llms[i] = database.LLM{Name: strconv.Itoa(i), Slug: strconv.Itoa(i), Vendor: "openai", BudgetPeriod: "daily"}
	}
	require.NoError(t, db.CreateInBatches(&llms, 50).Error)
	var rows []database.BudgetSpend
	for _, l := range llms[:n] {
		r := newSpendRow(budgetSpendLLM, llmSpendKey(l.ID), time.Now(), time.Now(), 1, time.Time{}).BudgetSpend
		rows = append(rows, r, r) // two periods
	}
	got, err := configuredLLMPeriods(db, rows)
	require.NoError(t, err)
	require.Len(t, got, n)
	require.NotContains(t, got, llms[n].ID)
	require.Equal(t, budgetPeriodConfig{kind: "daily"}, got[llms[0].ID])
}
