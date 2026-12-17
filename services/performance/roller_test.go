package performance

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// rollNow is the tests' clock: mid-hour, so the current hour is partial.
var rollNow = time.Date(2026, 12, 7, 14, 30, 0, 0, time.UTC)

func testRoller(db *gorm.DB, conf config.PerformanceConfig) *Roller {
	r := NewRoller(db, conf)
	r.now = func() time.Time { return rollNow }
	r.isLeader = func() bool { return true }
	r.pause = 0
	return r
}

// migrateAnalytics adds the analytics tables (analytics.Migrate) to a
// pgtest database.
func migrateAnalytics(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(models.AnalyticsModels()...))
}

func i64(v int64) *int64   { return &v }
func yes() *bool           { b := true; return &b }
func str(v string) *string { return &v }

// rollups reads every rollup row keyed by LLM, model, hour and streaming.
func rollups(t *testing.T, db *gorm.DB) map[rollupKey]models.PerformanceRollupHour {
	t.Helper()
	var rows []models.PerformanceRollupHour
	require.NoError(t, db.Find(&rows).Error)
	out := map[rollupKey]models.PerformanceRollupHour{}
	for _, r := range rows {
		out[rollupKey{r.LLMID, r.Model, r.Hour.UTC(), r.Streaming}] = r
	}
	return out
}

// Seeded chat records give the expected counts, sums and buckets: NULL
// timings are left out of their metric, short completions out of output
// speed only, native batch usage and records without an LLM out of
// everything.
func TestRollupTimings_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{})
		ctx := context.Background()
		require.NoError(t, r.CatchUp(ctx)) // first start: nothing to backfill

		h := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
		at := h.Add(10 * time.Minute)
		recs := []models.LLMChatRecord{
			// Streaming, fully measured: 101 tokens in 2 s of generation.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 2350, ResponseTokens: 101, Streaming: yes(),
				TTFTMS: i64(840), FirstAnswerMS: i64(1200), ProviderTTFTMS: i64(800), ProviderMS: i64(2200),
				GenerationMS: i64(2000), OverheadAuthMS: i64(10), OverheadFiltersMS: i64(100),
				OverheadTranslateMS: i64(0), OverheadResponseMS: i64(40)},
			// Streaming, 5 output tokens: left out of output speed only.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 900, ResponseTokens: 5, Streaming: yes(),
				TTFTMS: i64(300), FirstAnswerMS: i64(300), ProviderTTFTMS: i64(290), ProviderMS: i64(850), GenerationMS: i64(500)},
			// Not streamed: end-to-end, provider and overhead only.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 1000, ResponseTokens: 50, Streaming: new(bool),
				ProviderMS: i64(950), OverheadAuthMS: i64(20)},
			// An older row: end-to-end only, on the streaming = false row.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 400, ResponseTokens: 20},
			// Not measured at all (total 0): a request, no sample.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at},
			// Excluded: native batch usage and a record with no LLM.
			{LLMID: 1, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 0, ServiceTier: "batch"},
			{LLMID: 0, Name: "gpt-4o", TimeStamp: at, TotalTimeMS: 500},
			// Another model of the same LLM.
			{LLMID: 1, Name: "gpt-4o-mini", TimeStamp: at, TotalTimeMS: 300},
			// Two over-long names (multi-byte) that agree on their first
			// PerformanceModelMaxLen characters: one clipped row.
			{LLMID: 2, Name: strings.Repeat("é", 300) + "a", TimeStamp: at, TotalTimeMS: 100},
			{LLMID: 2, Name: strings.Repeat("é", 300) + "b", TimeStamp: at, TotalTimeMS: 100},
		}
		require.NoError(t, db.Create(&recs).Error)
		require.NoError(t, r.CatchUp(ctx))

		got := rollups(t, db)
		require.Len(t, got, 4)
		assert.Equal(t, int64(2), got[rollupKey{2, strings.Repeat("é", models.PerformanceModelMaxLen), h, false}].Requests)

		s := got[rollupKey{1, "gpt-4o", h, true}]
		assert.Equal(t, int64(2), s.Requests)
		assert.Equal(t, models.PerformanceBucketVersion, s.BucketVersion)
		m := s.Metrics
		assert.Equal(t, models.PerformanceHistogram{N: 2, Sum: 3250, Buckets: map[int]int64{
			models.PerformanceBucketIndex(2350): 1, models.PerformanceBucketIndex(900): 1}}, *m.EndToEnd)
		assert.Equal(t, int64(2), m.TTFT.N)
		assert.Equal(t, 1140.0, m.TTFT.Sum)
		assert.Equal(t, 1500.0, m.FirstAnswer.Sum)
		assert.Equal(t, 1090.0, m.ProviderTTFT.Sum)
		assert.Equal(t, 3050.0, m.Provider.Sum)
		assert.Equal(t, models.PerformanceHistogram{N: 2, Sum: 150 + 50, Buckets: map[int]int64{
			models.PerformanceBucketIndex(150): 1, models.PerformanceBucketIndex(50): 1}}, *m.Overhead)
		// (101 − 1) tokens ÷ 2 s; the 5-token request is left out.
		assert.Equal(t, models.PerformanceHistogram{N: 1, Sum: 50, Buckets: map[int]int64{models.PerformanceBucketIndex(50): 1}}, *m.OutputSpeed)
		assert.Equal(t, int64(1), m.OverheadAuth.N, "NULL left out")
		assert.Equal(t, int64(1), m.OverheadFilters.N)
		assert.Equal(t, models.PerformanceHistogram{N: 1, Sum: 0, Buckets: map[int]int64{0: 1}}, *m.OverheadTranslate, "a measured 0 counts")
		assert.Equal(t, 40.0, m.OverheadResponse.Sum)

		n := got[rollupKey{1, "gpt-4o", h, false}]
		assert.Equal(t, int64(3), n.Requests, "streamed false, older, and unmeasured")
		assert.Equal(t, int64(2), n.Metrics.EndToEnd.N)
		assert.Equal(t, 1400.0, n.Metrics.EndToEnd.Sum)
		assert.Equal(t, int64(1), n.Metrics.Provider.N)
		assert.Equal(t, 50.0, n.Metrics.Overhead.Sum)
		assert.Nil(t, n.Metrics.TTFT, "no streaming metric without samples")
		assert.Nil(t, n.Metrics.OutputSpeed)
		assert.Nil(t, n.Metrics.OverheadFilters)

		assert.Equal(t, int64(1), got[rollupKey{1, "gpt-4o-mini", h, false}].Requests)
	})
}

