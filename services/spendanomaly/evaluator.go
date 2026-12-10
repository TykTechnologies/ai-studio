package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// EvalGrace is how long after a window ends it is evaluated, so late
	// rows of the last minutes are rolled up first.
	EvalGrace = 5 * time.Minute
	// EarlySignalEvery is the early signal's cadence.
	EarlySignalEvery = 15 * time.Minute
	// DefaultMaxContributors caps how many candidates of a window get
	// contributors (each is a scan of raw records). Parents always get
	// them (grouping needs them); Apps past the cap have none.
	DefaultMaxContributors = 200
	// groupShare: a parent candidate whose top App carries at least this
	// share of its excess is suppressed into the App's related scopes
	// when the App is anomalous (EC-15) or muted for the window (.124).
	groupShare = 0.8

	hour = time.Hour
	day  = 24 * time.Hour
)

// EvaluatorConfig wires an Evaluator. DB and Lifecycle are required.
type EvaluatorConfig struct {
	DB        *gorm.DB
	Lifecycle Lifecycle
	// Settings: nil means the defaults (enabled, medium, no overrides).
	Settings SettingsSource
	// Mutes: nil means no mutes.
	Mutes MuteSource
	// Floors: nil builds one on DB and Settings.
	Floors *ScaledFloors
	// Roller: when set, every run first rolls up what is new.
	Roller *Roller
	// TeamScopeActive reports whether Team scopes are evaluated (Teams are
	// Enterprise and need a valid license). Nil means never.
	TeamScopeActive func() bool
	// Detector: nil is detect.Robust.
	Detector        detect.Detector
	MaxContributors int
}

// Evaluator is the Runner: it evaluates every window due at an instant and
// hands each run to the lifecycle (DESIGN "Detection rules").
type Evaluator struct {
	cfg EvaluatorConfig
	mu  sync.Mutex
}

var _ Runner = (*Evaluator)(nil)

// NewEvaluator returns the evaluator.
func NewEvaluator(cfg EvaluatorConfig) *Evaluator {
	if cfg.Floors == nil {
		cfg.Floors = NewFloorProvider(cfg.DB, cfg.Settings)
	}
	if cfg.Detector == nil {
		cfg.Detector = detect.Robust{}
	}
	if cfg.MaxContributors <= 0 {
		cfg.MaxContributors = DefaultMaxContributors
	}
	return &Evaluator{cfg: cfg}
}

// FloorProvider is the evaluator's floor provider (for GET settings).
func (e *Evaluator) FloorProvider() *ScaledFloors { return e.cfg.Floors }

// RunAt implements Runner: at is "now". It waits for a run in flight.
func (e *Evaluator) RunAt(ctx context.Context, at time.Time) ([]RunResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.run(ctx, at.UTC())
}

// TryRunAt is RunAt for the scheduler: it returns false without running when
// a run is in flight (EC-30).
func (e *Evaluator) TryRunAt(ctx context.Context, at time.Time) ([]RunResult, bool, error) {
	if !e.mu.TryLock() {
		return nil, false, nil
	}
	defer e.mu.Unlock()
	res, err := e.run(ctx, at.UTC())
	return res, true, err
}

// due is one window to evaluate.
type due struct {
	kind RunKind
	win  Window
}

