package spendanomaly

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// rollNow is the tests' clock: mid-hour, so the current hour is partial.
var rollNow = time.Date(2026, 12, 7, 14, 30, 0, 0, time.UTC)

func testRoller(db *gorm.DB, now time.Time) *Roller {
	r := NewRoller(db)
	r.now = func() time.Time { return now }
	r.isLeader = func() bool { return true }
	return r
}

// randomRecords makes n chat records spread over the last days hours before
// now, across Apps (0 is Studio Chat), LLMs, teams (some none) and
// currencies (empty and lower case read as USD and upper case), with some
// failed calls (no tokens, no cost).
func randomRecords(rng *rand.Rand, n int, now time.Time, hours int) []models.LLMChatRecord {
	currencies := []string{"USD", "usd", "", "EUR"}
	out := make([]models.LLMChatRecord, n)
	for i := range out {
		rec := models.LLMChatRecord{
			TimeStamp:              now.Add(-time.Duration(rng.Int63n(int64(hours) * int64(time.Hour)))),
			AppID:                  uint(rng.Intn(4)),
			LLMID:                  uint(1 + rng.Intn(2)),
			Currency:               currencies[rng.Intn(len(currencies))],
			PromptTokens:           rng.Intn(2000),
			ResponseTokens:         rng.Intn(1000),
			CacheReadPromptTokens:  rng.Intn(100),
			CacheWritePromptTokens: rng.Intn(50),
			Cost:                   float64(rng.Intn(5000)),
			InteractionType:        models.ProxyInteraction,
		}
		if t := rng.Intn(3); t > 0 {
			team := uint(t)
			rec.TeamID = &team
		}
		if rng.Intn(10) == 0 { // a failed call: a request, no tokens, no cost
			rec.PromptTokens, rec.ResponseTokens, rec.CacheReadPromptTokens, rec.CacheWritePromptTokens, rec.Cost = 0, 0, 0, 0, 0
		}
		out[i] = rec
	}
	return out
}

func insertRecords(t *testing.T, db *gorm.DB, recs []models.LLMChatRecord) {
	t.Helper()
	require.NoError(t, db.CreateInBatches(recs, 200).Error)
}

// rollupKey is a rollup's identity, for comparing.
func rollupKey(typ string, id uint, hour time.Time, currency string) string {
	return fmt.Sprintf("%s/%d/%s/%s", typ, id, hour.UTC().Format(time.RFC3339), currency)
}

// expectedRollups sums records per scope, hour and currency in Go.
func expectedRollups(recs []models.LLMChatRecord) map[string]models.SpendRollupHour {
	out := map[string]models.SpendRollupHour{}
	add := func(typ string, id uint, rec models.LLMChatRecord) {
		cur := strings.ToUpper(rec.Currency)
		if cur == "" {
			cur = "USD"
		}
		h := rec.TimeStamp.UTC().Truncate(time.Hour)
		k := rollupKey(typ, id, h, cur)
		r := out[k]
		r.ScopeType, r.ScopeID, r.Hour, r.Currency = typ, id, h, cur
		r.Cost += rec.Cost
		r.PromptTokens += int64(rec.PromptTokens)
		r.ResponseTokens += int64(rec.ResponseTokens)
		r.CacheReadTokens += int64(rec.CacheReadPromptTokens)
		r.CacheWriteTokens += int64(rec.CacheWritePromptTokens)
		r.Requests++
		out[k] = r
	}
	for _, rec := range recs {
		if rec.AppID > 0 {
			add(models.SpendScopeApp, rec.AppID, rec)
		}
		add(models.SpendScopeLLM, rec.LLMID, rec)
		if rec.TeamID != nil {
			add(models.SpendScopeTeam, *rec.TeamID, rec)
		}
		add(models.SpendScopeOrg, 0, rec)
	}
	return out
}

func storedRollups(t *testing.T, db *gorm.DB) map[string]models.SpendRollupHour {
	t.Helper()
	var rows []models.SpendRollupHour
	require.NoError(t, db.Find(&rows).Error)
	out := make(map[string]models.SpendRollupHour, len(rows))
	for _, r := range rows {
		out[rollupKey(r.ScopeType, r.ScopeID, r.Hour, r.Currency)] = r
	}
	return out
}

