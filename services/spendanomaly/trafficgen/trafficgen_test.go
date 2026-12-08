package trafficgen

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var testStart = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC) // a Monday

func gen28(t *testing.T, name string) *Dataset {
	t.Helper()
	ds, err := Generate(name, Options{Seed: 1, Start: testStart})
	require.NoError(t, err)
	return ds
}

// hourKey is one App's spend in one currency in one hour.
type hourKey struct {
	app, currency string
	hour          time.Time
}

type hourAgg struct {
	cost     float64 // dollars
	requests int
	tokens   int
}

func hourly(ds *Dataset) map[hourKey]hourAgg {
	m := map[hourKey]hourAgg{}
	for _, r := range ds.Records {
		k := hourKey{r.App, r.Currency, r.Time.Truncate(time.Hour)}
		a := m[k]
		a.cost += r.Cost / costUnit
		a.requests++
		a.tokens += r.PromptTokens + r.ResponseTokens
		m[k] = a
	}
	return m
}

// baseline is the median of the same hour of week in the previous 4
// weeks: the detector's hourly expected value.
func baseline(m map[hourKey]hourAgg, app, cur string, h time.Time, f func(hourAgg) float64) float64 {
	var v []float64
	for w := 1; w <= 4; w++ {
		v = append(v, f(m[hourKey{app, cur, h.Add(-time.Duration(w) * 7 * 24 * time.Hour)}]))
	}
	// median of 4
	for i := range v {
		for j := i + 1; j < len(v); j++ {
			if v[j] < v[i] {
				v[i], v[j] = v[j], v[i]
			}
		}
	}
	return (v[1] + v[2]) / 2
}

func dollars(a hourAgg) float64  { return a.cost }
func requests(a hourAgg) float64 { return float64(a.requests) }

// meanHistory is the App's mean hourly cost over the history days.
func meanHistory(ds *Dataset, app, cur string) float64 {
	var sum float64
	end := ds.EventStart
	if end.Sub(ds.Start) < DefaultDays*24*time.Hour { // no_noise has its event inside history
		end = ds.Start.Add(DefaultDays * 24 * time.Hour)
	}
	for _, r := range ds.Records {
		if r.App == app && r.Currency == cur && r.Time.Before(end) {
			sum += r.Cost / costUnit
		}
	}
	return sum / end.Sub(ds.Start).Hours()
}

func TestGenerateIsDeterministic(t *testing.T) {
	for _, sc := range Scenarios() {
		t.Run(sc.Name, func(t *testing.T) {
			a, err := Generate(sc.Name, Options{Seed: 7, Days: 14, Start: testStart, OwnerUserID: 3})
			require.NoError(t, err)
			b, err := Generate(sc.Name, Options{Seed: 7, Days: 14, Start: testStart.Add(5 * time.Hour), OwnerUserID: 3})
			require.NoError(t, err)
			assert.Equal(t, a, b, "same seed and day give the same dataset")
			require.NotEmpty(t, a.Records)
			require.NotEmpty(t, a.EvaluateAt)

			c, err := Generate(sc.Name, Options{Seed: 8, Days: 14, Start: testStart, OwnerUserID: 3})
			require.NoError(t, err)
			assert.NotEqual(t, a.Records, c.Records, "another seed gives other records")
			assert.NotEqual(t, a.Fixtures.Apps, c.Fixtures.Apps, "another seed gives other sim Apps")
		})
	}
}

func TestGenerateRejectsBadOptions(t *testing.T) {
	_, err := Generate("nope", Options{Start: testStart})
	assert.ErrorContains(t, err, "unknown scenario")
	_, err = Generate("spike", Options{})
	assert.ErrorContains(t, err, "start is required")
	_, err = Generate("spike", Options{Start: testStart, Days: -1})
	assert.ErrorContains(t, err, "days must be")
}

