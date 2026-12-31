package performance

import (
	"bufio"
	"context"
	"encoding/json"
	"math/rand"
	"os"
	"reflect"
	"strconv"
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

// realMetrics are metrics texts of rollup rows from a 10M-record test
// install (LP12), as the roller wrote them.
func realMetrics(t testing.TB) [][]byte {
	t.Helper()
	f, err := os.Open("testdata/rollup_metrics.txt")
	require.NoError(t, err)
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		out = append(out, append([]byte(nil), sc.Bytes()...))
	}
	require.NoError(t, sc.Err())
	require.NotEmpty(t, out)
	return out
}

// oldMerge is the reader's histogram merge before yve1.72, kept as the
// reference: map buckets, every key kept (out of range or zero).
func oldMerge(dst **models.PerformanceHistogram, src *models.PerformanceHistogram) {
	if src == nil || src.N == 0 {
		return
	}
	if *dst == nil {
		*dst = &models.PerformanceHistogram{Buckets: map[int]int64{}}
	}
	d := *dst
	d.N += src.N
	d.Sum += src.Sum
	for i, c := range src.Buckets {
		d.Buckets[i] += c
	}
}

// referenceAdd is what the reader did before yve1.72: gorm's JSON
// serializer (json.Unmarshal of non-empty text), then oldMerge of every
// histogram into m.
func referenceAdd(m *models.PerformanceMetrics, text []byte, apply bool) error {
	if len(text) == 0 {
		return nil
	}
	var row models.PerformanceMetrics
	if err := json.Unmarshal(text, &row); err != nil {
		return err
	}
	if apply {
		dst, src := metricFields(m), metricFields(&row)
		for i := range dst {
			oldMerge(dst[i], *src[i])
		}
	}
	return nil
}

// histView is what readers can see of a histogram: whether it is there,
// its count and sum, its average and its percentiles.
type histView struct {
	Present bool
	N       int64
	Sum     string
	Average string
	P       [4]string
}