func (e *Evaluator) run(ctx context.Context, at time.Time) ([]RunResult, error) {
	settings, err := e.settings(ctx)
	if err != nil {
		return nil, err
	}
	if !settings.Enabled {
		// Evaluation is off: forget the watermarks so a re-enable does not
		// catch up the backlog; the settings store records enabled_since
		// when it is switched on, and nothing before it is evaluated
		// (EC-23, dueWindows).
		return nil, e.clearWatermarks(ctx)
	}
	if e.cfg.Roller != nil {
		if err := e.cfg.Roller.CatchUp(ctx); err != nil {
			return nil, fmt.Errorf("roll up spend before evaluating: %w", err)
		}
	}
	if err := e.sweep(ctx); err != nil {
		return nil, err
	}
	st, err := e.state(ctx)
	if err != nil {
		return nil, err
	}
	windows := dueWindows(st, at)
	if len(windows) == 0 {
		return nil, nil
	}
	rc, err := e.newRunContext(ctx, at, settings)
	if err != nil {
		return nil, err
	}
	rc.enabledSince = st.EnabledSince
	breaching, err := e.dayBreaches(ctx, rc, windows)
	if err != nil {
		return nil, err
	}
	var out []RunResult
	for _, d := range windows {
		start := time.Now()
		var res RunResult
		if d.kind == RunEarlySignal {
			res, err = e.evaluateEarly(ctx, rc, d.win)
		} else {
			res, err = e.evaluateWindow(ctx, rc, d.kind, d.win)
			holdInBand(&res, breaching)
		}
		if err == nil {
			err = e.cfg.Lifecycle.Apply(ctx, res)
		}
		metrics.ObserveSpendAnomalyRun(ctx, string(d.kind), time.Since(start).Seconds())
		if err != nil {
			return out, fmt.Errorf("spend anomaly %s run for %s: %w", d.kind, d.win.Start.Format(time.RFC3339), err)
		}
		metrics.RecordSpendAnomalyEvaluation(ctx, string(d.kind), res.Evaluated, len(res.Candidates))
		metrics.RecordSpendAnomalyContributorsSkipped(ctx, string(d.kind), res.ContributorsSkipped)
		out = append(out, res)
	}
	return out, nil
}

// dayKey is a series' UTC day.
type dayKey struct {
	s   series
	day time.Time
}

// dayBreaches are the series whose day is over its daily band at this run,
// for the days of the hourly windows due in it: a completed day by its
// daily window (due in the same run, since both wait EvalGrace), the day in
// progress by its early-signal projection. Only the verdicts are computed
// (no contributors), before any window of the run is applied; the windows
// themselves are evaluated as before. An in-band hour of such a day does
// not resolve an anomaly (holdInBand): resolving it while the day breaches
// would let the daily or early-signal run of the same instant reopen it at
// once (.126).
func (e *Evaluator) dayBreaches(ctx context.Context, rc *runContext, windows []due) (map[dayKey]bool, error) {
	hourDays := map[time.Time]bool{}
	for _, d := range windows {
		if d.kind == RunHourly {
			hourDays[d.win.Start.Truncate(day)] = true
		}
	}
	out := map[dayKey]bool{}
	mark := func(cands []judged) {
		for _, j := range cands {
			k := series{Scope: j.cand.Scope.Key(), Currency: j.cand.Currency}
			out[dayKey{s: k, day: j.cand.Window.Start.Truncate(day)}] = true
		}
	}
	for _, d := range windows {
		if d.kind != RunDaily || !hourDays[d.win.Start] {
			continue
		}
		_, cands, err := e.judgeWindow(ctx, rc, RunDaily, d.win)
		if err != nil {
			return nil, fmt.Errorf("spend anomaly daily verdicts for %s: %w", d.win.Start.Format(time.RFC3339), err)
		}
		mark(cands)
	}
	today := rc.at.Truncate(day)
	// No early signal for the day detection was switched on in (dueWindows).
	if hourDays[today] && (rc.enabledSince == nil || !today.Before(rc.enabledSince.UTC())) {
		_, cands, err := e.judgeEarly(ctx, rc, Window{Granularity: detect.GranularityDay, Start: today, End: today.Add(day)})
		if err != nil {
			return nil, fmt.Errorf("spend anomaly early-signal verdicts for %s: %w", today.Format(time.RFC3339), err)
		}
		mark(cands)
	}
	return out, nil
}

// holdInBand marks the in-band hours of a breaching day (dayBreaches) as
// held.
func holdInBand(res *RunResult, breaching map[dayKey]bool) {
	for i, ib := range res.InBand {
		if ib.Window.Granularity != detect.GranularityHour {
			continue
		}
		k := series{Scope: ib.Scope.Key(), Currency: ib.Currency}
		res.InBand[i].Held = breaching[dayKey{s: k, day: ib.Window.Start.Truncate(day)}]
	}
}

// scopeSweeper is the lifecycle's housekeeping, run before every run:
// anomalies of deleted scopes, and Team anomalies when Teams lapse.
type scopeSweeper interface {
	SweepRemovedScopes(ctx context.Context) (int, error)
	SweepEdition(ctx context.Context, teamScopeActive bool) (int, error)
}

