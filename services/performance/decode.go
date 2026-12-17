package performance

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// Reading performance_rollup_hours.metrics fast (TAS-135 yve1.72). The
// reader merges thousands of rows per request (a row per LLM, model,
// streaming flag and hour); decoding each row's JSON into
// models.PerformanceMetrics, with a map per histogram, took most of the
// time (about 50 µs a row: 2.4 s of 3 s for 35 days of 7 LLMs). So the
// reader adds each row's histograms straight into fixed arrays (hist),
// and parses the text with a small strict parser that accepts only what
// the writer produces: json.Marshal of models.PerformanceMetrics, as the
// roller stores it (services/performance/recompute.go, gorm's
// serializer:json on models.PerformanceRollupHour.Metrics). Any other text
// (whitespace, another key order, null, escapes, an unknown key, a number
// in another form) goes to json.Unmarshal and the same merge, so the result
// is always what decoding the row would give (FuzzDecode checks it). If the
// writer's format changes (a field, its JSON name, its order), change
// metricNames and parseMetrics with it: until then such rows only take the
// slow path.

// metricCount is the number of histograms in models.PerformanceMetrics.
const metricCount = 11

// metricNames are models.PerformanceMetrics' JSON keys in field order,
// which is the order json.Marshal writes them in.
var metricNames = [metricCount]string{
	"e2e", "ttft", "first_answer", "provider_ttft", "output_speed", "provider",
	"overhead", "overhead_auth", "overhead_filters", "overhead_translate", "overhead_response",
}

// Indexes into metricNames of the metrics the reader picks out.
const (
	metricEndToEnd = iota
	metricTTFT
	metricFirstAnswer
	metricProviderTTFT
	metricOutputSpeed
	metricProvider
	metricOverhead
	metricOverheadAuth
	metricOverheadFilters
	metricOverheadTranslate
	metricOverheadResponse
)

// metricFields are m's histograms in metricNames' order.
func metricFields(m *models.PerformanceMetrics) [metricCount]**models.PerformanceHistogram {
	return [metricCount]**models.PerformanceHistogram{
		&m.EndToEnd, &m.TTFT, &m.FirstAnswer, &m.ProviderTTFT, &m.OutputSpeed, &m.Provider,
		&m.Overhead, &m.OverheadAuth, &m.OverheadFilters, &m.OverheadTranslate, &m.OverheadResponse,
	}
}

// hist is one metric's merged histograms. Bucket indices outside
// [0, PerformanceBucketCount) are dropped: no reader looks at them
// (Percentile walks the buckets in range), and the writer never makes them.
type hist struct {
	set bool // a histogram with samples was merged
	n   int64
	sum float64
	b   []int64 // PerformanceBucketCount long once a bucket is added
}

func (h *hist) addBucket(i int64, c int64) {
	if i < 0 || i >= int64(models.PerformanceBucketCount) {
		return
	}
	if h.b == nil {
		h.b = make([]int64, models.PerformanceBucketCount)
	}
	h.b[i] += c
}

// merge adds src, as the reader always has: a histogram without samples is
// left out.
func (h *hist) merge(src *models.PerformanceHistogram) {
	if src == nil || src.N == 0 {
		return
	}
	h.set = true
	h.n += src.N
	h.sum += src.Sum
	for i, c := range src.Buckets {
		h.addBucket(int64(i), c)
	}
}

// histogram is h as a models.PerformanceHistogram (nil without samples).
func (h *hist) histogram() *models.PerformanceHistogram {
	if !h.set {
		return nil
	}
	out := &models.PerformanceHistogram{N: h.n, Sum: h.sum, Buckets: map[int]int64{}}
	for i, c := range h.b {
		if c != 0 {
			out.Buckets[i] = c
		}
	}
	return out
}

// metricsAcc is the merged histograms of rows, in metricNames' order.
type metricsAcc [metricCount]hist

// metrics is acc as models.PerformanceMetrics.
func (acc *metricsAcc) metrics() models.PerformanceMetrics {
	var m models.PerformanceMetrics
	for i, f := range metricFields(&m) {
		*f = acc[i].histogram()
	}
	return m
}

// decoder parses a row's metrics; its buffers are reused from row to row.
type decoder struct {
	h       [metricCount]parsedHist
	buckets []parsedBucket
}

type parsedHist struct {
	seen bool
	n    int64
	sum  float64
}

type parsedBucket struct {
	metric int
	index  int64
	count  int64
}

// add merges a row's metrics text into acc when apply is set (a row of
// another bucket version is only checked). Empty text is no metrics, as
// gorm reads it; text that is not valid JSON for models.PerformanceMetrics
// is an error, as gorm's Find gave.
func (d *decoder) add(acc *metricsAcc, text []byte, apply bool) error {
	if len(text) == 0 {
		return nil
	}
	if d.parseMetrics(text) {
		if apply {
			for i := range d.h {
				p := &d.h[i]
				if !p.seen || p.n == 0 {
					continue
				}
				h := &acc[i]
				h.set = true
				h.n += p.n
				h.sum += p.sum
			}
			for _, b := range d.buckets {
				if d.h[b.metric].n != 0 {
					acc[b.metric].addBucket(b.index, b.count)
				}
			}
		}
		return nil
	}
	var m models.PerformanceMetrics
	if err := json.Unmarshal(text, &m); err != nil {
		return err
	}
	if apply {
		for i, f := range metricFields(&m) {
			acc[i].merge(*f)
		}
	}
	return nil
}

