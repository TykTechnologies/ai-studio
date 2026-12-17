package performance

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The performance API's reads (TAS-135). Every read is over the hourly
// rollups only: performance_rollup_hours (and performance_router_hours for
// router targets), merged in Go. Percentiles are interpolated from the
// histogram buckets, and a percentile p is given only with at least
// MinTailSamples ÷ (1 − p) samples (null otherwise, with n).

// Percentiles the API accepts.
var Percentiles = []int{50, 90, 95, 99}

// DefaultPercentile is the percentile when none is asked for.
const DefaultPercentile = 95

// ErrBadPercentile is a percentile not in Percentiles.
var ErrBadPercentile = errors.New("percentile must be one of 50, 90, 95, 99")

// ValidPercentile reports whether p is one of Percentiles.
func ValidPercentile(p int) bool {
	for _, v := range Percentiles {
		if v == p {
			return true
		}
	}
	return false
}

// Reader answers the performance API from the rollups.
type Reader struct {
	db   *gorm.DB
	conf config.PerformanceConfig
	now  func() time.Time
}

// NewReader returns a reader on db; zero values in conf take the defaults.
func NewReader(db *gorm.DB, conf config.PerformanceConfig) *Reader {
	return &Reader{db: db, conf: withDefaults(conf), now: time.Now}
}

// Window is a request's time range after clamping, and what the API
// returns about the data behind it.
type Window struct {
	From          time.Time `json:"from"`
	To            time.Time `json:"to"`
	Percentile    int       `json:"percentile"`
	RetentionDays int       `json:"retention_days"`
	// TimingsRecordedFrom is when TTFT, output speed and the phase timings
	// started to be recorded (the upgrade); null before the roller's first
	// run.
	TimingsRecordedFrom *time.Time `json:"timings_recorded_from"`
	// MinSamples is how many samples the percentile needs.
	MinSamples int64 `json:"min_samples"`
	// MinOutputTokens is the output-speed cutoff: requests with fewer
	// output tokens are left out of it.
	MinOutputTokens int `json:"min_output_tokens"`
}

// MinSamples is the sample count a percentile pct needs:
// MinTailSamples ÷ (1 − pct/100), rounded up (20, 100, 200 and 1,000 for
// p50, p90, p95 and p99 with the default 10).
func (r *Reader) MinSamples(pct int) int64 {
	d := int64(100 - pct)
	if d <= 0 {
		// p100 is never shown: no sample count makes the maximum stable.
		return math.MaxInt64
	}
	return (int64(r.conf.MinTailSamples)*100 + d - 1) / d
}

// Window clamps [from, to) to the retention (from the start of the oldest
// kept hour) and to now.
func (r *Reader) Window(ctx context.Context, from, to time.Time, pct int) (Window, error) {
	if !ValidPercentile(pct) {
		return Window{}, ErrBadPercentile
	}
	now := r.now().UTC()
	oldest := now.Truncate(time.Hour).Add(-time.Duration(r.conf.RetentionDays) * 24 * time.Hour)
	from, to = from.UTC(), to.UTC()
	if from.Before(oldest) {
		from = oldest
	}
	if from.After(now) {
		from = now
	}
	if to.After(now) {
		to = now
	}
	if to.Before(from) {
		to = from
	}
	w := Window{From: from, To: to, Percentile: pct, RetentionDays: r.conf.RetentionDays, MinSamples: r.MinSamples(pct),
		MinOutputTokens: r.conf.MinOutputTokens}
	var st models.PerformanceRollupState
	err := r.db.WithContext(ctx).Limit(1).Find(&st, models.PerformanceRollupStateID).Error
	if err != nil {
		return w, err
	}
	w.TimingsRecordedFrom = st.TimingsRecordedFrom
	return w, nil
}

// Filter selects rollup rows. A nil LLMIDs is every LLM; an empty one none.
type Filter struct {
	LLMIDs []uint
	Model  *string
}