func (e *Evaluator) sweep(ctx context.Context) error {
	sw, ok := e.cfg.Lifecycle.(scopeSweeper)
	if !ok {
		return nil
	}
	if _, err := sw.SweepRemovedScopes(ctx); err != nil {
		return fmt.Errorf("sweep spend anomalies of removed scopes: %w", err)
	}
	teamActive := e.cfg.TeamScopeActive != nil && e.cfg.TeamScopeActive()
	if _, err := sw.SweepEdition(ctx, teamActive); err != nil {
		return fmt.Errorf("sweep spend anomalies for the edition: %w", err)
	}
	return nil
}

func (e *Evaluator) settings(ctx context.Context) (models.SpendAnomalySettings, error) {
	if e.cfg.Settings == nil {
		return models.SpendAnomalySettings{Enabled: true, Sensitivity: string(detect.SensitivityMedium)}, nil
	}
	s, err := e.cfg.Settings.Settings(ctx)
	if err != nil {
		return s, fmt.Errorf("load spend anomaly settings: %w", err)
	}
	return s, nil
}

// state reads the watermarks and enabled_since (the zero state when the
// row is missing). enabled_since is written only by the settings store,
// when detection is switched on (EC-23).
func (e *Evaluator) state(ctx context.Context) (models.SpendAnomalyState, error) {
	db := e.cfg.DB.WithContext(ctx)
	var st models.SpendAnomalyState
	err := db.Where("id = ?", models.SpendAnomalyStateID).Take(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return models.SpendAnomalyState{}, nil
	}
	if err != nil {
		return st, fmt.Errorf("load spend anomaly state: %w", err)
	}
	return st, nil
}

// clearWatermarks forgets the watermarks while evaluation is off. It leaves
// enabled_since alone: a switch-on can commit between this run's settings
// read and this update, and its enabled_since must survive (EC-23); the
// settings store rewrites it on every switch-on, and a past value
// restricts nothing.
func (e *Evaluator) clearWatermarks(ctx context.Context) error {
	err := e.cfg.DB.WithContext(ctx).Model(&models.SpendAnomalyState{}).
		Where("id = ?", models.SpendAnomalyStateID).
		Updates(map[string]any{"hour_watermark": nil, "day_watermark": nil, "last_early_signal_at": nil}).Error
	if err != nil {
		return fmt.Errorf("clear spend anomaly watermarks: %w", err)
	}
	return nil
}

// dueWindows lists the windows due at at after the watermarks, oldest
// first: hour H when at ≥ H+1h+5m, day D when at ≥ D+24h+5m, and the early
// signal of at's day when at is 15 minutes past the last one. A nil
// watermark starts at the latest due window. No window older than the
// rollup retention is evaluated.
//
// After detection is switched on (enabled_since set), no window that starts
// before enabled_since is evaluated, so the off period raises nothing
// (EC-23): hourly runs resume with the first hour starting at or after it,
// and the daily window and early signal of the day it falls in are skipped;
// the next UTC day resumes normally.
func dueWindows(st models.SpendAnomalyState, at time.Time) []due {
	var out []due
	oldest := at.Add(-RollupRetention)
	add := func(kind RunKind, g Granularity, length time.Duration, wm *time.Time) {
		last := at.Add(-length - EvalGrace).Truncate(length)
		from := last
		if wm != nil {
			from = wm.UTC().Add(length)
			if from.Before(oldest) {
				from = oldest.Truncate(length).Add(length)
			}
		}
		if on := st.EnabledSince; on != nil {
			if first := ceilTo(on.UTC(), length); first.After(from) {
				from = first
			}
		}
		for w := from; !w.After(last); w = w.Add(length) {
			out = append(out, due{kind: kind, win: Window{Granularity: g, Start: w, End: w.Add(length)}})
		}
	}
	add(RunHourly, detect.GranularityHour, hour, st.HourWatermark)
	add(RunDaily, detect.GranularityDay, day, st.DayWatermark)
	d := at.Truncate(day)
	if st.EnabledSince != nil && d.Before(st.EnabledSince.UTC()) {
		return out
	}
	if st.LastEarlySignalAt == nil || at.Sub(st.LastEarlySignalAt.UTC()) >= EarlySignalEvery {
		out = append(out, due{kind: RunEarlySignal, win: Window{Granularity: detect.GranularityDay, Start: d, End: d.Add(day)}})
	}
	return out
}

