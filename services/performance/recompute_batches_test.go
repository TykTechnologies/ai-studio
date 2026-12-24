package performance

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// seedChatRecords adds n chat records of llmID one second apart from at.
func seedChatRecords(t *testing.T, db *gorm.DB, llmID uint, at time.Time, n int) {
	t.Helper()
	recs := make([]models.LLMChatRecord, 0, n)
	for i := 0; i < n; i++ {
		recs = append(recs, models.LLMChatRecord{Name: "m", LLMID: llmID, TotalTimeMS: 100, TimeStamp: at.Add(time.Duration(i%3600) * time.Second)})
	}
	require.NoError(t, db.CreateInBatches(recs, 200).Error)
}

// requestsByLLM sums the rollups' requests per LLM.
func requestsByLLM(t *testing.T, db *gorm.DB) map[uint]int64 {
	t.Helper()
	out := map[uint]int64{}
	for k, r := range rollups(t, db) {
		out[k.llmID] += r.Requests
	}
	return out
}

// An hour with more than readBatch chat records rolls up every record once
// and finishes (yve1.65): FindInBatches into chatRow took the last row's
// llm_id as the cursor, so a small LLM id repeated the same page forever and
// a large one skipped the rest.
func TestRollupMoreThanOneBatch_Postgres(t *testing.T) {
	hour := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
	cases := []struct {
		name string
		seed map[uint]int
	}{
		{"small llm id", map[uint]int{3: readBatch + 500}},
		{"large llm id", map[uint]int{900000: readBatch + 500}},
		{"both", map[uint]int{3: readBatch + 500, 900000: readBatch + 100}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				migrateAnalytics(t, db)
				for _, id := range []uint{3, 900000} {
					if n := tc.seed[id]; n > 0 {
						seedChatRecords(t, db, id, hour, n)
					}
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				require.NoError(t, testRoller(db, config.PerformanceConfig{}).recompute(ctx, hour, hour.Add(time.Hour), time.Time{}))
				want := map[uint]int64{}
				for id, n := range tc.seed {
					want[id] = int64(n)
				}
				assert.Equal(t, want, requestsByLLM(t, db))
			})
		})
	}
}

// The upgrade backfill finishes a chunk with more than readBatch records
// and counts each once.
func TestRollupBackfillMoreThanOneBatch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		old := rollNow.Truncate(time.Hour).Add(-3 * 24 * time.Hour)
		seedChatRecords(t, db, 3, old, readBatch+400)
		seedChatRecords(t, db, 5, old.Add(-2*time.Hour), 10)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		require.NoError(t, testRoller(db, config.PerformanceConfig{RetentionDays: 7}).CatchUp(ctx))
		var st models.PerformanceRollupState
		require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		require.NotNil(t, st.BackfillDoneAt)
		assert.Equal(t, map[uint]int64{3: int64(readBatch + 400), 5: 10}, requestsByLLM(t, db))
	})
}

// Paging returns every record in the window exactly once, also when many
// records share a time stamp (the Postgres key is time_stamp, then id) and
// when the page size divides the count.
func TestForEachChatBatch_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		hour := rollNow.Truncate(time.Hour).Add(-time.Hour)
		var recs []models.LLMChatRecord
		// Inserted newest first, so id order is not time order.
		for s := 4; s >= 0; s-- {
			for i := 0; i < 10; i++ {
				recs = append(recs, models.LLMChatRecord{Name: "m", LLMID: uint(1 + i%2), TimeStamp: hour.Add(time.Duration(s) * time.Minute)})
			}
		}
		// Outside the window.
		recs = append(recs,
			models.LLMChatRecord{Name: "m", LLMID: 1, TimeStamp: hour.Add(-time.Second)},
			models.LLMChatRecord{Name: "m", LLMID: 1, TimeStamp: hour.Add(time.Hour)})
		require.NoError(t, db.Create(&recs).Error)

		for _, size := range []int{1, 7, 10, 50, 51} {
			seen := map[uint]int{}
			pages := 0
			// A page that never advances fails on the deadline, not the
			// test binary's timeout.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			require.NoError(t, forEachChatBatch(db.WithContext(ctx), hour, hour.Add(time.Hour), size, time.Time{}, func(b []chatRow) {
				pages++
				assert.LessOrEqual(t, len(b), size)
				for _, c := range b {
					seen[c.ID]++
				}
			}))
			assert.Len(t, seen, 50, "size %d", size)
			for id, n := range seen {
				assert.Equal(t, 1, n, "size %d: id %d read %d times", size, id, n)
			}
			assert.LessOrEqual(t, pages, 50/size+1, "size %d", size)
		}
	})
}