func assertRollupsMatch(t *testing.T, want, got map[string]models.SpendRollupHour) {
	t.Helper()
	var wantKeys, gotKeys []string
	for k := range want {
		wantKeys = append(wantKeys, k)
	}
	for k := range got {
		gotKeys = append(gotKeys, k)
	}
	sort.Strings(wantKeys)
	sort.Strings(gotKeys)
	require.Equal(t, wantKeys, gotKeys, "rollup rows")
	for k, w := range want {
		g := got[k]
		assert.InDelta(t, w.Cost, g.Cost, 1e-6, "%s cost", k)
		assert.Equal(t, w.PromptTokens, g.PromptTokens, "%s prompt tokens", k)
		assert.Equal(t, w.ResponseTokens, g.ResponseTokens, "%s response tokens", k)
		assert.Equal(t, w.CacheReadTokens, g.CacheReadTokens, "%s cache read tokens", k)
		assert.Equal(t, w.CacheWriteTokens, g.CacheWriteTokens, "%s cache write tokens", k)
		assert.Equal(t, w.Requests, g.Requests, "%s requests", k)
	}
}

func loadState(t *testing.T, db *gorm.DB) models.SpendAnomalyState {
	t.Helper()
	var st models.SpendAnomalyState
	require.NoError(t, db.First(&st, models.SpendAnomalyStateID).Error)
	return st
}

// A rollup equals a direct sum over the raw records, for every scope and
// currency, after the backfill and after incremental rolls that include
// late rows for past hours. Currencies are never added together (EC-7) and
// failed calls count as requests with no cost (EC-5).
func TestRollupEqualsRawSum_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		rng := rand.New(rand.NewSource(1))
		recs := randomRecords(rng, 600, rollNow, 72)
		insertRecords(t, db, recs)

		r := testRoller(db, rollNow)
		require.NoError(t, r.CatchUp(ctx))
		assert.NotNil(t, loadState(t, db).BackfillDoneAt)
		assertRollupsMatch(t, expectedRollups(recs), storedRollups(t, db))

		// New rows, some for hours long past, rolled incrementally.
		more := randomRecords(rng, 200, rollNow, 72)
		insertRecords(t, db, more)
		require.NoError(t, r.Cycle(ctx))
		all := append(recs, more...)
		assertRollupsMatch(t, expectedRollups(all), storedRollups(t, db))

		// USD and EUR rows of one hour stay apart.
		var currencies []string
		require.NoError(t, db.Model(&models.SpendRollupHour{}).Where("scope_type = ?", models.SpendScopeOrg).
			Distinct("currency").Order("currency").Pluck("currency", &currencies).Error)
		assert.Equal(t, []string{"EUR", "USD"}, currencies)

		// More cycles with nothing new (a replayed edge batch is deduplicated
		// before it is recorded, EC-4) change nothing.
		for i := 0; i < 3; i++ {
			require.NoError(t, r.Cycle(ctx))
		}
		assertRollupsMatch(t, expectedRollups(all), storedRollups(t, db))
		assert.Greater(t, loadState(t, db).RollCursorID, uint(0), "the cursor moved past the settled rows")
	})
}

// A row for an hour already evaluated updates that hour and is counted as
// late once (EC-3); a row for the current hour is not late.
func TestLateRowsAreRolledAndCounted_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		r := testRoller(db, rollNow)
		require.NoError(t, r.CatchUp(ctx))

		evaluated := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).
			Update("hour_watermark", evaluated).Error)

		late := models.LLMChatRecord{TimeStamp: evaluated.Add(10 * time.Minute), AppID: 5, LLMID: 1, Cost: 300, Currency: "USD"}
		current := models.LLMChatRecord{TimeStamp: rollNow.Add(-time.Minute), AppID: 5, LLMID: 1, Cost: 100, Currency: "USD"}
		insertRecords(t, db, []models.LLMChatRecord{late, current})

		require.NoError(t, r.Cycle(ctx))
		assert.Equal(t, int64(1), r.LateRows())
		var h models.SpendRollupHour
		require.NoError(t, db.Where("scope_type = ? AND scope_id = ? AND hour = ?", models.SpendScopeApp, 5, evaluated).First(&h).Error)
		assert.Equal(t, 300.0, h.Cost)

		// The rows stay above the cursor for the settle window and are
		// rolled again, but not counted again.
		require.NoError(t, r.Cycle(ctx))
		require.NoError(t, r.Cycle(ctx))
		assert.Equal(t, int64(1), r.LateRows())
	})
}