// ceilTo is t rounded up to a multiple of d.
func ceilTo(t time.Time, d time.Duration) time.Time {
	r := t.Truncate(d)
	if r.Before(t) {
		r = r.Add(d)
	}
	return r
}

// runContext is what every window of a run shares.
type runContext struct {
	at time.Time
	// enabledSince is when detection was last switched on in the
	// settings (nil for an install that was never switched on there). No
	// new-spender is raised for the day it falls in (EC-23).
	enabledSince *time.Time
	sensitivity  detect.Sensitivity
	teamActive   bool
	firstSeen    map[series]time.Time
	names        scopeNames
	mutes        []models.SpendAnomalyMute
	floors       map[string]Floors
	prices       map[priceKey]models.ModelPrice
}

func (e *Evaluator) newRunContext(ctx context.Context, at time.Time, settings models.SpendAnomalySettings) (*runContext, error) {
	rc := &runContext{at: at, sensitivity: detect.Sensitivity(settings.Sensitivity)}
	if _, ok := rc.sensitivity.Z(); !ok {
		rc.sensitivity = detect.SensitivityMedium
	}
	rc.teamActive = e.cfg.TeamScopeActive != nil && e.cfg.TeamScopeActive()
	var err error
	if rc.floors, err = e.cfg.Floors.Refresh(ctx, at); err != nil {
		return nil, err
	}
	if rc.firstSeen, err = loadFirstSeen(ctx, e.cfg.DB); err != nil {
		return nil, err
	}
	if rc.names, err = loadScopeNames(ctx, e.cfg.DB); err != nil {
		return nil, err
	}
	if rc.prices, err = loadPrices(ctx, e.cfg.DB); err != nil {
		return nil, err
	}
	if e.cfg.Mutes != nil {
		// Every baseline sample lies within the last 5 weeks.
		if rc.mutes, err = e.cfg.Mutes.Overlapping(ctx, at.Add(-RollupRetention), at.Add(day)); err != nil {
			return nil, fmt.Errorf("load spend anomaly mutes: %w", err)
		}
	}
	return rc, nil
}

// active reports whether a scope is evaluated: it still exists, and Team
// scopes only where Teams are licensed.
func (rc *runContext) active(k Key) bool {
	switch k.Type {
	case ScopeOrg:
		return true
	case ScopeTeam:
		if !rc.teamActive {
			return false
		}
	}
	_, ok := rc.names.name(k)
	return ok
}

// muted reports whether a mute on the scope overlaps [from, to) (EC-20).
func (rc *runContext) muted(k Key, from, to time.Time) bool {
	for _, m := range rc.mutes {
		if m.ScopeType != string(k.Type) || m.ScopeID != k.ID {
			continue
		}
		end := m.EndsAt
		if m.CancelledAt != nil && m.CancelledAt.Before(end) {
			end = *m.CancelledAt
		}
		if m.StartsAt.Before(to) && end.After(from) && end.After(m.StartsAt) {
			return true
		}
	}
	return false
}

// mutedFor reports whether a mute on the scope overlaps the part of c's
// window its own evaluation checks: the day so far for an early signal,
// else the whole window (evaluateEarly, evaluateWindow).
func (rc *runContext) mutedFor(k Key, c Candidate) bool {
	end := c.Window.End
	if c.Type == TypeEarlySignal {
		end = rc.at
	}
	return rc.muted(k, c.Window.Start, end)
}

// exclusions are a window's exclusion rows by scope.
type exclusions map[Key][]models.SpendAnomalyExclusion

func (e *Evaluator) loadExclusions(ctx context.Context, from, to time.Time) (exclusions, error) {
	var rows []models.SpendAnomalyExclusion
	err := e.cfg.DB.WithContext(ctx).Where("window_start >= ? AND window_start < ?", from, to).Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("load spend anomaly exclusions: %w", err)
	}
	out := exclusions{}
	for _, r := range rows {
		k := Key{Type: ScopeType(r.ScopeType), ID: r.ScopeID}
		out[k] = append(out[k], r)
	}
	return out, nil
}

func granularityLength(g string) time.Duration {
	if g == string(detect.GranularityDay) {
		return day
	}
	return hour
}

// expected reports whether an expected window (an anomaly an administrator
// marked expected) overlaps [from, to).
func (x exclusions) expected(k Key, from, to time.Time) bool {
	for _, r := range x[k] {
		if r.Reason != models.SpendExclusionExpected {
			continue
		}
		ws := r.WindowStart.UTC()
		if ws.Before(to) && ws.Add(granularityLength(r.Granularity)).After(from) {
			return true
		}
	}
	return false
}