// Error counting from proxy_logs: 10 attempts with three 429s and two 500s
// give 5 errors and 3 429s; gateway refusals and native batch rows are not
// attempts; a failover A→B counts A's failed attempt against A only.
func TestRollupErrors_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{})
		ctx := context.Background()
		require.NoError(t, r.CatchUp(ctx))

		h := rollNow.Truncate(time.Hour).Add(-time.Hour)
		at := h.Add(5 * time.Minute)
		f, tr := false, true
		logs := []models.ProxyLog{}
		code := func(llm uint, c int, body string) models.ProxyLog {
			return models.ProxyLog{LLMID: llm, ModelName: "OpenAI prod", TimeStamp: at, ResponseCode: c, ResponseBody: body, Blocked: &f, RequestBody: "{}"}
		}
		for _, c := range []int{200, 200, 200, 200, 200, 429, 429, 429, 500, 500} {
			logs = append(logs, code(1, c, `{"error":{"message":"x"}}`))
		}
		budget := code(1, 403, `{"error":"Budget limit exceeded: x"}`)
		budget.Blocked = &tr
		filterOld := code(1, 400, `{"error":"policy_violation","detail":"Filter: pii blocked this request"}`)
		filterOld.Blocked = nil // a row from before the flag
		forbiddenOld := code(1, 403, `{}`)
		forbiddenOld.Blocked = nil
		limiter := code(1, 429, `{"error":"Rate limit exceeded: rule-a"}`)
		limiterDown := code(1, 503, `{"error":"rate limiter storage unavailable"}`)
		settle := code(1, 200, `{"native_resource":"message_batch","requests":3}`)
		settle.ServiceTier, settle.RequestBody = "batch", ""
		results := code(1, 200, `{"results_lines":3,"blocked_lines":0,"complete":true}`)
		noLLM := code(0, 401, `{"error":"credential_inactive"}`)
		logs = append(logs, budget, filterOld, forbiddenOld, limiter, limiterDown, settle, results, noLLM)

		// Failover: LLM 2 times out, LLM 3 serves the request.
		a := code(2, 504, `{"status":504,"message":"failed to make upstream request"}`)
		a.RequestID = "req-f"
		from := uint(2)
		b := code(3, 200, `{}`)
		b.RequestID, b.FailoverFromLLMID, b.FailoverAttempt = "req-f", &from, 1
		// A NULL body on an error does not hide it.
		nullBody := code(2, 500, "")
		logs = append(logs, a, b, nullBody)

		// Recorded by the gateway (LLM 4): gateway_refused decides, whatever
		// the status and body say, and requested_model names the model.
		refused429 := code(4, 429, "")
		refused429.GatewayRefused = &tr
		provider403 := code(4, 403, `{"error":{"message":"forbidden by provider"}}`)
		provider403.GatewayRefused, provider403.RequestedModel = &f, str("gpt-4o")
		provider429 := code(4, 429, `{"error":"Rate limit exceeded: looks like ours"}`)
		provider429.GatewayRefused, provider429.RequestedModel = &f, str("gpt-4o")
		logs = append(logs, refused429, provider403, provider429)

		// LLM 5: two requested models that clip to one name add up on its
		// row. A 200 whose body is over nativeBodyMax is never matched (the
		// body is only sized), so even one starting with a native marker
		// counts as an attempt.
		long := strings.Repeat("é", models.PerformanceModelMaxLen)
		clipA := code(5, 500, `{}`)
		clipA.RequestedModel = str(long + "a")
		clipB := code(5, 429, `{}`)
		clipB.RequestedModel = str(long + "b")
		big := code(5, 200, `{"results_lines":3,"pad":"`+strings.Repeat("x", nativeBodyMax)+`"}`)
		big.RequestedModel = str(long + "c")
		logs = append(logs, clipA, clipB, big)
		require.NoError(t, db.Create(&logs).Error)
		require.NoError(t, db.Model(&models.ProxyLog{}).Where("id = ?", nullBody.ID).Update("response_body", gorm.Expr("NULL")).Error)
		// B's chat record names the model of its attempt.
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 3, Name: "claude-sonnet", RequestID: "req-f", TimeStamp: at, TotalTimeMS: 700}).Error)

		require.NoError(t, r.CatchUp(ctx))
		got := rollups(t, db)

		one := got[rollupKey{1, "", h, false}]
		assert.Equal(t, int64(10), one.Attempts)
		assert.Equal(t, int64(5), one.ProviderErrors)
		assert.Equal(t, int64(3), one.RateLimited)
		assert.Zero(t, one.Timeouts)
		assert.Zero(t, one.Requests, "no chat records")

		two := got[rollupKey{2, "", h, false}]
		assert.Equal(t, int64(2), two.Attempts)
		assert.Equal(t, int64(2), two.ProviderErrors)
		assert.Equal(t, int64(1), two.Timeouts)

		three := got[rollupKey{3, "claude-sonnet", h, false}]
		assert.Equal(t, int64(1), three.Attempts, "the model from the attempt's chat record")
		assert.Zero(t, three.ProviderErrors, "A's failure is not B's")
		assert.Equal(t, int64(1), three.Requests)
		four := got[rollupKey{4, "gpt-4o", h, false}]
		assert.Equal(t, int64(2), four.Attempts, "the recorded refusal is not an attempt")
		assert.Equal(t, int64(2), four.ProviderErrors)
		assert.Equal(t, int64(1), four.RateLimited)
		_, unattributed := got[rollupKey{4, "", h, false}]
		assert.False(t, unattributed)

		_, stray := got[rollupKey{3, "", h, false}]
		assert.False(t, stray)

		five := got[rollupKey{5, long, h, false}]
		assert.Equal(t, int64(3), five.Attempts, "clipped names add up; a large body is not read as native")
		assert.Equal(t, int64(2), five.ProviderErrors)
		assert.Equal(t, int64(1), five.RateLimited)
	})
}