// seedProxyLogs adds n proxy logs of llmID one second apart from at: every
// tenth a 500, every other one routed by model router 7.
func seedProxyLogs(t *testing.T, db *gorm.DB, llmID uint, at time.Time, n int) {
	t.Helper()
	router := uint(7)
	logs := make([]models.ProxyLog, 0, n)
	for i := 0; i < n; i++ {
		l := models.ProxyLog{LLMID: llmID, ModelName: "LLM", RequestedModel: str("m"), TimeStamp: at.Add(time.Duration(i%3600) * time.Second), ResponseCode: 200, RequestBody: "{}"}
		if i%10 == 0 {
			l.ResponseCode = 500
		}
		if i%2 == 0 {
			l.RouterKind, l.RouterID = "model_router", &router
		}
		logs = append(logs, l)
	}
	require.NoError(t, db.CreateInBatches(logs, 500).Error)
}

// An hour with more than logReadBatch proxy logs counts every attempt,
// error and routed attempt once over its pages (yve1.68).
func TestRollupLogsMoreThanOnePage_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		hour := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
		n := logReadBatch + 300
		seedProxyLogs(t, db, 3, hour, n)
		require.NoError(t, testRoller(db, config.PerformanceConfig{}).recompute(context.Background(), hour, hour.Add(time.Hour), time.Time{}))
		var attempts, errs int64
		for k, r := range rollups(t, db) {
			assert.Equal(t, uint(3), k.llmID)
			attempts += r.Attempts
			errs += r.ProviderErrors
		}
		assert.Equal(t, int64(n), attempts)
		assert.Equal(t, int64((n+9)/10), errs)
		var routed []models.PerformanceRouterHour
		require.NoError(t, db.Find(&routed).Error)
		var routedAttempts, routedErrs int64
		for _, r := range routed {
			routedAttempts += r.Attempts
			routedErrs += r.ProviderErrors
		}
		assert.Equal(t, int64((n+1)/2), routedAttempts)
		assert.Equal(t, int64((n+9)/10), routedErrs, "every 500 is on an even row")
	})
}

// Proxy log pages hold every row in the window exactly once, also with
// tied time stamps and ids out of time order.
func TestForEachLogPage_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		hour := rollNow.Truncate(time.Hour).Add(-time.Hour)
		var logs []models.ProxyLog
		for s := 4; s >= 0; s-- {
			for i := 0; i < 10; i++ {
				logs = append(logs, models.ProxyLog{LLMID: 1, TimeStamp: hour.Add(time.Duration(s) * time.Minute), ResponseCode: 200})
			}
		}
		logs = append(logs,
			models.ProxyLog{LLMID: 1, TimeStamp: hour.Add(-time.Second), ResponseCode: 200},
			models.ProxyLog{LLMID: 1, TimeStamp: hour.Add(time.Hour), ResponseCode: 200})
		require.NoError(t, db.Create(&logs).Error)

		for _, size := range []int{1, 7, 10, 50, 51} {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			seen := map[uint]int{}
			require.NoError(t, forEachLogPage(db.WithContext(ctx), hour, hour.Add(time.Hour), size, time.Time{}, func(page *gorm.DB) error {
				var ids []uint
				if err := db.WithContext(ctx).Table("(?) AS p", page).Pluck("id", &ids).Error; err != nil {
					return err
				}
				assert.LessOrEqual(t, len(ids), size)
				for _, id := range ids {
					seen[id]++
				}
				return nil
			}))
			assert.Len(t, seen, 50, "size %d", size)
			for id, n := range seen {
				assert.Equal(t, 1, n, "size %d: id %d read %d times", size, id, n)
			}
		}
	})
}