// excluded reports whether a baseline sample [start, start+length) is left
// out: an anomalous window of the same granularity, an expected window, or
// a mute overlapping it (EC-13; detect applies the time limit).
func (rc *runContext) excluded(x exclusions, k Key, g Granularity, start time.Time, length time.Duration) bool {
	end := start.Add(length)
	for _, r := range x[k] {
		if r.Reason == models.SpendExclusionAnomalous && r.Granularity == string(g) && r.WindowStart.UTC().Equal(start) {
			return true
		}
	}
	return x.expected(k, start, end) || rc.muted(k, start, end)
}

// sampleStarts are every start SelectBaseline may read for a window: the
// same slot in the previous 4 weeks and the previous 7 days or hours of day.
func sampleStarts(win time.Time) []time.Time {
	var out []time.Time
	for k := 1; k <= 4; k++ {
		out = append(out, win.Add(-time.Duration(k)*7*day))
	}
	for k := 1; k <= 7; k++ {
		out = append(out, win.Add(-time.Duration(k)*day))
	}
	return out
}

// judged is one series' verdict in a window, kept for the enrichment step.
type judged struct {
	cand   Candidate
	starts []time.Time // baseline sample starts
	length time.Duration
	from   time.Time // window range the contributors compare
	to     time.Time
	// The App with the largest excess in the breakdown (enrich).
	topApp       uint
	topAppExcess float64
	hasTopApp    bool
	// groupExcess is the excess the top App's share is measured against.
	groupExcess float64
}

func (e *Evaluator) evaluateWindow(ctx context.Context, rc *runContext, kind RunKind, win Window) (RunResult, error) {
	res, cands, err := e.judgeWindow(ctx, rc, kind, win)
	if err != nil {
		return res, err
	}
	return res, e.enrich(ctx, rc, cands, &res)
}

// judgeWindow is evaluateWindow without the contributors and grouping: the
// result with its in-band windows, and the candidates.
func (e *Evaluator) judgeWindow(ctx context.Context, rc *runContext, kind RunKind, win Window) (RunResult, []judged, error) {
	res := RunResult{Kind: kind, At: rc.at, Window: win}
	g, length := win.Granularity, win.End.Sub(win.Start)
	b, err := loadBuckets(ctx, e.cfg.DB, append(sampleStarts(win.Start), win.Start), length)
	if err != nil {
		return res, nil, err
	}
	ex, err := e.loadExclusions(ctx, win.Start.Add(-5*7*day), win.End)
	if err != nil {
		return res, nil, err
	}
	var spentSince map[series]float64
	var newSpenders map[series]bool
	var cands []judged
	for _, s := range sortedSeries(rc.firstSeen) {
		first := rc.firstSeen[s]
		if !first.Before(win.End) || !rc.active(s.Scope) {
			continue
		}
		if rc.muted(s.Scope, win.Start, win.End) || ex.expected(s.Scope, win.Start, win.End) {
			continue
		}
		bl, err := detect.SelectBaseline(detect.BaselineInput{
			Granularity: g, Window: win.Start, FirstSeen: first,
			Value:    func(t time.Time) float64 { return b.get(s, t).Cost },
			Excluded: func(t time.Time) bool { return rc.excluded(ex, s.Scope, g, t, length) },
		})
		if err != nil {
			return res, nil, err
		}
		switch bl.Status {
		case detect.BaselineNoSamples:
			continue
		case detect.BaselineWarmingUp:
			if kind != RunHourly {
				continue
			}
			if rc.enabledSince != nil && win.Start.Truncate(day).Before(rc.enabledSince.UTC()) {
				// Its spend since first seen includes the off period.
				continue
			}
			if spentSince == nil {
				// Hours that ended before at.
				to := rc.at.Add(-hour).Truncate(hour).Add(hour)
				if spentSince, err = sumSince(ctx, e.cfg.DB, to.Add(-2*day), to); err != nil {
					return res, nil, err
				}
				if newSpenders, err = e.newSpenders(ctx); err != nil {
					return res, nil, err
				}
			}
			res.Evaluated++
			c, ok, err := e.newSpender(rc, s, win, first, spentSince[s], newSpenders[s])
			if err != nil {
				return res, nil, err
			}
			if ok {
				cands = append(cands, judged{cand: c, length: length, from: first.Truncate(hour), to: rc.at.Truncate(hour)})
			}
			continue
		}
		window := b.get(s, win.Start)
		base := make([]usage, len(bl.Starts))
		for i, t := range bl.Starts {
			base[i] = b.get(s, t)
		}
		if negative(append(base, window)...) {
			skipNegative(kind, s, win)
			continue
		}
		res.Evaluated++
		c, inBand, err := e.judge(rc, s, kind, win, window, base, bl.Confidence)
		if err != nil {
			return res, nil, err
		}
		if c != nil {
			cands = append(cands, judged{cand: *c, starts: bl.Starts, length: length, from: win.Start, to: win.End})
		} else {
			res.InBand = append(res.InBand, inBand...)
		}
	}
	return res, cands, nil
}