// After a price recalculation rewrites stored costs, the signal rebuilds
// the retained rollups with the new costs (EC-2).
func TestRecalculationSignalRebuildsRollups_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		now := time.Now().UTC()
		rng := rand.New(rand.NewSource(2))
		recs := randomRecords(rng, 100, now, 48)
		insertRecords(t, db, recs)

		r := NewRoller(db)
		r.interval = 20 * time.Millisecond
		r.Start()
		t.Cleanup(r.Stop)
		require.Eventually(t, func() bool {
			var st models.SpendAnomalyState
			return db.First(&st, models.SpendAnomalyStateID).Error == nil && st.BackfillDoneAt != nil
		}, 30*time.Second, 20*time.Millisecond)

		// Reprice: every stored cost doubles.
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Where("1 = 1").Update("cost", gorm.Expr("cost * 2")).Error)
		for i := range recs {
			recs[i].Cost *= 2
		}
		replicas.Deliver(replicas.SignalSpendRecalculated)

		want := expectedRollups(recs)
		require.Eventually(t, func() bool {
			got := storedRollups(t, db)
			for k, w := range want {
				if g, ok := got[k]; !ok || g.Cost < w.Cost-1e-6 || g.Cost > w.Cost+1e-6 {
					return false
				}
			}
			return true
		}, 30*time.Second, 20*time.Millisecond)
	})
}

// The backfill works a day at a time, newest first, within the cycle's
// budget, and marks itself done when it reaches the retention.
func TestBackfillIsChunkedAndResumes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		r := testRoller(db, rollNow)
		r.backfillBudget = time.Nanosecond // one chunk per cycle

		require.NoError(t, r.Cycle(ctx))
		st := loadState(t, db)
		assert.Nil(t, st.BackfillDoneAt)
		require.NotNil(t, st.BackfillFrom)
		assert.True(t, st.BackfillFrom.Equal(nextHour(rollNow).Add(-backfillChunk)), "the newest day first: %s", st.BackfillFrom)

		// A new roller (a restart, or a new leader) resumes where it was.
		r2 := testRoller(db, rollNow)
		r2.backfillBudget = time.Nanosecond
		require.NoError(t, r2.Cycle(ctx))
		assert.True(t, loadState(t, db).BackfillFrom.Equal(nextHour(rollNow).Add(-2*backfillChunk)))

		cycles := 0
		for loadState(t, db).BackfillDoneAt == nil {
			require.NoError(t, r2.Cycle(ctx))
			cycles++
			require.Less(t, cycles, 40)
		}
		assert.False(t, loadState(t, db).BackfillFrom.After(rollNow.Truncate(time.Hour).Add(-RollupRetention)))
	})
}

// Start returns before the backfill has done anything.
func TestStartDoesNotWaitForBackfill(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	r := NewRoller(db)
	r.interval = time.Hour
	r.mu.Lock() // hold the first cycle
	start := time.Now()
	r.Start()
	assert.Less(t, time.Since(start), time.Second)
	var n int64
	require.NoError(t, db.Model(&models.SpendAnomalyState{}).Count(&n).Error)
	assert.Zero(t, n, "no backfill state yet")
	r.mu.Unlock()
	r.Stop()
}

// Only the leader writes rollups and state; every replica prunes rollups
// past retention.
func TestNonLeaderOnlyPrunes_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		insertRecords(t, db, randomRecords(rand.New(rand.NewSource(3)), 20, rollNow, 5))
		old := models.SpendRollupHour{ScopeType: models.SpendScopeOrg, Hour: rollNow.Truncate(time.Hour).Add(-RollupRetention - time.Hour), Currency: "USD", Cost: 1}
		kept := models.SpendRollupHour{ScopeType: models.SpendScopeOrg, Hour: rollNow.Truncate(time.Hour).Add(-RollupRetention + time.Hour), Currency: "USD", Cost: 1}
		require.NoError(t, db.Create(&old).Error)
		require.NoError(t, db.Create(&kept).Error)

		r := testRoller(db, rollNow)
		r.isLeader = func() bool { return false }
		require.NoError(t, r.CatchUp(ctx))

		var n int64
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Count(&n).Error)
		assert.Zero(t, n, "a non-leader writes no state")
		var hours []time.Time
		require.NoError(t, db.Model(&models.SpendRollupHour{}).Pluck("hour", &hours).Error)
		require.Len(t, hours, 1, "only the retained rollup is left, and none was written")
		assert.True(t, hours[0].Equal(kept.Hour))
	})
}

