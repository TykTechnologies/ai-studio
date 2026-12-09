package spendanomaly

// Performance benchmarks (TAS-63, DESIGN "Performance"). They need a
// reference Postgres (DATABASE_URL) and are not part of any CI suite; run
// them by hand and record the numbers on the bead and the PR:
//
//	DATABASE_URL=... go test -run '^$' -bench 'BenchmarkEvaluateRun_Postgres' -benchtime 1x -timeout 60m ./services/spendanomaly/
//	DATABASE_URL=... go test -run '^$' -bench 'BenchmarkBackfill_Postgres' -benchtime 1x -timeout 120m ./services/spendanomaly/
//
// SPEND_BENCH_APPS, SPEND_BENCH_SPIKES and SPEND_BENCH_RECORDS scale them
// down for a quick check.

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// benchLLMs is the number of LLMs the benchmark Apps spread over.
const benchLLMs = 20

func benchEnv(b *testing.B, name string, def int) int {
	b.Helper()
	v := os.Getenv(name)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	require.NoError(b, err, name)
	return n
}

// benchDB is a fresh migrated Postgres schema without gorm's statement
// logger (see forEachEngine).
func benchDB(b *testing.B) *gorm.DB {
	b.Helper()
	return pgtest.OpenPostgres(b, 10).Session(&gorm.Session{Logger: gormlogger.Discard})
}

// exec runs one seeding statement.
func exec(b *testing.B, db *gorm.DB, what, sql string, args ...any) {
	b.Helper()
	require.NoError(b, db.Exec(sql, args...).Error, what)
}

// seedFixtures creates the benchmark's Apps and LLMs. App g uses LLM
// g % benchLLMs + 1.
func seedFixtures(b *testing.B, db *gorm.DB, apps int) {
	exec(b, db, "apps", `INSERT INTO apps (id, name, is_active, created_at, updated_at)
		SELECT g, 'bench-app-' || g, true, now(), now() FROM generate_series(1, ?) g`, apps)
	exec(b, db, "llms", `INSERT INTO llms (id, name, vendor, created_at, updated_at)
		SELECT g, 'bench-llm-' || g, 'openai', now(), now() FROM generate_series(1, ?) g`, benchLLMs)
	exec(b, db, "sequences", `SELECT setval('apps_id_seq', ?), setval('llms_id_seq', ?)`, apps, benchLLMs)
}

// BenchmarkEvaluateRun_Postgres times one evaluator run at 10,000 Apps x 35
// days of hourly rollups (target: under 30 s). The run has no watermark, so
// it is the heaviest regular one: the last complete hour, the last complete
// day and an early signal, with the real lifecycle (Store).
//
// Each App's hourly cost is steady (about $0.60/h on average) with ±30%
// deterministic noise. The first SPEND_BENCH_SPIKES Apps (default 300, past
// the 200-contributor cap: a mass event) each add about 10% of the org's
// hourly spend in the evaluated hour, clearing the org-scaled floor (5% of
// the org's median hour, AC7), and have raw records in it and in its four
// same-hour-of-week baseline hours, for their contributors. LLM and org
// rollups are the sums of the App ones. Rollups are seeded directly; the
// roller is the backfill benchmark's subject.
func BenchmarkEvaluateRun_Postgres(b *testing.B) {
	apps := benchEnv(b, "SPEND_BENCH_APPS", 10000)
	spikes := min(benchEnv(b, "SPEND_BENCH_SPIKES", 300), apps)
	db := benchDB(b)
	ctx := context.Background()

	at := time.Now().UTC().Truncate(time.Hour).Add(EvalGrace)
	evaluated := at.Add(-time.Hour - EvalGrace)
	from := evaluated.Add(-RollupRetention)
	seeded := time.Now()
	seedFixtures(b, db, apps)
	exec(b, db, "app rollups", `INSERT INTO spend_rollup_hours
		(scope_type, scope_id, hour, currency, cost, prompt_tokens, response_tokens, requests, updated_at)
		SELECT 'app', g, h, 'USD', c, (c * 10)::bigint, (c * 5)::bigint, GREATEST((c / 100)::bigint, 1), now()
		FROM generate_series(1, ?) g,
			generate_series(?::timestamptz, ?::timestamptz, interval '1 hour') h,
			LATERAL (SELECT (1000 + (g % 50) * 200)
				* (0.7 + 0.6 * (((g::bigint * 7919 + extract(epoch FROM h)::bigint / 3600 * 104729) % 1000) / 1000.0))
				+ (CASE WHEN g <= ? AND h = ? THEN ? ELSE 0 END) AS c) v`,
		apps, from, at.Truncate(time.Hour), spikes, evaluated, apps*600)
	exec(b, db, "llm rollups", `INSERT INTO spend_rollup_hours
		(scope_type, scope_id, hour, currency, cost, prompt_tokens, response_tokens, requests, updated_at)
		SELECT 'llm', llm, hour, currency, SUM(cost), SUM(prompt_tokens), SUM(response_tokens), SUM(requests), now()
		FROM (SELECT scope_id % ? + 1 AS llm, * FROM spend_rollup_hours WHERE scope_type = 'app') a
		GROUP BY llm, hour, currency`, benchLLMs)
	exec(b, db, "org rollups", `INSERT INTO spend_rollup_hours
		(scope_type, scope_id, hour, currency, cost, prompt_tokens, response_tokens, requests, updated_at)
		SELECT 'org', 0, hour, currency, SUM(cost), SUM(prompt_tokens), SUM(response_tokens), SUM(requests), now()
		FROM spend_rollup_hours WHERE scope_type = 'app' GROUP BY hour, currency`)
	exec(b, db, "raw records", `INSERT INTO llm_chat_records
		(created_at, updated_at, time_stamp, name, vendor, app_id, llm_id, user_id, prompt_tokens, response_tokens,
		 total_tokens, cost, currency, interaction_type, choices)
		SELECT now(), now(), w + (i * interval '1 minute'), CASE WHEN w = ? AND i % 2 = 0 THEN 'bench-premium' ELSE 'bench-model' END,
			'openai', g, g % ? + 1, 0, 1000, 500, 1500, CASE WHEN w = ? THEN 6000 ELSE 1000 END, 'USD', ?, 1
		FROM generate_series(1, ?) g,
			unnest(ARRAY[?::timestamptz, ?::timestamptz, ?::timestamptz, ?::timestamptz, ?::timestamptz]) w,
			generate_series(1, 10) i`,
		evaluated, benchLLMs, evaluated, models.ProxyInteraction, spikes,
		evaluated, evaluated.Add(-7*day), evaluated.Add(-14*day), evaluated.Add(-21*day), evaluated.Add(-28*day))
	exec(b, db, "analyze", "ANALYZE")
	var rollups int64
	require.NoError(b, db.Model(&models.SpendRollupHour{}).Count(&rollups).Error)
	b.Logf("seeded %d Apps, %d spiking, %d rollup rows in %s", apps, spikes, rollups, time.Since(seeded).Round(time.Second))

	e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: NewStore(db)})
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		for _, table := range []string{"spend_anomaly_outbox", "spend_anomalies", "spend_anomaly_exclusions", "spend_anomaly_state"} {
			require.NoError(b, db.Exec("DELETE FROM "+table).Error)
		}
		b.StartTimer()
		start := time.Now()
		res, err := e.RunAt(ctx, at)
		require.NoError(b, err)
		var candidates, skipped int
		for _, r := range res {
			candidates += len(r.Candidates)
			skipped += r.ContributorsSkipped
			b.Logf("%s %s: evaluated %d, candidates %d, contributors skipped %d", r.Kind, r.Window.Start.Format(time.RFC3339),
				r.Evaluated, len(r.Candidates), r.ContributorsSkipped)
		}
		b.Logf("run: %s", time.Since(start).Round(time.Millisecond))
		require.GreaterOrEqual(b, candidates, spikes, "every spiking App is a candidate")
		b.ReportMetric(float64(candidates), "candidates/op")
		b.ReportMetric(float64(skipped), "skipped/op")
	}
}