// negative reports whether any amount of us is negative. Stored amounts
// should never be, but a record's cost is a sum of price x tokens terms and
// edge records are not range-checked. detect rejects negative input
// (ErrInvalidInput), and failing the run would stop detection for every
// scope until the row ages out of retention, so the evaluator skips that
// series instead (skipNegative). Any error from detect still fails the run.
func negative(us ...usage) bool {
	return slices.ContainsFunc(us, func(u usage) bool { return u.Cost < 0 || u.Tokens < 0 || u.Requests < 0 })
}

// skipNegative logs a series left out of a run for a negative amount in its
// window or baseline.
func skipNegative(kind RunKind, s series, win Window) {
	logger.Log.Warn().Str("run", string(kind)).Str("scope_type", string(s.Scope.Type)).Uint("scope_id", s.Scope.ID).
		Str("currency", s.Currency).Time("window_start", win.Start).
		Msg("Spend anomalies: a series has a negative amount in its window or baseline rollups; it is not evaluated in this run")
}

// judge evaluates one series in a window: cost for a priced scope, tokens
// and requests for an unpriced one (EC-1). It returns at most one
// candidate (MetricPrecedes) or the in-band metrics.
func (e *Evaluator) judge(rc *runContext, s series, kind RunKind, win Window, window usage, base []usage, conf Confidence) (*Candidate, []InBand, error) {
	costs := make([]float64, len(base))
	for i, u := range base {
		costs[i] = u.Cost
	}
	metricsToJudge := []Metric{detect.MetricCost}
	unpriced := detect.Unpriced(window.Cost, costs)
	if unpriced {
		metricsToJudge = []Metric{detect.MetricTokens, detect.MetricRequests}
	}
	driver := detect.ClassifyDriver(detectUsage(window), detectUsages(base))
	var best *Candidate
	var inBand []InBand
	for _, m := range metricsToJudge {
		floors, err := rc.floorsFor(s.Currency, m)
		if err != nil {
			return nil, nil, err
		}
		floor, err := floors.For(win.Granularity)
		if err != nil {
			return nil, nil, err
		}
		samples := make([]float64, len(base))
		for i, u := range base {
			samples[i] = u.of(m)
		}
		v, err := e.cfg.Detector.Evaluate(detect.Input{
			Actual: window.of(m), Samples: samples, Floor: floor, Sensitivity: rc.sensitivity, Confidence: conf,
		})
		if err != nil {
			return nil, nil, err
		}
		if !v.Candidate {
			inBand = append(inBand, InBand{Scope: rc.scope(s.Scope), Currency: s.Currency, Metric: m, Window: win})
			continue
		}
		if best != nil && !MetricPrecedes(m, best.Metric) {
			continue
		}
		v.Driver = driver
		best = &Candidate{
			Scope: rc.scope(s.Scope), Currency: s.Currency, Metric: m, Type: anomalyType(kind),
			Window: win, Unpriced: unpriced, Verdict: v,
		}
	}
	return best, inBand, nil
}

// newSpender applies the new-spender rule to a series under 24 hours old
// (EC-9, EC-39), on the run clock.
func (e *Evaluator) newSpender(rc *runContext, s series, win Window, first time.Time, spend float64, opened bool) (Candidate, bool, error) {
	floors, err := rc.floorsFor(s.Currency, detect.MetricCost)
	if err != nil {
		return Candidate{}, false, err
	}
	v, err := detect.NewSpender(rc.at.Sub(first), spend, floors.Daily, opened)
	if err != nil || !v.Candidate {
		return Candidate{}, false, err
	}
	return Candidate{
		Scope: rc.scope(s.Scope), Currency: s.Currency, Metric: detect.MetricCost, Type: TypeNewSpender,
		Window: win, Verdict: v,
	}, true, nil
}