// A backfill chunk that runs past the cycle's budget is dropped unwritten
// and the chunks are halved, down to one hour, which always finishes: the
// backfill completes with every record counted once (yve1.68).
func TestRollupBackfillChunkOverBudget_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		old := rollNow.Truncate(time.Hour).Add(-2 * 24 * time.Hour)
		seedChatRecords(t, db, 3, old, readBatch+100)
		seedProxyLogs(t, db, 3, old, logReadBatch+100)
		ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		r := testRoller(db, config.PerformanceConfig{RetentionDays: 3})
		r.backfillBudget = time.Nanosecond
		var st models.PerformanceRollupState
		for i := 0; i < 200 && st.BackfillDoneAt == nil; i++ {
			require.NoError(t, r.Cycle(ctx))
			require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		}
		require.NotNil(t, st.BackfillDoneAt)
		assert.Equal(t, time.Hour, r.chunk, "6 h, 3 h, then 1 h")
		var requests, attempts int64
		for _, row := range rollups(t, db) {
			requests += row.Requests
			attempts += row.Attempts
		}
		assert.Equal(t, int64(readBatch+100), requests)
		assert.Equal(t, int64(logReadBatch+100), attempts)
	})
}

// A proxy log's model comes from its attempt's chat record: never from a
// guardrail judge record that shares the request id and LLM, and, of
// several records (a failover chain naming the LLM twice), the latest.
func TestRollupLogModelSkipsJudgeTakesLatest_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		hour := rollNow.Truncate(time.Hour).Add(-time.Hour)
		at := hour.Add(5 * time.Minute)
		judge := models.GuardrailJudgeInteraction
		recs := []models.LLMChatRecord{
			{Name: "older", LLMID: 1, RequestID: "req-a", TimeStamp: at},
			{Name: "newer", LLMID: 1, RequestID: "req-a", TimeStamp: at},
			{Name: "judge-model", LLMID: 1, RequestID: "req-a", TimeStamp: at, InteractionType: judge},
			{Name: "judge-model", LLMID: 1, RequestID: "req-b", TimeStamp: at, InteractionType: judge},
			{Name: "classifier-model", LLMID: 1, RequestID: "req-a", TimeStamp: at, InteractionType: models.ContextClassifierInteraction},
			{Name: "classifier-model", LLMID: 1, RequestID: "req-b", TimeStamp: at, InteractionType: models.ContextClassifierInteraction},
		}
		for i := range recs {
			require.NoError(t, db.Create(&recs[i]).Error)
		}
		logs := []models.ProxyLog{
			{LLMID: 1, RequestID: "req-a", RequestedModel: str("requested"), TimeStamp: at, ResponseCode: 500, RequestBody: "{}"},
			{LLMID: 1, RequestID: "req-b", RequestedModel: str("requested"), TimeStamp: at, ResponseCode: 500, RequestBody: "{}"},
		}
		require.NoError(t, db.Create(&logs).Error)
		require.NoError(t, testRoller(db, config.PerformanceConfig{}).recompute(context.Background(), hour, hour.Add(time.Hour), time.Time{}))
		attempts := map[string]int64{}
		for k, r := range rollups(t, db) {
			if r.Attempts > 0 {
				attempts[k.model] += r.Attempts
			}
		}
		assert.Equal(t, map[string]int64{"newer": 1, "requested": 1}, attempts,
			"req-a: the latest non-judge record; req-b: only a judge record, so the requested model")
	})
}