// fmtFloat prints a float so that NaN equals NaN.
func fmtFloat(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

func viewOf(h *models.PerformanceHistogram) histView {
	if h == nil {
		return histView{}
	}
	v := histView{Present: true, N: h.N, Sum: fmtFloat(h.Sum)}
	if a := Average(h); a != nil {
		v.Average = fmtFloat(*a)
	}
	for i, pct := range Percentiles {
		v.P[i] = fmtFloat(Percentile(h, pct))
	}
	return v
}

// viewsOf is m's histograms as readers see them.
func viewsOf(m *models.PerformanceMetrics) [metricCount]histView {
	var out [metricCount]histView
	for i, f := range metricFields(m) {
		out[i] = viewOf(*f)
	}
	return out
}

// The writer's output takes the fast path: json.Marshal of random metrics
// parses, and gives what json.Unmarshal gives.
func TestDecodeWriterShape(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	var d decoder
	for i := 0; i < 2000; i++ {
		var m models.PerformanceMetrics
		for _, f := range metricFields(&m) {
			if rng.Intn(3) == 0 {
				continue
			}
			h := &models.PerformanceHistogram{}
			for k := rng.Intn(50) + 1; k > 0; k-- {
				h.Observe(rng.ExpFloat64() * float64(rng.Intn(100000)+1))
			}
			*f = h
		}
		text, err := json.Marshal(m)
		require.NoError(t, err)
		require.True(t, d.parseMetrics(text), "the writer's output must parse: %s", text)
		var got metricsAcc
		var want models.PerformanceMetrics
		require.NoError(t, d.add(&got, text, true))
		require.NoError(t, referenceAdd(&want, text, true))
		gm := got.metrics()
		require.Equal(t, want, gm, "the writer makes no zero or out-of-range buckets")
	}
	for _, text := range realMetrics(t) {
		assert.True(t, d.parseMetrics(text), "a stored row must parse: %s", text)
	}
}

// metricNames and metricFields follow models.PerformanceMetrics: every
// field, in order, with its JSON name. A field added, renamed or moved
// there fails here, rather than sending every stored row to the slow path.
func TestDecodeMetricsMatchModel(t *testing.T) {
	typ := reflect.TypeOf(models.PerformanceMetrics{})
	require.Equal(t, metricCount, typ.NumField())
	var m models.PerformanceMetrics
	for i, f := range metricFields(&m) {
		field := typ.Field(i)
		assert.Equal(t, metricNames[i], strings.Split(field.Tag.Get("json"), ",")[0], field.Name)
		*f = &models.PerformanceHistogram{N: int64(i + 1)}
		assert.Equal(t, int64(i+1), reflect.ValueOf(m).Field(i).Interface().(*models.PerformanceHistogram).N, field.Name)
	}
	// The reader's named indexes point at their metrics.
	for i, name := range map[int]string{metricEndToEnd: "e2e", metricTTFT: "ttft", metricFirstAnswer: "first_answer",
		metricProviderTTFT: "provider_ttft", metricOutputSpeed: "output_speed", metricProvider: "provider", metricOverhead: "overhead",
		metricOverheadResponse: "overhead_response"} {
		assert.Equal(t, name, metricNames[i])
	}
	// With every metric set, the writer's output still takes the fast path.
	text, err := json.Marshal(m)
	require.NoError(t, err)
	var d decoder
	assert.True(t, d.parseMetrics(text), "%s", text)
}

// Texts the fast path must leave to json.Unmarshal, with the same result
// or the same failure.
func TestDecodeFallback(t *testing.T) {
	for _, text := range []string{
		`null`, `{}`, ` {}`, `{"e2e":null}`, `{"e2e":{"n":1,"sum":2}}x`,
		`{"e2e": {"n":1,"sum":2}}`, `{"E2E":{"n":1,"sum":2}}`, `{"ttft":{"n":1,"sum":2},"e2e":{"n":2,"sum":3}}`,
		`{"e2e":{"n":1,"sum":2},"e2e":{"n":2,"sum":3}}`, `{"e2e":{"sum":2,"n":1}}`, `{"e2e":{"n":1.0,"sum":2}}`,
		`{"e2e":{"n":-1,"sum":2,"b":{"3":1}}}`, `{"e2e":{"n":1,"sum":-2.5e3}}`, `{"e2e":{"n":1,"sum":1e400}}`,
		`{"e2e":{"n":1,"sum":2,"b":{"5":1,"5":2}}}`, `{"e2e":{"n":1,"sum":2,"b":{"05":1}}}`, `{"e2e":{"n":1,"sum":2,"b":{"-1":1,"900":2}}}`,
		`{"e2e":{"n":0,"sum":2,"b":{"3":1}}}`, `{"e2e":{"n":1,"sum":2,"b":{}}}`, `{"x":1}`, `{"e2e":{"n":1,"sum":2,"extra":1}}`,
		`{"e\u0032e":{"n":1,"sum":2}}`, `{"e2e":{"n":99999999999999999999,"sum":2}}`, `[]`, `"text"`, `{`,
		`{"e2e":{"n":3,"sum":9,"b":{"-1":1,"3":2,"90":1,"900":4,"5":-1,"7":0}}}`,
	} {
		var d decoder
		var got metricsAcc
		var want models.PerformanceMetrics
		gotErr := d.add(&got, []byte(text), true)
		wantErr := referenceAdd(&want, []byte(text), true)
		assert.Equal(t, wantErr != nil, gotErr != nil, "%s: error %v, want %v", text, gotErr, wantErr)
		gm := got.metrics()
		assert.Equal(t, viewsOf(&want), viewsOf(&gm), text)
	}
}

// A histogram without samples is left out with its buckets, also when the
// next row has samples for the same metric.
func TestDecodeEmptyHistogramThenSamples(t *testing.T) {
	rows := [][]byte{[]byte(`{"e2e":{"n":0,"sum":0,"b":{"3":1}}}`), []byte(`{"e2e":{"n":1,"sum":1,"b":{"5":1}}}`)}
	var d decoder
	var got metricsAcc
	var want models.PerformanceMetrics
	for _, text := range rows {
		require.True(t, d.parseMetrics(text))
		require.NoError(t, d.add(&got, text, true))
		require.NoError(t, referenceAdd(&want, text, true))
	}
	gm := got.metrics()
	assert.Equal(t, map[int]int64{5: 1}, gm.EndToEnd.Buckets)
	assert.Equal(t, viewsOf(&want), viewsOf(&gm))
}

// FuzzDecode: for any text, the decoder gives what json.Unmarshal and the
// merge give, or fails where they fail, over two rows into one
// accumulator, applied or only checked.
func FuzzDecode(f *testing.F) {
	for _, text := range realMetrics(f) {
		f.Add(text, []byte(`{"e2e":{"n":3,"sum":7.5,"b":{"1":2,"10":1}}}`), true)
	}
	f.Add([]byte(`{}`), []byte(`null`), false)
	f.Add([]byte(`{"e2e":{"n":1,"sum":2,"b":{"5":1,"5":2}}}`), []byte(``), true)
	f.Add([]byte(`{"ttft":{"n":1,"sum":1e3}}`), []byte(`{"ttft":{"n":1,"sum":1E+3,"b":{"0":1}}}`), true)
	f.Add([]byte(`{"e2e":{"n":0,"sum":0,"b":{"3":1}}}`), []byte(`{"e2e":{"n":1,"sum":1,"b":{"5":1}}}`), true)
	f.Add([]byte(`{"e2e":{"n":3,"sum":9,"b":{"-1":1,"3":2,"90":1,"900":4,"5":-1}}}`), []byte(`{"e2e":{"n":1,"sum":1,"b":{"89":1}}}`), true)
	f.Fuzz(func(t *testing.T, a, b []byte, apply bool) {
		var d decoder
		var got metricsAcc
		var want models.PerformanceMetrics
		for _, text := range [][]byte{a, b} {
			gotErr := d.add(&got, text, apply)
			wantErr := referenceAdd(&want, text, apply)
			if (gotErr != nil) != (wantErr != nil) {
				t.Fatalf("%q: error %v, want %v", text, gotErr, wantErr)
			}
		}
		g := got.metrics()
		if gv, wv := viewsOf(&g), viewsOf(&want); gv != wv {
			t.Fatalf("%q + %q:\n got %+v\nwant %+v", a, b, gv, wv)
		}
	})
}

// referenceAgg is the reader's merge before yve1.72: gorm's Find with the
// JSON serializer into models.PerformanceRollupHour, then every row added
// with oldMerge into M (no finish).
func referenceAgg(t *testing.T, db *gorm.DB, f Filter, from, to time.Time, key func(*models.PerformanceRollupHour) groupKey) map[groupKey]*agg {
	t.Helper()
	var rows []models.PerformanceRollupHour
	q := db.Where("hour >= ? AND hour < ?", from.Truncate(time.Hour), to)
	if f.LLMIDs != nil {
		q = q.Where("llm_id IN ?", f.LLMIDs)
	}
	if f.Model != nil {
		q = q.Where("model = ?", *f.Model)
	}
	require.NoError(t, q.Find(&rows).Error)
	out := map[groupKey]*agg{}
	for i := range rows {
		row := &rows[i]
		k := key(row)
		a := out[k]
		if a == nil {
			a = &agg{}
			out[k] = a
		}
		a.Requests += row.Requests
		if row.Streaming {
			a.StreamingRequests += row.Requests
		}
		a.Attempts += row.Attempts
		a.ProviderErrors += row.ProviderErrors
		a.RateLimited += row.RateLimited
		a.Timeouts += row.Timeouts
		if row.BucketVersion == models.PerformanceBucketVersion {
			dst, src := metricFields(&a.M), metricFields(&row.Metrics)
			for j := range dst {
				oldMerge(dst[j], *src[j])
			}
		}
	}
	return out
}

// The reader gives the same results as decoding every row and merging it,
// on random rollup rows (several LLMs, models, both streaming flags, rows of
// another bucket version, rows without metrics).
func TestReaderMatchesDecodedRows_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		migrateAnalytics(t, db)
		rng := rand.New(rand.NewSource(3))
		start := rollNow.Truncate(time.Hour).Add(-72 * time.Hour)
		var rows []models.PerformanceRollupHour
		for llm := uint(1); llm <= 3; llm++ {
			for _, model := range []string{"m-a", "m-b"} {
				for h := 0; h < 72; h += 1 + rng.Intn(3) {
					for _, streaming := range []bool{false, true} {
						row := models.PerformanceRollupHour{LLMID: llm, Model: model, Hour: start.Add(time.Duration(h) * time.Hour),
							Streaming: streaming, BucketVersion: models.PerformanceBucketVersion,
							Requests: int64(rng.Intn(500)), Attempts: int64(rng.Intn(500)), ProviderErrors: int64(rng.Intn(20)),
							RateLimited: int64(rng.Intn(5)), Timeouts: int64(rng.Intn(5)), UpdatedAt: rollNow}
						if rng.Intn(10) == 0 {
							row.BucketVersion = models.PerformanceBucketVersion + 1
						}
						if rng.Intn(8) != 0 {
							for _, f := range metricFields(&row.Metrics) {
								if rng.Intn(3) == 0 {
									continue
								}
								hist := &models.PerformanceHistogram{}
								for k := rng.Intn(40) + 1; k > 0; k-- {
									hist.Observe(rng.ExpFloat64() * float64(rng.Intn(5000)+1))
								}
								*f = hist
							}
						}
						if rng.Intn(12) == 0 {
							// Not the writer's: buckets out of range,
							// negative and zero counts (the fallback).
							row.Metrics.EndToEnd = &models.PerformanceHistogram{N: 4, Sum: 900,
								Buckets: map[int]int64{-1: 1, 3: 2, models.PerformanceBucketCount: 1, 900: 3, 40: -1, 41: 0, 50: 2}}
						}
						rows = append(rows, row)
					}
				}
			}
		}
		require.NoError(t, db.CreateInBatches(rows, 200).Error)
		// The reader and referenceAgg both read without ORDER BY, and a sum of
		// floats depends in its last digits on the order of the rows. With the
		// table's statistics in place both queries get the same plan and so the
		// same order; otherwise autovacuum can add them between the two.
		if e == pgtest.Postgres {
			require.NoError(t, db.Exec("ANALYZE performance_rollup_hours").Error)
		}

		r := testReader(db, config.PerformanceConfig{})
		ctx := context.Background()
		model := "m-b"
		w := Window{From: start, To: rollNow, Percentile: 95, MinSamples: r.MinSamples(95)}
		all := func(*models.PerformanceRollupHour) groupKey { return groupKey{} }
		for _, f := range []Filter{{}, {LLMIDs: []uint{2}}, {LLMIDs: []uint{1, 3}, Model: &model}} {
			got, err := r.aggregate(ctx, f, w.From, w.To)
			require.NoError(t, err)
			want := referenceAgg(t, db, f, w.From, w.To, all)[groupKey{}]
			require.NotNil(t, want)
			for _, pct := range Percentiles {
				assert.Equal(t, r.stats(want, pct), r.stats(got, pct))
			}
			assert.Equal(t, viewsOf(&want.M), viewsOf(&got.M))
		}

		groups, err := r.ByModel(ctx, Filter{}, w)
		require.NoError(t, err)
		ref := referenceAgg(t, db, Filter{}, w.From, w.To, func(row *models.PerformanceRollupHour) groupKey { return groupKey{row.LLMID, row.Model} })
		require.Len(t, groups, len(ref))
		for _, g := range groups {
			a := ref[groupKey{g.LLMID, g.Model}]
			require.NotNil(t, a)
			assert.Equal(t, r.stats(a, 95), g.Stats, "LLM %d %s", g.LLMID, g.Model)
		}

		series, err := r.Series(ctx, Filter{LLMIDs: []uint{1}}, w, MetricEndToEnd)
		require.NoError(t, err)
		byDay := referenceAgg(t, db, Filter{LLMIDs: []uint{1}}, w.From, w.To, func(row *models.PerformanceRollupHour) groupKey {
			return groupKey{model: row.Hour.UTC().Truncate(24 * time.Hour).String()}
		})
		var want int
		for _, a := range byDay {
			if a.M.EndToEnd != nil {
				want++
			}
		}
		require.Len(t, series.Points, want)
		for _, p := range series.Points {
			a := byDay[groupKey{model: p.Time.String()}]
			require.NotNil(t, a)
			assert.Equal(t, a.M.EndToEnd.N, p.N)
			assert.Equal(t, r.At(a.M.EndToEnd, 95).Value, p.Value)
		}

		// The error-rate series reads the counts only.
		rates, err := r.Series(ctx, Filter{LLMIDs: []uint{1}}, w, MetricErrorRate)
		require.NoError(t, err)
		want = 0
		for _, a := range byDay {
			if a.Attempts != 0 {
				want++
			}
		}
		require.Len(t, rates.Points, want)
		for _, p := range rates.Points {
			a := byDay[groupKey{model: p.Time.String()}]
			require.NotNil(t, a)
			assert.Equal(t, a.Attempts, p.N)
			assert.Equal(t, Rate(a.ProviderErrors, a.Attempts), p.Value)
		}
	})
}

// BenchmarkDecode compares the decoder with json.Unmarshal and the merge
// on stored rows.
func BenchmarkDecode(b *testing.B) {
	texts := realMetrics(b)
	b.Run("decoder", func(b *testing.B) {
		var d decoder
		var acc metricsAcc
		for i := 0; i < b.N; i++ {
			if err := d.add(&acc, texts[i%len(texts)], true); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("json.Unmarshal", func(b *testing.B) {
		var m models.PerformanceMetrics
		for i := 0; i < b.N; i++ {
			if err := referenceAdd(&m, texts[i%len(texts)], true); err != nil {
				b.Fatal(err)
			}
		}
	})
}