// newSpenders are the series that already had a new_spender anomaly.
func (e *Evaluator) newSpenders(ctx context.Context) (map[series]bool, error) {
	var rows []struct {
		ScopeType string
		ScopeID   uint
		Currency  string
	}
	err := e.cfg.DB.WithContext(ctx).Model(&models.SpendAnomaly{}).
		Select("scope_type, scope_id, currency").Where("type = ?", string(TypeNewSpender)).Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("load new spender anomalies: %w", err)
	}
	out := make(map[series]bool, len(rows))
	for _, r := range rows {
		out[series{Scope: Key{Type: ScopeType(r.ScopeType), ID: r.ScopeID}, Currency: r.Currency}] = true
	}
	return out, nil
}

// evaluateEarly projects every series' day in progress (the day containing
// at) and judges it against the daily band (AC4).
func (e *Evaluator) evaluateEarly(ctx context.Context, rc *runContext, win Window) (RunResult, error) {
	res, cands, err := e.judgeEarly(ctx, rc, win)
	if err != nil {
		return res, err
	}
	return res, e.enrich(ctx, rc, cands, &res)
}

// judgeEarly is evaluateEarly without the contributors and grouping.
func (e *Evaluator) judgeEarly(ctx context.Context, rc *runContext, win Window) (RunResult, []judged, error) {
	res := RunResult{Kind: RunEarlySignal, At: rc.at, Window: win}
	// so_far: the day's hours up to and including the one containing at.
	soFarEnd := rc.at.Truncate(hour).Add(hour)
	cur, err := loadBuckets(ctx, e.cfg.DB, []time.Time{win.Start}, soFarEnd.Sub(win.Start))
	if err != nil {
		return res, nil, err
	}
	days, err := loadBuckets(ctx, e.cfg.DB, sampleStarts(win.Start), day)
	if err != nil {
		return res, nil, err
	}
	var profileStarts []time.Time
	for k := 1; k <= 4; k++ {
		for h := 0; h < 24; h++ {
			profileStarts = append(profileStarts, win.Start.Add(-time.Duration(k)*7*day+time.Duration(h)*hour))
		}
	}
	hours, err := loadBuckets(ctx, e.cfg.DB, profileStarts, hour)
	if err != nil {
		return res, nil, err
	}
	ex, err := e.loadExclusions(ctx, win.Start.Add(-5*7*day), win.End)
	if err != nil {
		return res, nil, err
	}
	elapsed := rc.at.Sub(win.Start).Hours()
	var cands []judged
	for _, s := range sortedSeries(rc.firstSeen) {
		first := rc.firstSeen[s]
		if !first.Before(rc.at) || !rc.active(s.Scope) {
			continue
		}
		if rc.muted(s.Scope, win.Start, rc.at) || ex.expected(s.Scope, win.Start, win.End) {
			continue
		}
		bl, err := detect.SelectBaseline(detect.BaselineInput{
			Granularity: detect.GranularityDay, Window: win.Start, FirstSeen: first,
			Value:    func(t time.Time) float64 { return days.get(s, t).Cost },
			Excluded: func(t time.Time) bool { return rc.excluded(ex, s.Scope, detect.GranularityDay, t, day) },
		})
		if err != nil {
			return res, nil, err
		}
		if bl.Status != detect.BaselineReady {
			continue
		}
		soFar := cur.get(s, win.Start).Cost
		if detect.Unpriced(soFar, bl.Samples) {
			continue
		}
		var profile [24][]float64
		for k := 1; k <= 4; k++ {
			for h := 0; h < 24; h++ {
				t := win.Start.Add(-time.Duration(k)*7*day + time.Duration(h)*hour)
				if t.Before(first) || rc.excluded(ex, s.Scope, detect.GranularityHour, t, hour) {
					continue
				}
				profile[h] = append(profile[h], hours.get(s, t).Cost)
			}
		}
		if soFar < 0 || slices.ContainsFunc(bl.Samples, func(x float64) bool { return x < 0 }) ||
			slices.ContainsFunc(profile[:], func(xs []float64) bool { return slices.ContainsFunc(xs, func(x float64) bool { return x < 0 }) }) {
			skipNegative(RunEarlySignal, s, win)
			continue
		}
		floors, err := rc.floorsFor(s.Currency, detect.MetricCost)
		if err != nil {
			return res, nil, err
		}
		hp := detect.HourProfile(profile)
		v, ok, err := detect.EvaluateEarly(e.cfg.Detector, detect.EarlyInput{
			SoFar: soFar, Profile: hp, ElapsedHours: elapsed, DailySamples: bl.Samples,
			Floors: floors, Sensitivity: rc.sensitivity, Confidence: bl.Confidence,
		})
		if err != nil {
			return res, nil, err
		}
		if !ok {
			continue
		}
		res.Evaluated++
		if !v.Candidate {
			res.InBand = append(res.InBand, InBand{Scope: rc.scope(s.Scope), Currency: s.Currency, Metric: detect.MetricCost, Window: win})
			continue
		}
		base := make([]usage, len(bl.Starts))
		for i, t := range bl.Starts {
			base[i] = days.get(s, t)
		}
		v.Driver = earlyDriver(cur.get(s, win.Start), base, detect.ExpectedShare(hp, elapsed))
		c := Candidate{Scope: rc.scope(s.Scope), Currency: s.Currency, Metric: detect.MetricCost, Type: TypeEarlySignal, Window: win, Verdict: v}
		cands = append(cands, judged{cand: c, starts: bl.Starts, length: soFarEnd.Sub(win.Start), from: win.Start, to: soFarEnd})
	}
	return res, cands, nil
}