// Records never cross their hour, sit in [start, event end] and are sorted.
func TestRecordsAreOrderedAndBounded(t *testing.T) {
	for _, sc := range Scenarios() {
		ds := gen28(t, sc.Name)
		end := ds.EventEnd
		if end.Before(ds.Start.Add(DefaultDays * 24 * time.Hour)) {
			end = ds.Start.Add(DefaultDays * 24 * time.Hour)
		}
		for i, r := range ds.Records {
			require.False(t, r.Time.Before(ds.Start), sc.Name)
			require.True(t, r.Time.Before(end), "%s: record at %s after the event end %s", sc.Name, r.Time, end)
			if i > 0 {
				require.False(t, r.Time.Before(ds.Records[i-1].Time), sc.Name)
			}
		}
		for _, at := range ds.EvaluateAt {
			require.False(t, at.Before(ds.EventStart), sc.Name)
		}
	}
}

func TestSteadyShape(t *testing.T) {
	ds := gen28(t, "steady")
	app := ds.Fixtures.Apps[0]
	assert.InDelta(t, 5.0, meanHistory(ds, app, "USD"), 0.25, "about $5/h")
	m := hourly(ds)
	for h := ds.EventStart; h.Before(ds.EventEnd); h = h.Add(time.Hour) {
		ratio := m[hourKey{app, "USD", h}].cost / baseline(m, app, "USD", h, dollars)
		assert.InDelta(t, 1.0, ratio, 0.25, "event day hour %s stays near its baseline", h)
	}
}

func TestSpikeShape(t *testing.T) {
	ds := gen28(t, "spike")
	app := ds.Fixtures.Apps[0]
	assert.InDelta(t, 5.0, meanHistory(ds, app, "USD"), 0.25, "about $5/h for 28 days")
	spike := testStart.Add(28*24*time.Hour + 12*time.Hour)
	assert.Equal(t, []time.Time{spike.Add(time.Hour + Grace)}, ds.EvaluateAt)
	m := hourly(ds)
	ratio := m[hourKey{app, "USD", spike}].cost / baseline(m, app, "USD", spike, dollars)
	assert.InDelta(t, 4.0, ratio, 0.8, "4x for one hour")
	before := spike.Add(-time.Hour)
	assert.InDelta(t, 1.0, m[hourKey{app, "USD", before}].cost/baseline(m, app, "USD", before, dollars), 0.25)
	assert.Equal(t, spike.Add(time.Hour), ds.EventEnd, "nothing after the spike hour")
}

func TestModelSwitchShape(t *testing.T) {
	ds := gen28(t, "model_switch")
	app := ds.Fixtures.Apps[0]
	m := hourly(ds)
	for h := ds.EventStart; h.Before(ds.EventEnd); h = h.Add(time.Hour) {
		a := m[hourKey{app, "USD", h}]
		assert.Equal(t, baseline(m, app, "USD", h, requests), float64(a.requests), "same request count at %s", h)
		assert.InDelta(t, 10, a.cost/baseline(m, app, "USD", h, dollars), 2.5, "about 10x the cost at %s", h)
	}
	for _, r := range ds.Records {
		if !r.Time.Before(ds.EventStart) {
			assert.Equal(t, "sim-premium", r.Model)
		} else {
			assert.Equal(t, "sim-standard", r.Model)
		}
	}
	assert.Len(t, ds.EvaluateAt, 6)
}

func TestLoopShape(t *testing.T) {
	ds := gen28(t, "loop")
	app := ds.Fixtures.Apps[0]
	m := hourly(ds)
	for h := ds.EventStart; h.Before(ds.EventEnd); h = h.Add(time.Hour) {
		a := m[hourKey{app, "USD", h}]
		assert.InDelta(t, 8, float64(a.requests)/baseline(m, app, "USD", h, requests), 0.8, "8x requests at %s", h)
		// The request size is unchanged (within the hourly noise).
		perReq := float64(a.tokens) / float64(a.requests)
		assert.InDelta(t, 18334, perReq, 18334*0.11)
	}
}

func TestIdleShape(t *testing.T) {
	ds := gen28(t, "idle")
	busy, idle := ds.Fixtures.Apps[0], ds.Fixtures.Apps[1]
	var idleRecs []Record
	for _, r := range ds.Records {
		if r.App == idle {
			idleRecs = append(idleRecs, r)
		}
	}
	require.NotEmpty(t, idleRecs)
	assert.Equal(t, testStart.Add(time.Hour), idleRecs[0].Time, "first seen on day one")
	wake := testStart.Add(28*24*time.Hour + 12*time.Hour)
	for _, r := range idleRecs[1:] {
		assert.Equal(t, wake, r.Time.Truncate(time.Hour), "idle until the event hour")
	}
	m := hourly(ds)
	assert.Equal(t, 0.0, baseline(m, idle, "USD", wake, dollars), "expected 0")
	assert.Greater(t, m[hourKey{idle, "USD", wake}].cost, 2.0, "at least 2x the $1 hourly floor")
	assert.InDelta(t, 5.0, meanHistory(ds, busy, "USD"), 0.25)
}