// BenchmarkBackfill_Postgres times the roller's full 35-day backfill
// (CatchUp on a fresh state) over SPEND_BENCH_RECORDS raw records (default
// 50 million) spread evenly over the 35 days, from 10,000 Apps
// (SPEND_BENCH_APPS) on benchLLMs LLMs. Seeding takes long and needs disk
// (about 15 GB at 50 million).
func BenchmarkBackfill_Postgres(b *testing.B) {
	records := benchEnv(b, "SPEND_BENCH_RECORDS", 50_000_000)
	apps := benchEnv(b, "SPEND_BENCH_APPS", 10000)
	db := benchDB(b)
	ctx := context.Background()

	now := time.Now().UTC()
	span := RollupRetention - time.Hour
	seeded := time.Now()
	seedFixtures(b, db, apps)
	exec(b, db, fmt.Sprintf("%d raw records", records), `INSERT INTO llm_chat_records
		(created_at, updated_at, time_stamp, name, vendor, app_id, llm_id, user_id, prompt_tokens, response_tokens,
		 total_tokens, cost, currency, interaction_type, choices)
		SELECT t, t, t, 'bench-model', 'openai', i % ? + 1, (i % ?) % ? + 1, 0, 1000, 500, 1500, 1000 + i % 500, 'USD', ?, 1
		FROM generate_series(1, ?::bigint) i,
			LATERAL (SELECT ?::timestamptz + i * ?::bigint * interval '1 microsecond' AS t) v`,
		apps, apps, benchLLMs, models.ProxyInteraction, records, now.Add(-span), span.Microseconds()/int64(records))
	exec(b, db, "analyze", "ANALYZE")
	b.Logf("seeded %d records from %d Apps in %s", records, apps, time.Since(seeded).Round(time.Second))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		b.StopTimer()
		require.NoError(b, db.Exec("DELETE FROM spend_rollup_hours").Error)
		require.NoError(b, db.Exec("DELETE FROM spend_anomaly_state").Error)
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		b.StartTimer()
		start := time.Now()
		require.NoError(b, r.CatchUp(ctx))
		b.Logf("backfill of %d records: %s", records, time.Since(start).Round(time.Millisecond))
		b.StopTimer()
		var st models.SpendAnomalyState
		require.NoError(b, db.First(&st, models.SpendAnomalyStateID).Error)
		require.NotNil(b, st.BackfillDoneAt, "the backfill finished")
		var total float64
		require.NoError(b, db.Model(&models.SpendRollupHour{}).Where("scope_type = ?", models.SpendScopeOrg).
			Select("COALESCE(SUM(requests), 0)").Scan(&total).Error)
		require.Equal(b, float64(records), total, "every record is rolled up once")
		b.StartTimer()
	}
}