func (rc *runContext) floorsFor(currency string, m Metric) (Floors, error) {
	if m != detect.MetricCost {
		return detect.UnpricedFloors(m)
	}
	if f, ok := rc.floors[currency]; ok {
		return f, nil
	}
	return detect.CostFloors(nil, nil, nil), nil
}

func (rc *runContext) scope(k Key) Scope {
	name, _ := rc.names.name(k)
	return Scope{Type: k.Type, ID: k.ID, Name: name, ExternalID: rc.names.externalID(k)}
}

func anomalyType(kind RunKind) AnomalyType {
	switch kind {
	case RunDaily:
		return TypeDaily
	case RunEarlySignal:
		return TypeEarlySignal
	}
	return TypeHourly
}

// earlyDriver classifies an early signal's driver: the day so far is
// compared with the expected share of each baseline day (the share the
// projection divides by), not the whole day, which would understate the
// volume ratio. Tokens per request and cost per token do not depend on the
// share.
func earlyDriver(soFar usage, base []usage, share float64) detect.Driver {
	scaled := make([]usage, len(base))
	for i, u := range base {
		scaled[i] = usage{Cost: u.Cost * share, Tokens: u.Tokens * share, Requests: u.Requests * share}
	}
	return detect.ClassifyDriver(detectUsage(soFar), detectUsages(scaled))
}

func detectUsage(u usage) detect.Usage {
	return detect.Usage{Requests: u.Requests, Tokens: u.Tokens, Cost: u.Cost}
}

func detectUsages(us []usage) []detect.Usage {
	out := make([]detect.Usage, len(us))
	for i, u := range us {
		out[i] = detectUsage(u)
	}
	return out
}

// sortedSeries orders series for a stable run: Apps first (the grouper
// needs them), then Teams, LLMs and the org.
func sortedSeries(m map[series]time.Time) []series {
	out := make([]series, 0, len(m))
	for s := range m {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if scopeRank[a.Scope.Type] != scopeRank[b.Scope.Type] {
			return scopeRank[a.Scope.Type] < scopeRank[b.Scope.Type]
		}
		if a.Scope.ID != b.Scope.ID {
			return a.Scope.ID < b.Scope.ID
		}
		return a.Currency < b.Currency
	})
	return out
}

var scopeRank = map[ScopeType]int{ScopeApp: 0, ScopeTeam: 1, ScopeLLM: 2, ScopeOrg: 3}

// logRunError logs a failed run of the scheduler.
func logRunError(err error) {
	logger.Log.Error().Err(err).Msg("Spend anomaly evaluation failed; the window is retried next run")
}