var errNotWriterShape = errors.New("not the writer's shape")

// parseMetrics parses text into d if it has exactly the writer's shape:
//
//	{"<metric>":{"n":<int>,"sum":<number>,"b":{"<int>":<int>,...}},...}
//
// with no whitespace, the metrics in metricNames' order, each once, "b"
// optional, and the bucket keys in json.Marshal's order (sorted as
// strings), each once. It reports false for anything else.
func (d *decoder) parseMetrics(s []byte) bool {
	for i := range d.h {
		d.h[i] = parsedHist{}
	}
	d.buckets = d.buckets[:0]
	p := parser{s: s}
	if !p.byte('{') {
		return false
	}
	if p.byte('}') {
		return p.end()
	}
	next := 0 // the lowest metric index still allowed
	for {
		key, err := p.str()
		if err != nil || !p.byte(':') {
			return false
		}
		m := -1
		for i := next; i < metricCount; i++ {
			if metricNames[i] == string(key) {
				m = i
				break
			}
		}
		if m < 0 {
			return false
		}
		next = m + 1
		if !d.parseHist(&p, m) {
			return false
		}
		if p.byte(',') {
			continue
		}
		return p.byte('}') && p.end()
	}
}

// parseHist parses one histogram, {"n":…,"sum":…[,"b":{…}]}, for metric m.
func (d *decoder) parseHist(p *parser, m int) bool {
	h := &d.h[m]
	h.seen = true
	if !p.lit(`{"n":`) {
		return false
	}
	n, ok := p.uint()
	if !ok || !p.lit(`,"sum":`) {
		return false
	}
	sum, ok := p.float()
	if !ok {
		return false
	}
	h.n, h.sum = n, sum
	if p.byte('}') {
		return true
	}
	if !p.lit(`,"b":{`) {
		return false
	}
	if p.byte('}') {
		return p.byte('}')
	}
	var last []byte
	for {
		key, err := p.str()
		if err != nil || !p.byte(':') {
			return false
		}
		idx, ok := parseUint(key)
		// json.Marshal writes the keys sorted as strings: each is above
		// the one before, so none repeats.
		if !ok || (last != nil && string(key) <= string(last)) {
			return false
		}
		last = key
		c, ok := p.uint()
		if !ok {
			return false
		}
		d.buckets = append(d.buckets, parsedBucket{metric: m, index: idx, count: c})
		if p.byte(',') {
			continue
		}
		return p.byte('}') && p.byte('}')
	}
}

// parser reads s from i. No whitespace is skipped: the writer writes none.
type parser struct {
	s []byte
	i int
}

func (p *parser) end() bool { return p.i == len(p.s) }

func (p *parser) byte(c byte) bool {
	if p.i < len(p.s) && p.s[p.i] == c {
		p.i++
		return true
	}
	return false
}

func (p *parser) lit(l string) bool {
	if len(p.s)-p.i >= len(l) && string(p.s[p.i:p.i+len(l)]) == l {
		p.i += len(l)
		return true
	}
	return false
}

// str reads a string without escapes or control characters and returns
// its bytes.
func (p *parser) str() ([]byte, error) {
	if !p.byte('"') {
		return nil, errNotWriterShape
	}
	start := p.i
	for ; p.i < len(p.s); p.i++ {
		c := p.s[p.i]
		if c == '"' {
			p.i++
			return p.s[start : p.i-1], nil
		}
		if c == '\\' || c < 0x20 || c >= 0x80 {
			return nil, errNotWriterShape
		}
	}
	return nil, errNotWriterShape
}

// uint reads a JSON integer without sign, fraction or exponent that fits
// an int64.
func (p *parser) uint() (int64, bool) {
	start := p.i
	for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		p.i++
	}
	if p.i < len(p.s) && (p.s[p.i] == '.' || p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		return 0, false
	}
	return parseUint(p.s[start:p.i])
}

// parseUint parses decimal digits without a leading zero (but "0") into
// an int64.
func parseUint(b []byte) (int64, bool) {
	if len(b) == 0 || len(b) > 18 || (len(b) > 1 && b[0] == '0') {
		return 0, false
	}
	var v int64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int64(c-'0')
	}
	return v, true
}

// float reads a non-negative JSON number. An integer is read exactly;
// anything with a fraction or exponent goes to strconv.ParseFloat, after a
// check that it is a JSON number, as encoding/json reads it.
func (p *parser) float() (float64, bool) {
	start := p.i
	for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
		p.i++
	}
	intEnd := p.i
	if intEnd == start || (intEnd-start > 1 && p.s[start] == '0') {
		return 0, false
	}
	if p.i < len(p.s) && p.s[p.i] == '.' {
		p.i++
		d := p.i
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		if p.i == d {
			return 0, false
		}
	}
	if p.i < len(p.s) && (p.s[p.i] == 'e' || p.s[p.i] == 'E') {
		p.i++
		if p.i < len(p.s) && (p.s[p.i] == '+' || p.s[p.i] == '-') {
			p.i++
		}
		d := p.i
		for p.i < len(p.s) && p.s[p.i] >= '0' && p.s[p.i] <= '9' {
			p.i++
		}
		if p.i == d {
			return 0, false
		}
	}
	tok := p.s[start:p.i]
	if p.i == intEnd {
		if v, ok := parseUint(tok); ok {
			return float64(v), true
		}
	}
	v, err := strconv.ParseFloat(string(tok), 64)
	return v, err == nil
}
