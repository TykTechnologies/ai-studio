package performance

import (
	"context"
	"math"
	"math/rand"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func testReader(db *gorm.DB, conf config.PerformanceConfig) *Reader {
	r := NewReader(db, conf)
	r.now = func() time.Time { return rollNow }
	return r
}

// rollAll rolls the chat records and proxy logs in db up.
func rollAll(t *testing.T, db *gorm.DB) {
	t.Helper()
	r := testRoller(db, config.PerformanceConfig{})
	require.NoError(t, r.CatchUp(context.Background()))
}

// bucketWidth is the width of the bucket v falls in.
func bucketWidth(v float64) float64 {
	b := models.PerformanceBucketBounds
	i := models.PerformanceBucketIndex(v)
	if i == 0 {
		return b[0]
	}
	return b[i] - b[i-1]
}

// exactPercentile is the nearest-rank percentile of sorted vs.
func exactPercentile(vs []float64, pct int) float64 {
	k := int(math.Ceil(float64(pct)/100*float64(len(vs)))) - 1
	return vs[max(k, 0)]
}

// 1,000 seeded known latencies: every percentile within one bucket width
// of the exact value.
func TestReaderPercentiles_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		rollAll(t, db) // first start: timings recorded from rollNow
		rng := rand.New(rand.NewSource(7))
		at := rollNow.Truncate(time.Hour).Add(-3 * time.Hour)
		var recs []models.LLMChatRecord
		var vs []float64
		for i := 0; i < 1000; i++ {
			v := int64(50 + rng.ExpFloat64()*800)
			vs = append(vs, float64(v))
			recs = append(recs, models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: at.Add(time.Duration(i) * time.Second),
				TotalTimeMS: int(v) + 100, Streaming: yes(), TTFTMS: i64(v)})
		}
		require.NoError(t, db.CreateInBatches(recs, 200).Error)
		rollAll(t, db)
		sort.Float64s(vs)

		r := testReader(db, config.PerformanceConfig{})
		for _, pct := range Percentiles {
			w, err := r.Window(context.Background(), rollNow.Add(-24*time.Hour), rollNow, pct)
			require.NoError(t, err)
			s, err := r.Summary(context.Background(), Filter{LLMIDs: []uint{1}}, w)
			require.NoError(t, err)
			got := s.Current.Metrics.TTFT
			require.NotNil(t, got.Value, "p%d", pct)
			assert.Equal(t, int64(1000), got.N)
			want := exactPercentile(vs, pct)
			assert.InDelta(t, want, *got.Value, bucketWidth(want), "p%d", pct)
		}
	})
}

// 150 requests: p50 and p90 are given, p95 and p99 are null with n = 150;
// PERFORMANCE_MIN_TAIL_SAMPLES moves the thresholds.
func TestReaderSampleSizeRule(t *testing.T) {
	r := NewReader(nil, config.PerformanceConfig{})
	assert.Equal(t, []int64{20, 100, 200, 1000},
		[]int64{r.MinSamples(50), r.MinSamples(90), r.MinSamples(95), r.MinSamples(99)})
	var h models.PerformanceHistogram
	for i := 0; i < 150; i++ {
		h.Observe(float64(100 + i))
	}
	for pct, shown := range map[int]bool{50: true, 90: true, 95: false, 99: false} {
		v := r.At(&h, pct)
		assert.Equal(t, int64(150), v.N)
		assert.Equal(t, shown, v.Value != nil, "p%d", pct)
	}
	low := NewReader(nil, config.PerformanceConfig{MinTailSamples: 1})
	assert.Equal(t, int64(100), low.MinSamples(99))
	assert.NotNil(t, low.At(&h, 99).Value)
	high := NewReader(nil, config.PerformanceConfig{MinTailSamples: 100})
	assert.Nil(t, high.At(&h, 50).Value, "needs 200 samples")
}

