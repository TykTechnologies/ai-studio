// Package trafficgen generates seeded, deterministic spend traffic for
// testing spend anomaly detection (TAS-64): a named scenario plus a seed,
// a start day and a number of history days always give the same records.
//
// A Dataset is pure data. It is written to a Studio database with WriteDB
// (fixtures plus LLMChatRecord rows in batches) or sent to the hub as edge
// analytics pulses with Pulses and SendPulses, the path a Microgateway uses.
// cmd/spend-traffic is the command line front end.
package trafficgen

import (
	"fmt"
	"math"
	"math/rand"
	"sort"
	"time"
)

// Default sizes of a scenario.
const (
	// DefaultDays is the history a scenario generates before its event
	// day: four weeks, the hour-of-week baseline.
	DefaultDays = 28
	// Grace is how long after a window ends it is evaluated (the
	// detector's 5 minute settle time); EvaluateAt times include it.
	Grace = 5 * time.Minute
	// costUnit is the factor between dollars and the stored cost: records
	// keep cost x 10000, as the proxy does.
	costUnit = 10000
)

// Options select one run of a scenario.
type Options struct {
	// Seed makes the run: the same seed and options give the same records.
	Seed int64
	// Days of history before the event day (DefaultDays when 0).
	Days int
	// Start is the first day of history. It is truncated to its UTC day.
	Start time.Time
	// OwnerUserID is the user the sim Apps belong to and the records'
	// user (0: none, which means admins only for notifications).
	OwnerUserID uint
}

// Price is a sim model price, per token, as models.ModelPrice keeps it.
type Price struct {
	Model    string
	Vendor   string
	Currency string
	// CPIT is charged on prompt tokens, CPT on response tokens.
	CPIT float64
	CPT  float64
}

// Fixtures are the objects a scenario's records refer to, by name. WriteDB
// creates any that do not exist.
type Fixtures struct {
	Team   string
	Apps   []string
	LLMs   []LLMFixture
	Prices []Price
}

// LLMFixture is a sim LLM.
type LLMFixture struct {
	Name   string
	Vendor string
	Model  string
}

// Record is one request's usage: an LLMChatRecord before its IDs are known.
type Record struct {
	Time           time.Time
	App            string
	LLM            string
	Model          string
	Vendor         string
	Currency       string
	PromptTokens   int
	ResponseTokens int
	// Cost is in stored units (dollars x 10000); 0 for an unpriced model.
	Cost float64
	// Seq is the record's position in Dataset.Records; edge pulses number
	// their request ids by it, so no two records share one.
	Seq int
}

// Dataset is a generated scenario.
type Dataset struct {
	Scenario string
	Seed     int64
	Start    time.Time
	// EventStart and EventEnd bound the scenario's event window (equal to
	// the end of history for a scenario with no event).
	EventStart time.Time
	EventEnd   time.Time
	// EvaluateAt are the instants to evaluate at to see the event: each
	// hour (or the day) end of the event window plus Grace.
	EvaluateAt []time.Time
	// Expect says in a line what detection should report.
	Expect   string
	Fixtures Fixtures
	// Records are ordered by time, then app, then model.
	Records []Record
	owner   uint
}

// Scenario describes a scenario for listings.
type Scenario struct {
	Name   string
	Expect string
	build  func(g *gen)
}