// rollupRow is a performance_rollup_hours row as the reader reads it: the
// metrics stay JSON text until they are merged (decode.go).
type rollupRow struct {
	LLMID          uint `gorm:"column:llm_id"`
	Model          string
	Hour           time.Time
	Streaming      bool
	BucketVersion  int
	Requests       int64
	Attempts       int64
	ProviderErrors int64
	RateLimited    int64
	Timeouts       int64
	Metrics        []byte
}

// load reads the rollup rows of f in [from, to).
func (r *Reader) load(ctx context.Context, f Filter, from, to time.Time) ([]rollupRow, error) {
	var rows []rollupRow
	if f.LLMIDs != nil && len(f.LLMIDs) == 0 {
		return rows, nil
	}
	q := r.db.WithContext(ctx).Model(&models.PerformanceRollupHour{}).
		Select("llm_id, model, hour, streaming, bucket_version, requests, attempts, provider_errors, rate_limited, timeouts, metrics").
		Where("hour >= ? AND hour < ?", from.Truncate(time.Hour), to)
	if f.LLMIDs != nil {
		q = q.Where("llm_id IN ?", f.LLMIDs)
	}
	if f.Model != nil {
		q = q.Where("model = ?", *f.Model)
	}
	err := q.Scan(&rows).Error
	return rows, err
}

// agg is merged rollup rows: add each row, then finish once, which sets M.
// Unexported (yve1.72): every reader of M is in this file and calls
// finish first.
type agg struct {
	Requests          int64
	StreamingRequests int64
	Attempts          int64
	ProviderErrors    int64
	RateLimited       int64
	Timeouts          int64
	M                 models.PerformanceMetrics

	acc metricsAcc
}

// add merges a rollup row, with d to read its metrics. The histograms of a
// row with another bucket version are left out (they cannot be merged);
// its counts are kept. A nil d merges the counts only, for readers that
// use no histogram (the error-rate series): the metrics are not read.
func (a *agg) add(d *decoder, row *rollupRow) error {
	a.Requests += row.Requests
	if row.Streaming {
		a.StreamingRequests += row.Requests
	}
	a.Attempts += row.Attempts
	a.ProviderErrors += row.ProviderErrors
	a.RateLimited += row.RateLimited
	a.Timeouts += row.Timeouts
	if d == nil {
		return nil
	}
	if err := d.add(&a.acc, row.Metrics, row.BucketVersion == models.PerformanceBucketVersion); err != nil {
		return fmt.Errorf("reading the metrics of a performance rollup (LLM %d, %s): %w", row.LLMID, row.Hour.UTC().Format(time.RFC3339), err)
	}
	return nil
}

// finish sets M from the merged rows: every metric, or only those listed
// (metricNames indexes; the others stay nil). It frees the merge buffers.
func (a *agg) finish(only ...int) {
	if len(only) == 0 {
		a.M = a.acc.metrics()
	} else {
		fields := metricFields(&a.M)
		for _, i := range only {
			*fields[i] = a.acc[i].histogram()
		}
	}
	a.acc = metricsAcc{}
}

// statsMetrics are the metrics stats reads.
var statsMetrics = []int{metricTTFT, metricFirstAnswer, metricProviderTTFT, metricOutputSpeed, metricEndToEnd, metricOverhead, metricOverheadResponse}

// Percentile interpolates the pct-th percentile from h's buckets: linear
// within the bucket the rank falls in, so the error is under one bucket
// width. The overflow bucket gives its lower bound.
func Percentile(h *models.PerformanceHistogram, pct int) float64 {
	if h == nil || h.N == 0 {
		return 0
	}
	rank := float64(pct) / 100 * float64(h.N)
	bounds := models.PerformanceBucketBounds
	// Bucket indices run from 0 to len(bounds) (the overflow bucket), so
	// walking them in order needs no sort.
	var seen float64
	last := 0
	for i := 0; i <= len(bounds); i++ {
		c := float64(h.Buckets[i])
		if c == 0 {
			continue
		}
		last = i
		if seen+c >= rank {
			lo := 0.0
			if i > 0 {
				lo = bounds[i-1]
			}
			if i >= len(bounds) {
				return lo
			}
			return lo + (rank-seen)/c*(bounds[i]-lo)
		}
		seen += c
	}
	if last >= len(bounds) {
		return bounds[len(bounds)-1]
	}
	return bounds[last]
}