func TestFlappingShape(t *testing.T) {
	ds := gen28(t, "flapping")
	app := ds.Fixtures.Apps[0]
	m := hourly(ds)
	require.Len(t, ds.EvaluateAt, 8)
	for i := 0; i < 8; i++ {
		h := ds.EventStart.Add(time.Duration(i) * time.Hour)
		want := 1.0
		if i%2 == 0 {
			want = 4
		}
		assert.InDelta(t, want, float64(m[hourKey{app, "USD", h}].requests)/baseline(m, app, "USD", h, requests), 0.4, "hour %d", i)
	}
}

func TestMultiCurrencyShape(t *testing.T) {
	ds := gen28(t, "multi_currency")
	app := ds.Fixtures.Apps[0]
	require.Len(t, ds.Fixtures.Apps, 1, "one App spends in both currencies")
	m := hourly(ds)
	spike := ds.EventStart
	assert.InDelta(t, 4, m[hourKey{app, "EUR", spike}].cost/baseline(m, app, "EUR", spike, dollars), 0.8)
	assert.InDelta(t, 1, m[hourKey{app, "USD", spike}].cost/baseline(m, app, "USD", spike, dollars), 0.25)
	assert.InDelta(t, 5.0, meanHistory(ds, app, "EUR"), 0.25)
	assert.InDelta(t, 5.0, meanHistory(ds, app, "USD"), 0.25)
}

func TestNewAppShape(t *testing.T) {
	ds := gen28(t, "new_app")
	fresh := ds.Fixtures.Apps[1]
	first := testStart.Add(28*24*time.Hour + 9*time.Hour)
	var total float64
	for _, r := range ds.Records {
		if r.App == fresh {
			assert.False(t, r.Time.Before(first), "the new App is first seen at event+9h")
			total += r.Cost / costUnit
		}
	}
	assert.InDelta(t, 9.0, total, 0.1, "$3/h for 3 hours: over the $5 daily floor")
	assert.Equal(t, first, ds.EventStart)
}

func TestTinyOrgShape(t *testing.T) {
	ds := gen28(t, "tiny_org")
	app := ds.Fixtures.Apps[0]
	assert.InDelta(t, 0.20, meanHistory(ds, app, "USD"), 0.01, "$0.20/h")
	m := hourly(ds)
	assert.InDelta(t, 1.50, m[hourKey{app, "USD", ds.EventStart}].cost, 0.08, "$1.50 in the event hour")
}

func TestLargeOrgShape(t *testing.T) {
	ds := gen28(t, "large_org")
	require.Len(t, ds.Fixtures.Apps, 40)
	var hist float64
	for _, r := range ds.Records {
		if r.Time.Before(testStart.Add(28 * 24 * time.Hour)) {
			hist += r.Cost / costUnit
		}
	}
	assert.InDelta(t, 48000, hist/28, 3000, "about $48k a day")
	m := hourly(ds)
	h := ds.EventStart
	excess := func(app string) float64 {
		return m[hourKey{app, "USD", h}].cost - baseline(m, app, "USD", h, dollars)
	}
	// The scaled hourly floor is about 5% of the org's ~$2000/h.
	assert.Less(t, excess(ds.Fixtures.Apps[0]), 100.0, "app-01 stays under the floor")
	assert.Greater(t, excess(ds.Fixtures.Apps[1]), 150.0, "app-02 clears it")
	assert.InDelta(t, 0, excess(ds.Fixtures.Apps[2]), 30, "the rest are steady")
}