func TestPercentileInterpolation(t *testing.T) {
	assert.Zero(t, Percentile(nil, 50))
	// All samples in one bucket: the rank interpolates inside it.
	var h models.PerformanceHistogram
	for i := 0; i < 4; i++ {
		h.Observe(1024)
	}
	lo, hi := 1024.0, math.Exp2(41.0/4)
	assert.InDelta(t, lo+0.5*(hi-lo), Percentile(&h, 50), 1e-9)
	assert.InDelta(t, hi, Percentile(&h, 100), 1e-9)
	// The overflow bucket gives its lower bound.
	var o models.PerformanceHistogram
	o.Observe(1e9)
	b := models.PerformanceBucketBounds
	assert.Equal(t, b[len(b)-1], Percentile(&o, 99))
}

// A window clamps to the retention and to now, and says what it holds;
// the previous period is null without data; a range of only non-streaming
// traffic has null streaming metrics (n = 0) next to end-to-end and errors.
func TestReaderWindowAndSummary_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		ctx := context.Background()
		r := testReader(db, config.PerformanceConfig{RetentionDays: 7, MinTailSamples: 1})

		w, err := r.Window(ctx, rollNow.Add(-30*24*time.Hour), rollNow.Add(48*time.Hour), 95)
		require.NoError(t, err)
		assert.True(t, w.From.Equal(rollNow.Truncate(time.Hour).Add(-7*24*time.Hour)))
		assert.True(t, w.To.Equal(rollNow))
		assert.Equal(t, 7, w.RetentionDays)
		assert.Equal(t, config.DefaultPerformanceMinOutputTokens, w.MinOutputTokens)
		assert.Nil(t, w.TimingsRecordedFrom, "before the roller's first run")
		_, err = r.Window(ctx, rollNow, rollNow, 75)
		assert.ErrorIs(t, err, ErrBadPercentile)
		// A range in the future clamps to now.
		w, err = r.Window(ctx, rollNow.Add(24*time.Hour), rollNow.Add(48*time.Hour), 95)
		require.NoError(t, err)
		assert.True(t, w.From.Equal(rollNow) && w.To.Equal(rollNow))
		assert.Equal(t, int64(math.MaxInt64), r.MinSamples(100), "p100 is never shown")

		rollAll(t, db)
		day := rollNow.Truncate(time.Hour).Add(-2 * time.Hour)
		require.NoError(t, db.Create(&[]models.LLMChatRecord{
			{LLMID: 1, Name: "m", TimeStamp: day, TotalTimeMS: 800, Streaming: new(bool), ProviderMS: i64(700)},
			{LLMID: 1, Name: "m", TimeStamp: day, TotalTimeMS: 900, Streaming: new(bool), ProviderMS: i64(800)},
		}).Error)
		require.NoError(t, db.Create(&[]models.ProxyLog{
			{LLMID: 1, TimeStamp: day, ResponseCode: 200, RequestBody: "{}", RequestedModel: str("m")},
			{LLMID: 1, TimeStamp: day, ResponseCode: 429, RequestBody: "{}", RequestedModel: str("m")},
		}).Error)
		rollAll(t, db)

		w, err = r.Window(ctx, rollNow.Add(-6*time.Hour), rollNow, 50)
		require.NoError(t, err)
		require.NotNil(t, w.TimingsRecordedFrom)
		s, err := r.Summary(ctx, Filter{LLMIDs: []uint{1}}, w)
		require.NoError(t, err)
		c := s.Current
		assert.Equal(t, Value{}, c.Metrics.TTFT, "no streaming requests: null, n = 0")
		assert.Equal(t, Value{}, c.Metrics.OutputSpeed)
		assert.Equal(t, int64(2), c.Metrics.EndToEnd.N)
		assert.NotNil(t, c.Metrics.EndToEnd.Value)
		assert.Equal(t, int64(2), c.Requests)
		assert.Zero(t, c.StreamingRequests)
		assert.Equal(t, int64(2), c.Attempts)
		require.NotNil(t, c.ErrorRate)
		assert.Equal(t, 0.5, *c.ErrorRate)
		assert.Equal(t, 0.5, *c.RateLimitRate)
		assert.Equal(t, 0.0, *c.TimeoutRate)
		assert.Nil(t, s.Previous, "no data in the previous 6 hours")

		// With data in the previous period it is returned.
		prev := rollNow.Add(-9 * time.Hour)
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: prev, TotalTimeMS: 400}).Error)
		rollAll(t, db)
		s, err = r.Summary(ctx, Filter{LLMIDs: []uint{1}}, w)
		require.NoError(t, err)
		require.NotNil(t, s.Previous)
		assert.Equal(t, int64(1), s.Previous.Requests)
		// The window starts mid-hour (08:30): its first hour is the
		// current period's only, never also the previous one's.
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: w.From.Truncate(time.Hour), TotalTimeMS: 400}).Error)
		rollAll(t, db)
		s, err = r.Summary(ctx, Filter{LLMIDs: []uint{1}}, w)
		require.NoError(t, err)
		assert.Equal(t, int64(3), s.Current.Requests)
		require.NotNil(t, s.Previous)
		assert.Equal(t, int64(1), s.Previous.Requests)
		// A previous period cut short by retention (7 days) is null even
		// with data in it: 5 days back, before a 5-day current window.
		require.NoError(t, db.Create(&models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: rollNow.Add(-6 * 24 * time.Hour), TotalTimeMS: 400}).Error)
		rollAll(t, db)
		long, err := r.Window(ctx, rollNow.Add(-5*24*time.Hour), rollNow, 50)
		require.NoError(t, err)
		s, err = r.Summary(ctx, Filter{LLMIDs: []uint{1}}, long)
		require.NoError(t, err)
		assert.Nil(t, s.Previous)
		// A model filter, and an empty LLM list.
		other := "other"
		s, err = r.Summary(ctx, Filter{LLMIDs: []uint{1}, Model: &other}, w)
		require.NoError(t, err)
		assert.Zero(t, s.Current.Requests)
		s, err = r.Summary(ctx, Filter{LLMIDs: []uint{}}, w)
		require.NoError(t, err)
		assert.Zero(t, s.Current.Requests)
	})
}