// Value is a metric at a percentile: null below the sample-size rule (or
// without samples), with the sample count.
type Value struct {
	Value *float64 `json:"value"`
	N     int64    `json:"n"`
}

// At is h at percentile pct under the sample-size rule.
func (r *Reader) At(h *models.PerformanceHistogram, pct int) Value {
	if h == nil || h.N == 0 {
		return Value{}
	}
	v := Value{N: h.N}
	if h.N >= r.MinSamples(pct) {
		p := round1(Percentile(h, pct))
		v.Value = &p
	}
	return v
}

// Average is h's mean, or null without samples.
func Average(h *models.PerformanceHistogram) *float64 {
	if h == nil || h.N == 0 {
		return nil
	}
	v := round1(h.Sum / float64(h.N))
	return &v
}

// mean is h's mean unrounded, or null without samples.
func mean(h *models.PerformanceHistogram) *float64 {
	if h == nil || h.N == 0 {
		return nil
	}
	v := h.Sum / float64(h.N)
	return &v
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// Rate is part ÷ whole, null when whole is 0.
func Rate(part, whole int64) *float64 {
	if whole == 0 {
		return nil
	}
	v := float64(part) / float64(whole)
	return &v
}

// Metrics are the headline metrics at a percentile.
type Metrics struct {
	TTFT         Value `json:"ttft"`
	FirstAnswer  Value `json:"first_answer"`
	ProviderTTFT Value `json:"provider_ttft"`
	OutputSpeed  Value `json:"output_speed"`
	EndToEnd     Value `json:"end_to_end"`
	Overhead     Value `json:"gateway_overhead"`
	// ResponseFilterHoldAverage is not at a percentile: it is the mean
	// response filter time (ms) per request with a response filter timing,
	// unrounded so any filter time reads above 0, and null without any.
	// Above 0, the response filters may have held streams, which provider
	// TTFT and output speed leave out whole (so they can read faster than
	// the provider was).
	ResponseFilterHoldAverage *float64 `json:"response_filter_hold_average"`
}

// Counts are request counts and provider error rates (of attempts).
type Counts struct {
	Requests          int64    `json:"requests"`
	StreamingRequests int64    `json:"streaming_requests"`
	Attempts          int64    `json:"attempts"`
	ProviderErrors    int64    `json:"provider_errors"`
	RateLimited       int64    `json:"rate_limited"`
	Timeouts          int64    `json:"timeouts"`
	ErrorRate         *float64 `json:"error_rate"`
	RateLimitRate     *float64 `json:"rate_limit_rate"`
	TimeoutRate       *float64 `json:"timeout_rate"`
}

// Stats are an agg's metrics and counts.
type Stats struct {
	Metrics Metrics `json:"metrics"`
	Counts
}

// stats reads a at percentile pct.
func (r *Reader) stats(a *agg, pct int) Stats {
	return Stats{
		Metrics: Metrics{
			TTFT: r.At(a.M.TTFT, pct), FirstAnswer: r.At(a.M.FirstAnswer, pct),
			ProviderTTFT: r.At(a.M.ProviderTTFT, pct), OutputSpeed: r.At(a.M.OutputSpeed, pct),
			EndToEnd: r.At(a.M.EndToEnd, pct), Overhead: r.At(a.M.Overhead, pct),
			ResponseFilterHoldAverage: mean(a.M.OverheadResponse),
		},
		Counts: Counts{
			Requests: a.Requests, StreamingRequests: a.StreamingRequests, Attempts: a.Attempts,
			ProviderErrors: a.ProviderErrors, RateLimited: a.RateLimited, Timeouts: a.Timeouts,
			ErrorRate: Rate(a.ProviderErrors, a.Attempts), RateLimitRate: Rate(a.RateLimited, a.Attempts),
			TimeoutRate: Rate(a.Timeouts, a.Attempts),
		},
	}
}

func (a *agg) empty() bool { return a.Requests == 0 && a.Attempts == 0 }

// Summary is the headline of an LLM (or one of its models) over a window,
// and the previous window of the same length (null when it has no data).
type Summary struct {
	Window   Window `json:"window"`
	Current  Stats  `json:"current"`
	Previous *Stats `json:"previous"`
}

// Summary reads f over w and the window of the same length before it (null
// without data, or when retention cuts it short).
func (r *Reader) Summary(ctx context.Context, f Filter, w Window) (Summary, error) {
	cur, err := r.aggregate(ctx, f, w.From, w.To)
	if err != nil {
		return Summary{}, err
	}
	out := Summary{Window: w, Current: r.stats(cur, w.Percentile)}
	// The rollups are hourly: the current period reads the whole hours
	// from w.From's to w.To's, so the previous one is as many whole hours
	// right before them (never sharing an hour).
	start := w.From.Truncate(time.Hour)
	if span := hourCeil(w.To).Sub(start); w.To.After(w.From) && span > 0 {
		pw, err := r.Window(ctx, start.Add(-span), start, w.Percentile)
		if err != nil {
			return out, err
		}
		// A previous period cut short by retention is not like for like:
		// it stays null.
		if pw.To.After(pw.From) && pw.To.Sub(pw.From) == span {
			prev, err := r.aggregate(ctx, f, pw.From, pw.To)
			if err != nil {
				return out, err
			}
			if !prev.empty() {
				s := r.stats(prev, w.Percentile)
				out.Previous = &s
			}
		}
	}
	return out, nil
}

// hourCeil is t rounded up to the hour.
func hourCeil(t time.Time) time.Time {
	h := t.Truncate(time.Hour)
	if h.Equal(t) {
		return t
	}
	return h.Add(time.Hour)
}

func (r *Reader) aggregate(ctx context.Context, f Filter, from, to time.Time) (*agg, error) {
	rows, err := r.load(ctx, f, from, to)
	if err != nil {
		return nil, err
	}
	var a agg
	var d decoder
	for i := range rows {
		if err := a.add(&d, &rows[i]); err != nil {
			return nil, err
		}
	}
	a.finish()
	return &a, nil
}

// Series metrics.
const (
	MetricTTFT        = "ttft"
	MetricFirstAnswer = "first_answer"
	MetricOutputSpeed = "output_speed"
	MetricEndToEnd    = "end_to_end"
	MetricErrorRate   = "error_rate"
)

// ErrBadMetric is a series metric the API does not know.
var ErrBadMetric = errors.New("metric must be one of ttft, first_answer, output_speed, end_to_end, error_rate")

// Point is one hour or day of a series: p50 and the window's percentile
// (latency metrics), or the error rate (error_rate), with n (samples, or
// attempts for error_rate).
type Point struct {
	Time  time.Time `json:"time"`
	P50   *float64  `json:"p50,omitempty"`
	Value *float64  `json:"value"`
	N     int64     `json:"n"`
}

// Series is a metric over a window, hourly for windows of 2 days or less,
// otherwise daily (UTC). Periods without data are left out.
type Series struct {
	Window      Window  `json:"window"`
	Metric      string  `json:"metric"`
	Granularity string  `json:"granularity"`
	Points      []Point `json:"points"`
}

// Series reads metric for f over w.
func (r *Reader) Series(ctx context.Context, f Filter, w Window, metric string) (Series, error) {
	// The histogram metric reads, or -1 for the error rate (counts only).
	pick := map[string]int{
		MetricTTFT:        metricTTFT,
		MetricFirstAnswer: metricFirstAnswer,
		MetricOutputSpeed: metricOutputSpeed,
		MetricEndToEnd:    metricEndToEnd,
		MetricErrorRate:   -1,
	}
	m, ok := pick[metric]
	if !ok {
		return Series{}, ErrBadMetric
	}
	out := Series{Window: w, Metric: metric, Granularity: "hour", Points: []Point{}}
	step := time.Hour
	if w.To.Sub(w.From) > 48*time.Hour {
		out.Granularity, step = "day", 24*time.Hour
	}
	rows, err := r.load(ctx, f, w.From, w.To)
	if err != nil {
		return out, err
	}
	byTime := map[time.Time]*agg{}
	var d *decoder
	if m >= 0 {
		d = &decoder{}
	}
	for i := range rows {
		t := rows[i].Hour.UTC().Truncate(step)
		a := byTime[t]
		if a == nil {
			a = &agg{}
			byTime[t] = a
		}
		if err := a.add(d, &rows[i]); err != nil {
			return out, err
		}
	}
	for t, a := range byTime {
		p := Point{Time: t}
		if m < 0 {
			if a.Attempts == 0 {
				continue
			}
			p.Value, p.N = Rate(a.ProviderErrors, a.Attempts), a.Attempts
		} else {
			a.finish(m)
			h := *metricFields(&a.M)[m]
			if h == nil || h.N == 0 {
				continue
			}
			p50 := r.At(h, 50)
			p.P50, p.Value, p.N = p50.Value, r.At(h, w.Percentile).Value, h.N
		}
		out.Points = append(out.Points, p)
	}
	sort.Slice(out.Points, func(i, j int) bool { return out.Points[i].Time.Before(out.Points[j].Time) })
	return out, nil
}

// Breakdown segments, in the order the bar stacks them. Gateway segments
// are every one but provider.
const (
	SegmentAuth      = "auth_plugins"
	SegmentFilters   = "request_filters"
	SegmentTranslate = "translate"
	SegmentProvider  = "provider"
	SegmentResponse  = "response_filter_hold"
	SegmentOther     = "other_gateway"
)

// Segment is one part of end-to-end latency: its average (the bar), its
// value at the percentile, and its average's share of the average
// end-to-end.
type Segment struct {
	Segment string   `json:"segment"`
	Gateway bool     `json:"gateway"`
	Average *float64 `json:"average"`
	Value   Value    `json:"at_percentile"`
	Share   *float64 `json:"share"`
}

// Breakdown is where the time went: segment averages that add up to the
// average end-to-end of the requests with phase timings (provider +
// gateway overhead; other_gateway is overhead no phase accounts for), each
// segment at the percentile, and the gateway overhead.
type Breakdown struct {
	Window          Window    `json:"window"`
	AverageEndToEnd *float64  `json:"average_end_to_end"`
	EndToEnd        Value     `json:"end_to_end"`
	Overhead        Value     `json:"gateway_overhead"`
	OverheadAverage *float64  `json:"gateway_overhead_average"`
	Segments        []Segment `json:"segments"`
}

// Breakdown reads f's breakdown over w.
func (r *Reader) Breakdown(ctx context.Context, f Filter, w Window) (Breakdown, error) {
	a, err := r.aggregate(ctx, f, w.From, w.To)
	if err != nil {
		return Breakdown{}, err
	}
	pct := w.Percentile
	out := Breakdown{Window: w, EndToEnd: r.At(a.M.EndToEnd, pct), Overhead: r.At(a.M.Overhead, pct),
		OverheadAverage: Average(a.M.Overhead), Segments: []Segment{}}
	overhead := Average(a.M.Overhead)
	if overhead == nil || a.M.Provider == nil || a.M.Provider.N == 0 {
		return out, nil
	}
	// The bar averages every segment over one population: the requests
	// with phase timings (those with a provider time, so an overhead).
	// A phase is not measured on every one of them (translate only on the
	// bridges, filters only where configured): such a request counts 0 for
	// that phase, so the segments add up to the average end-to-end.
	n := float64(a.M.Overhead.N)
	segmentAverage := func(h *models.PerformanceHistogram) *float64 {
		if h == nil || h.N == 0 {
			return nil
		}
		v := round1(h.Sum / n)
		return &v
	}
	// The provider segment is over the same population, so the segments
	// add up to the total (and the shares to 1).
	total := *segmentAverage(a.M.Provider) + *overhead
	out.AverageEndToEnd = &total
	share := func(v *float64) *float64 {
		if v == nil || total <= 0 {
			return nil
		}
		s := *v / total
		return &s
	}
	other := *overhead
	for _, s := range []struct {
		name string
		h    *models.PerformanceHistogram
	}{
		{SegmentAuth, a.M.OverheadAuth}, {SegmentFilters, a.M.OverheadFilters}, {SegmentTranslate, a.M.OverheadTranslate},
		{SegmentProvider, a.M.Provider}, {SegmentResponse, a.M.OverheadResponse},
	} {
		avg := segmentAverage(s.h)
		if avg == nil {
			continue
		}
		if s.name != SegmentProvider {
			other -= *avg
		}
		out.Segments = append(out.Segments, Segment{Segment: s.name, Gateway: s.name != SegmentProvider,
			Average: avg, Value: r.At(s.h, pct), Share: share(avg)})
	}
	if other > 0 {
		o := round1(other)
		out.Segments = append(out.Segments, Segment{Segment: SegmentOther, Gateway: true, Average: &o, Share: share(&o)})
	}
	return out, nil
}

// Group is one LLM's (or model's) stats in a list.
type Group struct {
	LLMID uint   `json:"llm_id"`
	Model string `json:"model,omitempty"`
	Stats
}

// ByModel reads f's stats per model, most requests first.
func (r *Reader) ByModel(ctx context.Context, f Filter, w Window) ([]Group, error) {
	return r.grouped(ctx, f, w, func(row *rollupRow) groupKey { return groupKey{row.LLMID, row.Model} })
}

// ByLLM reads f's stats per LLM, most requests first.
func (r *Reader) ByLLM(ctx context.Context, f Filter, w Window) ([]Group, error) {
	return r.grouped(ctx, f, w, func(row *rollupRow) groupKey { return groupKey{llm: row.LLMID} })
}

type groupKey struct {
	llm   uint
	model string
}

func (r *Reader) grouped(ctx context.Context, f Filter, w Window, key func(*rollupRow) groupKey) ([]Group, error) {
	rows, err := r.load(ctx, f, w.From, w.To)
	if err != nil {
		return nil, err
	}
	aggs := map[groupKey]*agg{}
	var d decoder
	for i := range rows {
		k := key(&rows[i])
		a := aggs[k]
		if a == nil {
			a = &agg{}
			aggs[k] = a
		}
		if err := a.add(&d, &rows[i]); err != nil {
			return nil, err
		}
	}
	out := make([]Group, 0, len(aggs))
	for k, a := range aggs {
		if a.empty() {
			continue
		}
		a.finish(statsMetrics...)
		out = append(out, Group{LLMID: k.llm, Model: k.model, Stats: r.stats(a, w.Percentile)})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		if out[i].LLMID != out[j].LLMID {
			return out[i].LLMID < out[j].LLMID
		}
		return out[i].Model < out[j].Model
	})
	return out, nil
}

// RouterTraffic is the attempts a router sent to one LLM and model.
type RouterTraffic struct {
	LLMID          uint
	Model          string
	Attempts       int64
	ProviderErrors int64
}

// RouterTraffic reads a router's attempts per target over w.
func (r *Reader) RouterTraffic(ctx context.Context, kind string, routerID uint, w Window) ([]RouterTraffic, error) {
	var out []RouterTraffic
	err := r.db.WithContext(ctx).Model(&models.PerformanceRouterHour{}).
		Select("llm_id, model, SUM(attempts) AS attempts, SUM(provider_errors) AS provider_errors").
		Where("router_kind = ? AND router_id = ? AND hour >= ? AND hour < ?", kind, routerID, w.From.Truncate(time.Hour), w.To).
		Group("llm_id, model").Order("llm_id, model").Scan(&out).Error
	return out, err
}