// A rerun of an hour, and a second replica's roller, write the same rows
// (SET, never +=); new rows mark their hour dirty and are rolled on the
// next cycle.
func TestRollupIdempotent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{})
		ctx := context.Background()
		require.NoError(t, r.CatchUp(ctx))

		h := rollNow.Truncate(time.Hour)
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: h.Add(time.Minute), TotalTimeMS: 100}).Error)
		require.NoError(t, db.Create(&models.ProxyLog{LLMID: 1, ModelName: "LLM one", RequestedModel: str("m"), TimeStamp: h.Add(time.Minute), ResponseCode: 500, RequestBody: "{}"}).Error)
		require.NoError(t, r.Cycle(ctx))
		first := rollups(t, db)
		require.Len(t, first, 1, "the error is the model's, by requested_model")

		for i := 0; i < 3; i++ {
			require.NoError(t, r.recompute(ctx, h, h.Add(time.Hour), time.Time{}))
		}
		other := testRoller(db, config.PerformanceConfig{})
		require.NoError(t, other.Cycle(ctx))
		require.NoError(t, other.recompute(ctx, h, h.Add(time.Hour), time.Time{}))
		again := rollups(t, db)
		require.Len(t, again, 1)
		for k, v := range first {
			assert.Equal(t, v.Requests, again[k].Requests)
			assert.Equal(t, v.Attempts, again[k].Attempts)
			assert.Equal(t, v.ProviderErrors, again[k].ProviderErrors)
			assert.Equal(t, v.Metrics, again[k].Metrics)
		}

		// A later record in the same hour: the hour is recomputed.
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: h.Add(2 * time.Minute), TotalTimeMS: 300}).Error)
		require.NoError(t, r.Cycle(ctx))
		row := rollups(t, db)[rollupKey{1, "m", h, false}]
		assert.Equal(t, int64(2), row.Requests)
		assert.Equal(t, 400.0, row.Metrics.EndToEnd.Sum)
		assert.Equal(t, int64(1), row.Attempts)

		// The cursors pass the rows once they have settled.
		for i := 0; i <= rollSettleCycles; i++ {
			require.NoError(t, r.Cycle(ctx))
		}
		var st models.PerformanceRollupState
		require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		var maxChat, maxLog uint
		require.NoError(t, db.Model(&models.LLMChatRecord{}).Select("MAX(id)").Scan(&maxChat).Error)
		require.NoError(t, db.Model(&models.ProxyLog{}).Select("MAX(id)").Scan(&maxLog).Error)
		assert.Equal(t, maxChat, st.ChatCursorID)
		assert.Equal(t, maxLog, st.LogCursorID)
	})
}