// The series is hourly up to 2 days and daily beyond; error_rate points are
// per attempt.
func TestReaderSeries_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		ctx := context.Background()
		rollAll(t, db)
		h1, h2 := rollNow.Truncate(time.Hour).Add(-3*time.Hour), rollNow.Truncate(time.Hour).Add(-2*time.Hour)
		require.NoError(t, db.Create(&[]models.LLMChatRecord{
			{LLMID: 1, Name: "m", TimeStamp: h1, TotalTimeMS: 100, Streaming: yes(), TTFTMS: i64(50)},
			{LLMID: 1, Name: "m", TimeStamp: h1, TotalTimeMS: 100, Streaming: yes(), TTFTMS: i64(50)},
			{LLMID: 1, Name: "m", TimeStamp: h2, TotalTimeMS: 200, Streaming: yes(), TTFTMS: i64(60)},
		}).Error)
		require.NoError(t, db.Create(&[]models.ProxyLog{
			{LLMID: 1, TimeStamp: h2, ResponseCode: 500, RequestBody: "{}"},
			{LLMID: 1, TimeStamp: h2, ResponseCode: 200, RequestBody: "{}"},
		}).Error)
		rollAll(t, db)
		r := testReader(db, config.PerformanceConfig{MinTailSamples: 1})

		w, err := r.Window(ctx, rollNow.Add(-24*time.Hour), rollNow, 50)
		require.NoError(t, err)
		s, err := r.Series(ctx, Filter{LLMIDs: []uint{1}}, w, MetricTTFT)
		require.NoError(t, err)
		assert.Equal(t, "hour", s.Granularity)
		require.Len(t, s.Points, 2)
		assert.True(t, s.Points[0].Time.Equal(h1))
		assert.Equal(t, int64(2), s.Points[0].N)
		require.NotNil(t, s.Points[0].P50)
		assert.Nil(t, s.Points[1].P50, "one sample: below the p50 minimum of 2")

		w, err = r.Window(ctx, rollNow.Add(-5*24*time.Hour), rollNow, 50)
		require.NoError(t, err)
		s, err = r.Series(ctx, Filter{LLMIDs: []uint{1}}, w, MetricTTFT)
		require.NoError(t, err)
		assert.Equal(t, "day", s.Granularity)
		require.Len(t, s.Points, 1)
		assert.Equal(t, int64(3), s.Points[0].N)

		e, err := r.Series(ctx, Filter{LLMIDs: []uint{1}}, w, MetricErrorRate)
		require.NoError(t, err)
		require.Len(t, e.Points, 1)
		assert.Equal(t, 0.5, *e.Points[0].Value)
		assert.Equal(t, int64(2), e.Points[0].N)

		_, err = r.Series(ctx, Filter{}, w, "latency")
		assert.ErrorIs(t, err, ErrBadMetric)
	})
}