func TestEarlySignalShape(t *testing.T) {
	ds := gen28(t, "early_signal")
	app := ds.Fixtures.Apps[0]
	m := hourly(ds)
	require.Equal(t, []time.Time{ds.EventEnd}, ds.EvaluateAt)
	assert.Equal(t, 8*time.Hour, ds.EventEnd.Sub(ds.EventStart), "a partial day")
	for h := ds.EventStart; h.Before(ds.EventEnd); h = h.Add(time.Hour) {
		assert.InDelta(t, 5, float64(m[hourKey{app, "USD", h}].requests)/baseline(m, app, "USD", h, requests), 0.6)
	}
}

func TestLargeRequestShape(t *testing.T) {
	ds := gen28(t, "large_request")
	var big []Record
	for _, r := range ds.Records {
		if r.PromptTokens >= 1_000_000 {
			big = append(big, r)
		}
	}
	require.Len(t, big, 1)
	assert.Equal(t, 200000.0, big[0].Cost, "$20 in stored units")
	assert.Equal(t, ds.EventStart.Add(30*time.Minute), big[0].Time)
}

// unpricedBands are the unpriced bands of the scenarios' baseline (10
// requests of 1,200 tokens an hour): expected + max(expected, floor), with
// the proposed floors of 50 requests and 50k tokens an hour (the MAD term
// is small next to them with +-10% noise).
const (
	unpricedRequestBand = 10 + 50
	unpricedTokenBand   = 12000 + 50000
)

func unpricedHour(t *testing.T, name string) (spike, base hourAgg) {
	t.Helper()
	ds := gen28(t, name)
	app := ds.Fixtures.Apps[0]
	assert.Empty(t, ds.Fixtures.Prices, "no price row")
	for _, r := range ds.Records {
		require.Zero(t, r.Cost)
	}
	m := hourly(ds)
	base = hourAgg{
		requests: int(baseline(m, app, "USD", ds.EventStart, requests)),
		tokens:   int(baseline(m, app, "USD", ds.EventStart, func(a hourAgg) float64 { return float64(a.tokens) })),
	}
	return m[hourKey{app, "USD", ds.EventStart}], base
}

// Only requests breach: under the metric precedence (cost, tokens,
// requests) the candidate is a requests one.
func TestUnpricedShape(t *testing.T) {
	spike, base := unpricedHour(t, "unpriced")
	assert.Equal(t, 10, base.requests)
	assert.InDelta(t, 12000, base.tokens, 1500)
	assert.Equal(t, 200, spike.requests)
	assert.Greater(t, spike.requests, unpricedRequestBand, "requests breach")
	assert.Less(t, spike.tokens, unpricedTokenBand/2, "tokens stay well in band")
}

// Only tokens breach.
func TestUnpricedTokensShape(t *testing.T) {
	spike, base := unpricedHour(t, "unpriced_tokens")
	assert.Equal(t, 10, spike.requests, "requests in band")
	assert.Less(t, spike.requests, unpricedRequestBand)
	assert.Greater(t, spike.tokens, 3*unpricedTokenBand, "tokens breach")
	assert.InDelta(t, 20, float64(spike.tokens)/float64(base.tokens), 4)
}

func TestNoNoiseShape(t *testing.T) {
	ds := gen28(t, "no_noise")
	app := ds.Fixtures.Apps[0]
	assert.Len(t, ds.EvaluateAt, 24)
	assert.Equal(t, testStart.Add(28*24*time.Hour), ds.EventEnd, "no event: history only")
	// Each hour's request size is within +-30% of the base, and the noise
	// uses the range.
	lo, hi := math.Inf(1), math.Inf(-1)
	for k, a := range hourly(ds) {
		if k.app != app {
			continue
		}
		size := float64(a.tokens) / float64(a.requests) / 18334
		lo, hi = math.Min(lo, size), math.Max(hi, size)
	}
	assert.GreaterOrEqual(t, lo, 0.699)
	assert.LessOrEqual(t, hi, 1.301)
	assert.Less(t, lo, 0.75)
	assert.Greater(t, hi, 1.25)
	assert.InDelta(t, 5.0, meanHistory(ds, app, "USD"), 0.3)
}

func TestSplit(t *testing.T) {
	ds := gen28(t, "spike")
	before, after := ds.Split(ds.EventStart)
	assert.Equal(t, len(ds.Records), len(before)+len(after))
	require.NotEmpty(t, after)
	assert.True(t, before[len(before)-1].Time.Before(ds.EventStart))
	assert.False(t, after[0].Time.Before(ds.EventStart))
}