// A follower prunes but writes nothing.
func TestRollupFollower_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{})
		r.isLeader = func() bool { return false }
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: rollNow.Add(-time.Hour), TotalTimeMS: 100}).Error)
		require.NoError(t, r.CatchUp(context.Background()))
		assert.Empty(t, rollups(t, db))
		var n int64
		require.NoError(t, db.Model(&models.PerformanceRollupState{}).Count(&n).Error)
		assert.Zero(t, n)
	})
}

// With 7 days' retention, rollups older than 7 days are pruned (on every
// replica, followers included).
func TestRollupRetention_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{RetentionDays: 7})
		r.isLeader = func() bool { return false }
		cur := rollNow.Truncate(time.Hour)
		for _, age := range []time.Duration{8 * 24 * time.Hour, 7*24*time.Hour + time.Hour, 7 * 24 * time.Hour, 6 * 24 * time.Hour} {
			require.NoError(t, db.Create(&models.PerformanceRollupHour{LLMID: 1, Model: "m", Hour: cur.Add(-age)}).Error)
		}
		require.NoError(t, r.Cycle(context.Background()))
		var hours []time.Time
		require.NoError(t, db.Model(&models.PerformanceRollupHour{}).Order("hour").Pluck("hour", &hours).Error)
		require.Len(t, hours, 2)
		assert.True(t, hours[0].Equal(cur.Add(-7*24*time.Hour)))
		assert.True(t, hours[1].Equal(cur.Add(-6*24*time.Hour)))
	})
}