// The breakdown's segment averages add up to the average end-to-end (within
// 5%), with unaccounted gateway time as other_gateway; per model and per
// LLM groups list most requests first.
func TestReaderBreakdownAndGroups_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		ctx := context.Background()
		rollAll(t, db)
		at := rollNow.Truncate(time.Hour).Add(-time.Hour)
		var recs []models.LLMChatRecord
		for i := 0; i < 20; i++ {
			recs = append(recs, models.LLMChatRecord{LLMID: 1, Name: "m", TimeStamp: at, Streaming: yes(),
				TotalTimeMS: 1000 + i, ProviderMS: i64(600), OverheadAuthMS: i64(50), OverheadFiltersMS: i64(300),
				OverheadResponseMS: i64(40)})
		}
		recs = append(recs,
			models.LLMChatRecord{LLMID: 1, Name: "n", TimeStamp: at, TotalTimeMS: 100},
			models.LLMChatRecord{LLMID: 2, Name: "m", TimeStamp: at, TotalTimeMS: 100})
		// LLM 3: one 1 ms response filter evaluation in 30 requests, a
		// mean that one-decimal rounding would make 0.
		for i := 0; i < 30; i++ {
			recs = append(recs, models.LLMChatRecord{LLMID: 3, Name: "m", TimeStamp: at, Streaming: yes(),
				TotalTimeMS: 700, ProviderMS: i64(600), OverheadResponseMS: i64(0)})
		}
		recs[len(recs)-1].OverheadResponseMS = i64(1)
		require.NoError(t, db.Create(&recs).Error)
		rollAll(t, db)
		r := testReader(db, config.PerformanceConfig{MinTailSamples: 1})
		w, err := r.Window(ctx, rollNow.Add(-24*time.Hour), rollNow, 95)
		require.NoError(t, err)

		model := "m"
		b, err := r.Breakdown(ctx, Filter{LLMIDs: []uint{1}, Model: &model}, w)
		require.NoError(t, err)
		require.NotNil(t, b.AverageEndToEnd)
		var sum float64
		names := []string{}
		for _, s := range b.Segments {
			sum += *s.Average
			names = append(names, s.Segment)
		}
		assert.Equal(t, []string{SegmentAuth, SegmentFilters, SegmentProvider, SegmentResponse, SegmentOther}, names)
		assert.InDelta(t, *b.AverageEndToEnd, sum, 0.5, "segments add up to the total, to rounding")
		assert.InDelta(t, 1009.5, sum, 0.5)
		assert.NotNil(t, b.Overhead.Value)
		for _, s := range b.Segments {
			assert.Equal(t, s.Segment != SegmentProvider, s.Gateway)
		}

		// Without phase timings: no segments, no average.
		n := "n"
		b, err = r.Breakdown(ctx, Filter{LLMIDs: []uint{1}, Model: &n}, w)
		require.NoError(t, err)
		assert.Empty(t, b.Segments)
		assert.Nil(t, b.AverageEndToEnd)

		groups, err := r.ByModel(ctx, Filter{LLMIDs: []uint{1}}, w)
		require.NoError(t, err)
		require.Len(t, groups, 2)
		assert.Equal(t, "m", groups[0].Model)
		assert.Equal(t, int64(20), groups[0].Requests)

		llms, err := r.ByLLM(ctx, Filter{}, w)
		require.NoError(t, err)
		require.Len(t, llms, 3)
		assert.Equal(t, []uint{3, 1, 2}, []uint{llms[0].LLMID, llms[1].LLMID, llms[2].LLMID}, "most requests first")
		assert.Empty(t, llms[0].Model)

		// The response filter hold average (yve1.79), per LLM of a model as
		// the provider comparison reads it: LLM 1's requests with phase
		// timings each held 40 ms; LLM 2's request has no timings.
		cmp, err := r.ByLLM(ctx, Filter{Model: &model}, w)
		require.NoError(t, err)
		hold := map[uint]*float64{}
		for _, g := range cmp {
			hold[g.LLMID] = g.Metrics.ResponseFilterHoldAverage
		}
		require.Len(t, hold, 3)
		require.NotNil(t, hold[1])
		assert.InDelta(t, 40, *hold[1], 0.5)
		assert.Nil(t, hold[2], "no phase timings: null, not 0")
		require.NotNil(t, hold[3])
		assert.Positive(t, *hold[3], "any response filter time reads above 0")
		assert.InDelta(t, 1.0/30, *hold[3], 0.01)
		sum1, err := r.Summary(ctx, Filter{LLMIDs: []uint{1}, Model: &model}, w)
		require.NoError(t, err)
		assert.Equal(t, hold[1], sum1.Current.Metrics.ResponseFilterHoldAverage, "the same in every stats")
	})
}