// Scenarios lists every scenario, by name.
func Scenarios() []Scenario {
	out := make([]Scenario, 0, len(scenarios))
	for _, s := range scenarios {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Generate builds the named scenario.
func Generate(name string, opts Options) (*Dataset, error) {
	sc, ok := scenarios[name]
	if !ok {
		return nil, fmt.Errorf("unknown scenario %q", name)
	}
	if opts.Days == 0 {
		opts.Days = DefaultDays
	}
	if opts.Days < 1 || opts.Days > 400 {
		return nil, fmt.Errorf("days must be between 1 and 400, got %d", opts.Days)
	}
	if opts.Start.IsZero() {
		return nil, fmt.Errorf("start is required")
	}
	start := opts.Start.UTC().Truncate(24 * time.Hour)
	g := &gen{
		rng:  rand.New(rand.NewSource(opts.Seed)),
		days: opts.Days,
		ds: &Dataset{
			Scenario: name,
			Seed:     opts.Seed,
			Start:    start,
			Expect:   sc.Expect,
			owner:    opts.OwnerUserID,
		},
	}
	g.event = start.Add(time.Duration(opts.Days) * 24 * time.Hour)
	g.ds.Fixtures.Team = g.name("team")
	sc.build(g)
	g.finish()
	return g.ds, nil
}

// gen is the state of one Generate call.
type gen struct {
	rng   *rand.Rand
	days  int
	event time.Time // start of the event day (end of history)
	ds    *Dataset
}

// name is a sim object name, unique per scenario and seed, so runs with
// different seeds never share Apps or LLMs.
func (g *gen) name(part string) string {
	return fmt.Sprintf("sim-%s-s%d-%s", g.ds.Scenario, g.ds.Seed, part)
}

// stream is one App's use of one LLM and model at a base rate.
type stream struct {
	app, llm string
	price    Price
	// requests per hour, and tokens per request, at the base rate.
	requests       float64
	prompt, output int
	// diurnal applies the hour-of-day profile to the request count.
	diurnal bool
	// noise is the hourly +- fraction applied to the request size.
	noise float64
}

// hourShape scales a stream for one hour.
type hourShape struct {
	volume float64 // request count multiplier
	size   float64 // tokens per request multiplier
	price  *Price  // a different model for the hour (model switch)
}

var normal = hourShape{volume: 1, size: 1}

func (g *gen) app(part string) string {
	n := g.name(part)
	g.ds.Fixtures.Apps = append(g.ds.Fixtures.Apps, n)
	return n
}

func (g *gen) llm(part string, p Price) string {
	n := g.name(part)
	g.ds.Fixtures.LLMs = append(g.ds.Fixtures.LLMs, LLMFixture{Name: n, Vendor: p.Vendor, Model: p.Model})
	return n
}

func (g *gen) price(p Price) Price {
	if p.CPIT == 0 && p.CPT == 0 {
		return p // unpriced: no ModelPrice row
	}
	for _, have := range g.ds.Fixtures.Prices {
		if have.Model == p.Model && have.Vendor == p.Vendor {
			return p
		}
	}
	g.ds.Fixtures.Prices = append(g.ds.Fixtures.Prices, p)
	return p
}

// history runs s at its base rate over every hour of history.
func (g *gen) history(s stream) {
	g.run(s, g.ds.Start, g.event, steadily)
}

// run emits s's requests for every hour in [from, to), shaped per hour.
func (g *gen) run(s stream, from, to time.Time, shape func(hour time.Time) hourShape) {
	for h := from; h.Before(to); h = h.Add(time.Hour) {
		g.hour(s, h, shape(h))
	}
}

// diurnal is the hour-of-day profile: 0.5 at 03:00, 1.5 at 15:00, mean 1
// over a day.
func diurnal(h time.Time) float64 {
	return 1 + 0.5*math.Sin(2*math.Pi*float64(h.Hour()-9)/24)
}

// hour emits one hour of s. The random draws happen in a fixed order, so a
// seed gives the same records.
func (g *gen) hour(s stream, h time.Time, sh hourShape) {
	vol := s.requests * sh.volume
	if s.diurnal {
		vol *= diurnal(h)
	}
	n := int(math.Round(vol))
	size := sh.size
	if s.noise > 0 {
		size *= 1 + s.noise*(2*g.rng.Float64()-1)
	}
	p := s.price
	if sh.price != nil {
		p = *sh.price
	}
	if n <= 0 {
		return
	}
	step := time.Hour / time.Duration(n)
	for i := 0; i < n; i++ {
		// Spread the requests over the hour, each at a jittered offset
		// inside its slot, so no request crosses into the next hour.
		at := h.Add(time.Duration(i)*step + time.Duration(g.rng.Int63n(int64(step))))
		g.emit(s.app, s.llm, p, at, int(math.Round(float64(s.prompt)*size)), int(math.Round(float64(s.output)*size)))
	}
}

func (g *gen) emit(app, llm string, p Price, at time.Time, prompt, output int) {
	g.ds.Records = append(g.ds.Records, Record{
		Time: at.Truncate(time.Second), App: app, LLM: llm,
		Model: p.Model, Vendor: p.Vendor, Currency: p.Currency,
		PromptTokens: prompt, ResponseTokens: output,
		Cost: cost(p, prompt, output),
	})
}

// cost is the stored cost of a request, rounded to whole stored units so
// sums are exact on every engine.
func cost(p Price, prompt, output int) float64 {
	return math.Round((float64(prompt)*p.CPIT + float64(output)*p.CPT) * costUnit)
}

// evaluateHours sets EvaluateAt to the end (plus Grace) of every hour in
// [from, to), and the event window to it.
func (g *gen) evaluateHours(from, to time.Time) {
	g.ds.EventStart, g.ds.EventEnd = from, to
	for h := from.Add(time.Hour); !h.After(to); h = h.Add(time.Hour) {
		g.ds.EvaluateAt = append(g.ds.EvaluateAt, h.Add(Grace))
	}
}

// evaluateOnce sets the event window and one evaluation instant.
func (g *gen) evaluateOnce(from, to, at time.Time) {
	g.ds.EventStart, g.ds.EventEnd = from, to
	g.ds.EvaluateAt = []time.Time{at}
}

func (g *gen) finish() {
	sort.SliceStable(g.ds.Records, func(i, j int) bool {
		a, b := g.ds.Records[i], g.ds.Records[j]
		if !a.Time.Equal(b.Time) {
			return a.Time.Before(b.Time)
		}
		if a.App != b.App {
			return a.App < b.App
		}
		return a.Model < b.Model
	})
	for i := range g.ds.Records {
		g.ds.Records[i].Seq = i
	}
}

// steadily is the base rate in every hour.
func steadily(time.Time) hourShape { return normal }