// First start on an install with 30 days of records: end-to-end and errors
// are backfilled for every hour within retention, newest first, a budget
// at a time; the time timings are recorded from is stored; records written
// after the upgrade roll their timings too.
func TestRollupBackfill_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		ctx := context.Background()
		var recs []models.LLMChatRecord
		var logs []models.ProxyLog
		for d := 0; d < 30; d++ {
			at := rollNow.Add(-time.Duration(d)*24*time.Hour - time.Hour)
			recs = append(recs, models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: at, TotalTimeMS: 100 + d})
			logs = append(logs, models.ProxyLog{LLMID: 1, ModelName: "LLM one", RequestedModel: str("m"), TimeStamp: at, ResponseCode: 500, RequestBody: "{}"})
		}
		require.NoError(t, db.CreateInBatches(recs, 100).Error)
		require.NoError(t, db.CreateInBatches(logs, 100).Error)

		// 7 days' retention: the backfill stops at 7 days.
		short := testRoller(db, config.PerformanceConfig{RetentionDays: 7})
		require.NoError(t, short.CatchUp(ctx))
		var n int64
		require.NoError(t, db.Model(&models.PerformanceRollupHour{}).Count(&n).Error)
		assert.Equal(t, int64(7), n, "one hour a day for the 7 retained days")

		// Default retention on a fresh state: all 30 days, in slices.
		require.NoError(t, db.Where("1 = 1").Delete(&models.PerformanceRollupState{}).Error)
		r := testRoller(db, config.PerformanceConfig{})
		r.backfillBudget = time.Nanosecond // one chunk per cycle
		require.NoError(t, r.Cycle(ctx))
		var st models.PerformanceRollupState
		require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		require.NotNil(t, st.TimingsRecordedFrom)
		assert.True(t, st.TimingsRecordedFrom.Equal(rollNow))
		require.NotNil(t, st.BackfillFrom)
		assert.True(t, st.BackfillFrom.Equal(rollNow.Truncate(time.Hour).Add(time.Hour-backfillChunk)), "one chunk, newest first")
		assert.Nil(t, st.BackfillDoneAt)
		for i := 0; i < 200 && st.BackfillDoneAt == nil; i++ {
			require.NoError(t, r.Cycle(ctx))
			require.NoError(t, db.First(&st, models.PerformanceRollupStateID).Error)
		}
		require.NotNil(t, st.BackfillDoneAt)
		got := rollups(t, db)
		require.Len(t, got, 30)
		for _, rec := range recs {
			row := got[rollupKey{1, "m", rec.TimeStamp.UTC().Truncate(time.Hour), false}]
			assert.Equal(t, int64(1), row.Requests)
			assert.Equal(t, float64(rec.TotalTimeMS), row.Metrics.EndToEnd.Sum)
			assert.Equal(t, int64(1), row.ProviderErrors)
			assert.Nil(t, row.Metrics.TTFT, "no timings before the upgrade")
		}
		assert.True(t, st.TimingsRecordedFrom.Equal(rollNow), "kept once set")

		// After the upgrade: a streamed record with timings rolls them.
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: rollNow, TotalTimeMS: 900, Streaming: yes(), TTFTMS: i64(300)}).Error)
		require.NoError(t, r.Cycle(ctx))
		row := rollups(t, db)[rollupKey{1, "m", rollNow.Truncate(time.Hour), true}]
		require.NotNil(t, row.Metrics.TTFT)
		assert.Equal(t, 300.0, row.Metrics.TTFT.Sum)
	})
}