// Partial phases (code-review yve1.34): every request has auth and a
// provider time, one has translate (a bridge), one has filters. A request
// without a phase counts 0 for it, so the segments add up to the average
// end-to-end and other_gateway is what is left.
func TestReaderBreakdownPartialPhases_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		ctx := context.Background()
		rollAll(t, db)
		at := rollNow.Truncate(time.Hour).Add(-time.Hour)
		r := testReader(db, config.PerformanceConfig{MinTailSamples: 1})
		w, err := r.Window(ctx, rollNow.Add(-24*time.Hour), rollNow, 95)
		require.NoError(t, err)

		var partial []models.LLMChatRecord
		for i := 0; i < 10; i++ {
			rec := models.LLMChatRecord{LLMID: 1, Name: "p", TimeStamp: at, TotalTimeMS: 1000, ProviderMS: i64(900), OverheadAuthMS: i64(10)}
			if i == 0 {
				rec.OverheadTranslateMS = i64(80)
			}
			if i == 1 {
				rec.OverheadFiltersMS = i64(90)
			}
			partial = append(partial, rec)
		}
		require.NoError(t, db.Create(&partial).Error)
		rollAll(t, db)
		p := "p"
		b, err := r.Breakdown(ctx, Filter{LLMIDs: []uint{1}, Model: &p}, w)
		require.NoError(t, err)
		avgs := map[string]float64{}
		var sum float64
		for _, s := range b.Segments {
			avgs[s.Segment] = *s.Average
			sum += *s.Average
		}
		assert.Equal(t, map[string]float64{SegmentAuth: 10, SegmentFilters: 9, SegmentTranslate: 8, SegmentProvider: 900, SegmentOther: 73}, avgs)
		require.NotNil(t, b.AverageEndToEnd)
		assert.InDelta(t, *b.AverageEndToEnd, sum, 0.5, "segments add up to the total, to rounding")
		assert.InDelta(t, 1000, sum, 0.5)
		for _, s := range b.Segments {
			if s.Segment == SegmentTranslate {
				assert.InDelta(t, 0.008, *s.Share, 1e-9)
			}
		}
	})
}