// The lifecycle can create the state row first (advancing a watermark,
// with no cursor or backfill): the roller still initialises its part,
// backfills the retention, rolls nothing unbounded and counts no history as
// late.
func TestRollerInitialisesARowCreatedByTheLifecycle_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		recs := randomRecords(rand.New(rand.NewSource(4)), 200, rollNow, 48)
		insertRecords(t, db, recs)
		wm := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
		require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, HourWatermark: &wm}).Error)

		r := testRoller(db, rollNow)
		require.NoError(t, r.CatchUp(ctx))
		st := loadState(t, db)
		require.NotNil(t, st.BackfillDoneAt, "the backfill ran")
		assert.Greater(t, st.RollCursorID, uint(0))
		require.NotNil(t, st.HourWatermark)
		assert.True(t, st.HourWatermark.Equal(wm), "the lifecycle's watermark is kept")
		assert.Zero(t, r.LateRows(), "history is not late")
		assertRollupsMatch(t, expectedRollups(recs), storedRollups(t, db))
	})
}

// Chat records written in a non-UTC zone (Studio writes local time) land in
// their UTC hour on both engines, including rows near hour boundaries.
func TestRollupsOfNonUTCRecords_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		zone := time.FixedZone("UTC+5:30", 5*3600+1800)
		recs := randomRecords(rand.New(rand.NewSource(5)), 300, rollNow, 48)
		for i := range recs {
			if i%5 == 0 { // on an hour boundary, and just before one
				recs[i].TimeStamp = recs[i].TimeStamp.Truncate(time.Hour).Add(-time.Duration(i%2) * time.Millisecond)
			}
			recs[i].TimeStamp = recs[i].TimeStamp.In(zone)
		}
		insertRecords(t, db, recs)

		r := testRoller(db, rollNow)
		require.NoError(t, r.CatchUp(ctx))
		assertRollupsMatch(t, expectedRollups(recs), storedRollups(t, db))

		more := randomRecords(rand.New(rand.NewSource(6)), 50, rollNow, 48)
		for i := range more {
			more[i].TimeStamp = more[i].TimeStamp.In(zone)
		}
		insertRecords(t, db, more)
		require.NoError(t, r.Cycle(ctx))
		assertRollupsMatch(t, expectedRollups(append(recs, more...)), storedRollups(t, db))
	})
}

// Studio never runs ANALYZE on SQLite: the recompute must still read
// llm_chat_records through the time index for every scope.
func TestRecomputeUsesTheTimeIndexOnSQLite(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	insertRecords(t, db, randomRecords(rand.New(rand.NewSource(7)), 200, rollNow, 48))
	from := rollNow.Truncate(time.Hour).Add(-3 * time.Hour)
	for _, sc := range rollupScopes {
		var rows []rollupRow
		sql := db.ToSQL(func(tx *gorm.DB) *gorm.DB {
			return recomputeQuery(tx, sc, from, from.Add(time.Hour)).Scan(&rows)
		})
		var plan []struct {
			ID, Parent, Notused int
			Detail              string
		}
		require.NoError(t, db.Raw("EXPLAIN QUERY PLAN "+sql).Scan(&plan).Error)
		var details []string
		for _, p := range plan {
			details = append(details, p.Detail)
		}
		joined := strings.Join(details, " | ")
		assert.Contains(t, joined, "USING INDEX idx_llm_chat_records_time", "%s scope plan: %s", sc.typ, joined)
	}
}

// Soft-deleted chat records are not rolled up, on either engine.
func TestSoftDeletedRecordsAreNotRolled_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		recs := randomRecords(rand.New(rand.NewSource(8)), 60, rollNow, 24)
		insertRecords(t, db, recs)
		var gone models.LLMChatRecord
		require.NoError(t, db.Order("id").First(&gone).Error)
		require.NoError(t, db.Delete(&gone).Error)

		require.NoError(t, testRoller(db, rollNow).CatchUp(context.Background()))
		var kept []models.LLMChatRecord
		require.NoError(t, db.Find(&kept).Error)
		require.Len(t, kept, len(recs)-1)
		assertRollupsMatch(t, expectedRollups(kept), storedRollups(t, db))
	})
}