// A router's attempts per target: its share of traffic and errors, without
// the attempts it did not route and without gateway refusals, keyed on the
// router id; pruned with the same retention. An older row (no router_id)
// counts only when its slug names exactly one router: two routers sharing a
// slug in different namespaces are never merged.
func TestRollupRouterTargets_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		r := testRoller(db, config.PerformanceConfig{RetentionDays: 7})
		ctx := context.Background()
		require.NoError(t, r.CatchUp(ctx))

		fast := models.ModelRouter{Name: "fast", Slug: "fast"}
		dupA := models.ModelRouter{Name: "dup a", Slug: "dup", Namespace: "a"}
		dupB := models.ModelRouter{Name: "dup b", Slug: "dup", Namespace: "b"}
		for _, m := range []*models.ModelRouter{&fast, &dupA, &dupB} {
			require.NoError(t, db.Create(m).Error)
		}

		h := rollNow.Truncate(time.Hour).Add(-time.Hour)
		f, tr := false, true
		routed := func(router *models.ModelRouter, llm uint, code int, target string) models.ProxyLog {
			return models.ProxyLog{LLMID: llm, TimeStamp: h.Add(time.Minute), ResponseCode: code, RequestBody: "{}",
				RouterKind: "model_router", RouterSlug: router.Slug, RouterID: &router.ID, RouteTargetModel: target, GatewayRefused: &f}
		}
		old := func(l models.ProxyLog) models.ProxyLog { l.RouterID = nil; return l }
		refused := routed(&fast, 1, 403, "gpt-4o")
		refused.GatewayRefused = &tr
		direct := routed(&fast, 1, 500, "gpt-4o")
		direct.RouterKind, direct.RouterSlug, direct.RouterID = "", "", nil
		logs := []models.ProxyLog{
			routed(&fast, 1, 200, "gpt-4o"), routed(&fast, 1, 502, "gpt-4o"),
			old(routed(&fast, 1, 200, "gpt-4o")), // the only "fast": resolved
			routed(&fast, 2, 200, "claude-sonnet"), refused, direct,
			routed(&dupA, 1, 200, "gpt-4o"), routed(&dupB, 1, 500, "gpt-4o"),
			old(routed(&dupA, 1, 500, "gpt-4o")), // "dup" is ambiguous: left out
		}
		require.NoError(t, db.Create(&logs).Error)
		// An old router row past retention goes with the next prune.
		require.NoError(t, db.Create(&models.PerformanceRouterHour{RouterKind: "model_router", RouterID: fast.ID, LLMID: 1, Model: "gpt-4o",
			Hour: rollNow.Truncate(time.Hour).Add(-8 * 24 * time.Hour), Attempts: 9}).Error)
		r.lastPrune = time.Time{} // the prune is due again
		require.NoError(t, r.CatchUp(ctx))

		var rows []models.PerformanceRouterHour
		require.NoError(t, db.Order("router_id, llm_id").Find(&rows).Error)
		row := func(router *models.ModelRouter, llm uint, model string, attempts, errs int64) models.PerformanceRouterHour {
			return models.PerformanceRouterHour{RouterKind: "model_router", RouterID: router.ID, LLMID: llm, Model: model, Hour: h, Attempts: attempts, ProviderErrors: errs}
		}
		got := make([]models.PerformanceRouterHour, len(rows))
		for i := range rows {
			got[i] = withoutTimes(rows[i])
		}
		assert.Equal(t, []models.PerformanceRouterHour{
			row(&fast, 1, "gpt-4o", 3, 1),
			row(&fast, 2, "claude-sonnet", 1, 0),
			row(&dupA, 1, "gpt-4o", 1, 0),
			row(&dupB, 1, "gpt-4o", 1, 1),
		}, got)
		// The LLM's own row counts every attempt, routed or not.
		assert.Equal(t, int64(7), rollups(t, db)[rollupKey{1, "gpt-4o", h, false}].Attempts)
	})
}

func withoutTimes(r models.PerformanceRouterHour) models.PerformanceRouterHour {
	r.UpdatedAt = time.Time{}
	r.Hour = r.Hour.UTC()
	return r
}
