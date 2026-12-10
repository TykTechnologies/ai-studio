package spendanomaly

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/trafficgen"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	gormlogger "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// forEachEngine is pgtest.ForEachEngine for the evaluator tests, which call
// t.Parallel (each engine run has a database of its own) and bulk-insert
// traffic. The database skips gorm's statement logger, which builds the
// full SQL text of every statement even when it does not log
// (midsommar-clean-7wjg) and took most of an insert's time under -race,
// and keeps at most 2 idle connections, so parallel tests do not each hold
// pgtest's 10 warm ones.
func forEachEngine(t *testing.T, body func(t *testing.T, e pgtest.Engine, db *gorm.DB)) {
	t.Helper()
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		sqlDB, err := db.DB()
		require.NoError(t, err)
		sqlDB.SetMaxIdleConns(2)
		body(t, e, db.Session(&gorm.Session{Logger: gormlogger.Discard}))
	})
}

// recordingLifecycle stands in for the S2 lifecycle: it refuses duplicate
// candidates, records every run, writes the anomalous exclusions, keeps one
// open anomaly row per scope and currency, and advances the watermarks.
type recordingLifecycle struct {
	db   *gorm.DB
	runs []RunResult
	// block, when set, is waited on in Apply (the overlap test), after a
	// send on entered (buffered) tells the test a run is inside Apply.
	block   chan struct{}
	entered chan struct{}
}

func (l *recordingLifecycle) Apply(ctx context.Context, run RunResult) error {
	if l.block != nil {
		select {
		case l.entered <- struct{}{}:
		default:
		}
		<-l.block
	}
	seen := map[CandidateKey]bool{}
	for _, c := range run.Candidates {
		if seen[c.Key()] {
			return errors.New("duplicate candidate")
		}
		seen[c.Key()] = true
	}
	l.runs = append(l.runs, run)
	return l.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, c := range run.Candidates {
			if c.Type == TypeHourly || c.Type == TypeDaily {
				ex := models.SpendAnomalyExclusion{ScopeType: string(c.Scope.Type), ScopeID: c.Scope.ID,
					Granularity: string(c.Window.Granularity), WindowStart: c.Window.Start, Reason: models.SpendExclusionAnomalous}
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&ex).Error; err != nil {
					return err
				}
			}
			var n int64
			if err := tx.Model(&models.SpendAnomaly{}).Where("scope_type = ? AND scope_id = ? AND currency = ? AND status = ?",
				string(c.Scope.Type), c.Scope.ID, c.Currency, models.SpendAnomalyStatusOpen).Count(&n).Error; err != nil {
				return err
			}
			if n == 0 {
				a := models.SpendAnomaly{ScopeType: string(c.Scope.Type), ScopeID: c.Scope.ID, Currency: c.Currency,
					Metric: string(c.Metric), Type: string(c.Type), Granularity: string(c.Window.Granularity),
					WindowStart: c.Window.Start, WindowEnd: c.Window.End, Status: models.SpendAnomalyStatusOpen,
					Severity: string(c.Verdict.Severity), Confidence: string(c.Verdict.Confidence), OpenedAt: run.At, LastEvaluatedAt: run.At}
				if err := tx.Create(&a).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID}).Error; err != nil {
			return err
		}
		col, mark := "hour_watermark", run.Window.Start
		switch run.Kind {
		case RunDaily:
			col = "day_watermark"
		case RunEarlySignal:
			col, mark = "last_early_signal_at", run.At
		}
		return tx.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).Update(col, mark).Error
	})
}

// candidates are every candidate of the recorded runs.
func (l *recordingLifecycle) candidates() []Candidate {
	var out []Candidate
	for _, r := range l.runs {
		out = append(out, r.Candidates...)
	}
	return out
}

type settingsFake struct{ s models.SpendAnomalySettings }

func (f *settingsFake) Settings(context.Context) (models.SpendAnomalySettings, error) {
	return f.s, nil
}

type mutesFake struct{ mutes []models.SpendAnomalyMute }

func (f *mutesFake) Overlapping(_ context.Context, from, to time.Time) ([]models.SpendAnomalyMute, error) {
	var out []models.SpendAnomalyMute
	for _, m := range f.mutes {
		if m.StartsAt.Before(to) && m.EndsAt.After(from) {
			out = append(out, m)
		}
	}
	return out, nil
}

// scenario is a trafficgen dataset written to db with an evaluator on it.
type scenario struct {
	ds  *trafficgen.Dataset
	ids *trafficgen.IDs
	lc  *recordingLifecycle
	ev  *Evaluator
	cfg EvaluatorConfig
}

// scenarioStart puts a scenario's event day three days ago, so the history
// lies inside the rollup retention.
func scenarioStart() time.Time {
	return time.Now().UTC().Truncate(day).Add(-time.Duration(trafficgen.DefaultDays+3) * day)
}

func newScenario(t *testing.T, db *gorm.DB, name string, seed int64, tweak func(*EvaluatorConfig)) *scenario {
	t.Helper()
	ctx := context.Background()
	ds, err := trafficgen.Generate(name, trafficgen.Options{Seed: seed, Start: scenarioStart()})
	require.NoError(t, err)
	ids, err := trafficgen.WriteDB(ctx, db, ds, 0)
	require.NoError(t, err)
	r := NewRoller(db)
	r.isLeader = func() bool { return true }
	lc := &recordingLifecycle{db: db}
	cfg := EvaluatorConfig{DB: db, Lifecycle: lc, Roller: r}
	if tweak != nil {
		tweak(&cfg)
	}
	return &scenario{ds: ds, ids: ids, lc: lc, ev: NewEvaluator(cfg), cfg: cfg}
}

// run evaluates at every instant of the dataset, in order.
func (s *scenario) run(t *testing.T) {
	t.Helper()
	for _, at := range s.ds.EvaluateAt {
		_, err := s.ev.RunAt(context.Background(), at)
		require.NoError(t, err)
	}
}

func (s *scenario) app(name string) uint {
	return s.ids.Apps[s.ds.Fixtures.Apps[indexOf(s.ds.Fixtures.Apps, name)]]
}

func indexOf(xs []string, suffix string) int {
	for i, x := range xs {
		if len(x) >= len(suffix) && x[len(x)-len(suffix):] == suffix {
			return i
		}
	}
	panic("no fixture ending in " + suffix)
}

func ofType(cs []Candidate, typ AnomalyType) []Candidate {
	var out []Candidate
	for _, c := range cs {
		if c.Type == typ {
			out = append(out, c)
		}
	}
	return out
}

func relatedTypes(c Candidate) []string {
	var out []string
	for _, r := range c.RelatedScopes {
		out = append(out, r.Type)
	}
	return out
}

// TAS-63 AC1, AC11, AC12; EC-15: a spike on one App gives one App candidate
// with its Team, LLM and the org in related scopes, and no budget.
func TestSpikeRaisesOneAppCandidate_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "spike", 1, func(c *EvaluatorConfig) { c.TeamScopeActive = func() bool { return true } })
		s.run(t)
		cs := s.lc.candidates()
		require.Len(t, cs, 1, "%+v", cs)
		c := cs[0]
		assert.Equal(t, ScopeApp, c.Scope.Type)
		assert.Equal(t, s.app("app"), c.Scope.ID)
		assert.Equal(t, TypeHourly, c.Type)
		assert.Equal(t, "USD", c.Currency)
		assert.True(t, c.Window.Start.Equal(s.ds.EventStart), "window %s, spike %s", c.Window.Start, s.ds.EventStart)
		assert.Equal(t, detect.DriverVolume, c.Verdict.Driver)
		assert.ElementsMatch(t, []string{"team", "llm", "org"}, relatedTypes(c))
		require.NotNil(t, c.Budget)
		assert.False(t, c.Budget.HasBudget)
		assert.NotEmpty(t, c.Contributors)
		// AC1: evaluated 5 minutes after the hour ends.
		require.Len(t, s.lc.runs, 3) // the hour, the previous day and the early signal
		assert.Equal(t, s.ds.EventStart.Add(time.Hour+EvalGrace), s.lc.runs[0].At)
	})
}

// TAS-63 AC5: 28 days of ±30% noise, evaluated every hour of the last day,
// raise nothing (hourly, daily or early signal).
func TestNoNoiseRaisesNothing_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "no_noise", 1, nil)
		s.run(t)
		assert.Empty(t, s.lc.candidates())
		var hourly int
		for _, r := range s.lc.runs {
			if r.Kind == RunHourly {
				hourly++
				assert.Positive(t, r.Evaluated)
			}
		}
		assert.Equal(t, 24, hourly, "every hour of the day evaluated once")
	})
}

// EC-7: currencies are judged apart.
func TestMultiCurrencyRaisesOnlyTheSpikingCurrency_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "multi_currency", 1, nil)
		s.run(t)
		cs := s.lc.candidates()
		require.Len(t, cs, 1, "%+v", cs)
		assert.Equal(t, "EUR", cs[0].Currency)
		assert.Equal(t, ScopeApp, cs[0].Scope.Type)
	})
}

// EC-11: an idle App waking up is new activity, with no division by zero.
func TestIdleAppIsNewActivity_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "idle", 1, nil)
		s.run(t)
		cs := s.lc.candidates()
		require.NotEmpty(t, cs)
		var found bool
		for _, c := range cs {
			if c.Scope.Type == ScopeApp && c.Scope.ID == s.app("app-idle") {
				found = true
				assert.True(t, c.Verdict.NewActivity)
				assert.Zero(t, c.Verdict.Expected)
			}
			assert.NotEqual(t, s.app("app-busy"), c.Scope.ID, "the busy App stays in band")
		}
		assert.True(t, found, "%+v", cs)
	})
}

// EC-1: unpriced traffic is judged on requests and tokens, one candidate.
func TestUnpricedScopesAreJudgedOnRequestsAndTokens_Postgres(t *testing.T) {
	t.Parallel()
	for name, metric := range map[string]Metric{"unpriced": detect.MetricRequests, "unpriced_tokens": detect.MetricTokens} {
		t.Run(name, func(t *testing.T) {
			forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				s := newScenario(t, db, name, 1, nil)
				s.run(t)
				var app []Candidate
				for _, c := range s.lc.candidates() {
					if c.Scope.Type == ScopeApp {
						app = append(app, c)
					}
				}
				require.Len(t, app, 1, "%+v", s.lc.candidates())
				assert.Equal(t, metric, app[0].Metric)
				assert.True(t, app[0].Unpriced)
			})
		})
	}
}

// AC9, EC-9, EC-39: a new App reaching the daily floor raises new_spender
// once, with low confidence; nothing while it is under the floor.
func TestNewSpenderRaisedOnce_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "new_app", 1, nil)
		s.run(t)
		ns := ofType(s.lc.candidates(), TypeNewSpender)
		require.Len(t, ns, 1, "%+v", s.lc.candidates())
		assert.Equal(t, s.app("app-new"), ns[0].Scope.ID)
		assert.Equal(t, detect.ConfidenceLow, ns[0].Verdict.Confidence)
		assert.GreaterOrEqual(t, ns[0].Verdict.Actual, 5.0*detect.CostScale)
		// $3 an hour from event+9h: raised in the first hour whose spend
		// since first seen reaches the scaled daily floor, not before.
		assert.True(t, ns[0].Window.Start.After(s.ds.EventStart), "%s", ns[0].Window.Start)
		assert.GreaterOrEqual(t, ns[0].Verdict.Actual, ns[0].Verdict.Floor)
		assert.Less(t, ns[0].Verdict.Actual-3*detect.CostScale*1.5, ns[0].Verdict.Floor, "raised as soon as the floor was reached")
	})
}

// AC4: the early signal fires before the day ends.
func TestEarlySignalBeforeDayEnd_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "early_signal", 1, nil)
		s.run(t)
		cs := s.lc.candidates()
		early := ofType(cs, TypeEarlySignal)
		require.NotEmpty(t, early, "%+v", cs)
		var app bool
		for _, c := range early {
			if c.Scope.Type == ScopeApp {
				app = true
				assert.Greater(t, c.Verdict.Projected, c.Verdict.Actual)
				assert.Equal(t, detect.DriverVolume, c.Verdict.Driver, "five times the requests")
				assert.True(t, c.Window.End.After(s.ds.EvaluateAt[0]))
			}
		}
		assert.True(t, app)
		assert.NotEmpty(t, ofType(cs, TypeHourly), "the last complete hour raises too")
	})
}

// The early signal's driver compares the day so far with the same expected
// share of the baseline days (midsommar-clean-rnnk.92).
func TestEarlyDriverScalesTheBaselineToTheShare(t *testing.T) {
	whole := usage{Requests: 2400, Tokens: 2_400_000, Cost: 24_000}
	base := []usage{whole, whole, whole, whole, whole, whole, whole}
	// A third of the day gone at twice the usual volume: fewer requests
	// than a whole baseline day, double the expected share.
	twice := usage{Requests: 1600, Tokens: 1_600_000, Cost: 16_000}
	assert.Equal(t, detect.DriverUnknown, detect.ClassifyDriver(detectUsage(twice), detectUsages(base)), "whole days understate volume")
	assert.Equal(t, detect.DriverVolume, earlyDriver(twice, base, 1.0/3))
	// The usual volume with three times the tokens per request: size,
	// whatever the share.
	bigger := usage{Requests: 800, Tokens: 2_400_000, Cost: 24_000}
	assert.Equal(t, detect.DriverSize, earlyDriver(bigger, base, 1.0/3))
}

// AC6: $0.20/h to $1.50/h raises (the $1 floor).
func TestTinyOrgClearsTheMinimumFloor_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "tiny_org", 1, nil)
		s.run(t)
		var app bool
		for _, c := range s.lc.candidates() {
			app = app || c.Scope.Type == ScopeApp
		}
		assert.True(t, app, "%+v", s.lc.candidates())
	})
}

// AC8, EC-38: an override above the excess silences it; floors in effect
// report the override.
func TestFloorOverrideReplacesTheScaledFloor_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		five := 5.0
		set := &settingsFake{s: models.SpendAnomalySettings{Enabled: true, Sensitivity: "medium",
			FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"usd": {Hourly: &five}}}}
		s := newScenario(t, db, "tiny_org", 1, func(c *EvaluatorConfig) { c.Settings = set })
		s.run(t)
		assert.Empty(t, ofType(s.lc.candidates(), TypeHourly))
		inEffect, err := s.ev.FloorProvider().InEffect(context.Background())
		require.NoError(t, err)
		assert.InDelta(t, 5*detect.CostScale, inEffect["USD"].Hourly, 1e-9)
		assert.Equal(t, detect.FloorSourceOverride, inEffect["USD"].Source)
	})
}

// AC7: in a large org, the 6x App raises and the 2x App (excess under the
// scaled floor) does not; no org candidate.
func TestLargeOrgScalesTheFloor_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "large_org", 1, nil)
		s.run(t)
		hourly := ofType(s.lc.candidates(), TypeHourly)
		require.Len(t, hourly, 1, "%+v", hourly)
		assert.Equal(t, s.app("app-02"), hourly[0].Scope.ID)
	})
}

// AC2, AC3, EC-6: the driver and top contributors explain the anomaly.
func TestDriversAndContributors_Postgres(t *testing.T) {
	t.Parallel()
	cases := map[string]Driver{"model_switch": detect.DriverMix, "loop": detect.DriverVolume, "large_request": detect.DriverSize}
	for name, driver := range cases {
		t.Run(name, func(t *testing.T) {
			forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
				s := newScenario(t, db, name, 1, nil)
				s.run(t)
				var app *Candidate
				for _, c := range ofType(s.lc.candidates(), TypeHourly) {
					if c.Scope.Type == ScopeApp {
						app = &c
						break
					}
				}
				require.NotNil(t, app, "%+v", s.lc.candidates())
				assert.Equal(t, driver, app.Verdict.Driver)
				require.NotEmpty(t, app.Contributors)
				if name == "model_switch" {
					assert.Equal(t, DimModel, app.Contributors[0].Dimension)
					assert.Equal(t, "sim-premium", app.Contributors[0].Value)
				}
			})
		})
	}
}

// CE: Team scopes are never evaluated without the Team edition.
func TestTeamScopeOnlyWhenActive_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "spike", 1, nil)
		s.run(t)
		for _, r := range s.lc.runs {
			for _, ib := range r.InBand {
				assert.NotEqual(t, ScopeTeam, ib.Scope.Type)
			}
			for _, c := range r.Candidates {
				assert.NotEqual(t, ScopeTeam, c.Scope.Type)
				assert.NotContains(t, relatedTypes(c), "team")
			}
		}
	})
}

// AC13, EC-20: a scope muted for part of the window is not evaluated.
func TestMutedWindowIsNotEvaluated_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		mutes := &mutesFake{}
		s := newScenario(t, db, "spike", 1, func(c *EvaluatorConfig) { c.Mutes = mutes })
		app := s.app("app")
		spike := s.ds.EventStart
		mutes.mutes = []models.SpendAnomalyMute{{ScopeType: "app", ScopeID: app, StartsAt: spike.Add(30 * time.Minute), EndsAt: spike.Add(2 * time.Hour), Reason: "load test"}}
		s.run(t)
		var overlapping int
		for _, r := range s.lc.runs {
			end := r.Window.End
			if r.Kind == RunEarlySignal {
				end = r.At
			}
			if !r.Window.Start.Before(mutes.mutes[0].EndsAt) || !end.After(mutes.mutes[0].StartsAt) {
				continue
			}
			overlapping++
			for _, ib := range r.InBand {
				assert.False(t, ib.Scope.Type == ScopeApp && ib.Scope.ID == app, "muted App evaluated")
			}
			for _, c := range r.Candidates {
				assert.False(t, c.Scope.Type == ScopeApp && c.Scope.ID == app, "muted App raised")
			}
		}
		assert.Equal(t, 2, overlapping, "the spike hour and the early signal overlap the mute")
	})
}

// .124 (EC-20 with EC-15): a planned launch muted on the App raises
// nothing. The App is not evaluated, and its Team, LLM and the org, whose
// excess it carries, are suppressed like a grouped child's parents: no
// candidate, no anomaly, no anomalous exclusion. They are related to the
// App on the run result, which the lifecycle adds to an open App anomaly
// (there is none here).
func TestMutedAppSuppressesItsParents_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		mutes := &mutesFake{}
		s := newScenario(t, db, "spike", 1, func(c *EvaluatorConfig) {
			c.Mutes = mutes
			c.TeamScopeActive = func() bool { return true }
		})
		app := s.app("app")
		spike := s.ds.EventStart
		mutes.mutes = []models.SpendAnomalyMute{{ScopeType: "app", ScopeID: app, StartsAt: spike, EndsAt: spike.Add(time.Hour), Reason: "planned launch"}}
		s.run(t)

		assert.Empty(t, s.lc.candidates())
		var n int64
		require.NoError(t, db.Model(&models.SpendAnomaly{}).Count(&n).Error)
		assert.Zero(t, n, "anomalies")
		require.NoError(t, db.Model(&models.SpendAnomalyExclusion{}).Where("reason = ?", models.SpendExclusionAnomalous).Count(&n).Error)
		assert.Zero(t, n, "anomalous exclusions")

		run := hourlyRun(t, s.lc, spike)
		var related []string
		for _, r := range run.Related {
			assert.Equal(t, Key{Type: ScopeApp, ID: app}, r.Scope)
			related = append(related, r.Related.Type)
		}
		assert.ElementsMatch(t, []string{string(ScopeTeam), string(ScopeLLM), string(ScopeOrg)}, related)
	})
}

// .124: a mute groups only the parents its App explains. Here the muted App
// carries 40% of the LLM's and the org's excess and another App 60%, under
// the 80% share: the other App and both parents are raised, and none takes
// the parents as related scopes.
func TestParentMostlyFromOtherAppsStillAlertsWithAMutedApp_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		apps, llm := handFixtures(t, db, 2)
		ev := handEvent()
		idleSpikes(t, db, apps, llm, ev, []float64{300000, 450000})
		r := NewRoller(db)
		r.isLeader = func() bool { return true }
		lc := &recordingLifecycle{db: db}
		mutes := &mutesFake{mutes: []models.SpendAnomalyMute{{ScopeType: string(ScopeApp), ScopeID: apps[0], StartsAt: ev, EndsAt: ev.Add(time.Hour)}}}
		e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: lc, Roller: r, Mutes: mutes})
		_, err := e.RunAt(context.Background(), ev.Add(time.Hour+EvalGrace))
		require.NoError(t, err)

		run := hourlyRun(t, lc, ev)
		assert.Empty(t, run.Related)
		got := map[string]Candidate{}
		for _, c := range run.Candidates {
			got[string(c.Scope.Type)+"/"+strconv.FormatUint(uint64(c.Scope.ID), 10)] = c
		}
		require.Len(t, got, 3, "%+v", run.Candidates)
		other := got["app/"+strconv.FormatUint(uint64(apps[1]), 10)]
		assert.Empty(t, other.RelatedScopes)
		assert.Contains(t, got, "llm/"+strconv.FormatUint(uint64(llm), 10))
		assert.Contains(t, got, "org/0")
	})
}

// The same instant twice, or an instant behind the watermark, is a no-op;
// a disabled detector clears the watermarks and a re-enable starts at the
// latest due window (EC-23).
func TestRunAtIsIdempotentAndReenableSkipsTheBacklog_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		set := &settingsFake{s: models.SpendAnomalySettings{Enabled: true, Sensitivity: "medium"}}
		s := newScenario(t, db, "no_noise", 1, func(c *EvaluatorConfig) { c.Settings = set })
		ctx := context.Background()
		at := s.ds.EvaluateAt[0]
		res, err := s.ev.RunAt(ctx, at)
		require.NoError(t, err)
		require.Len(t, res, 3) // the latest hour and day, and the early signal
		res, err = s.ev.RunAt(ctx, at)
		require.NoError(t, err)
		assert.Empty(t, res)
		res, err = s.ev.RunAt(ctx, at.Add(-time.Hour))
		require.NoError(t, err)
		assert.Empty(t, res)

		set.s.Enabled = false
		res, err = s.ev.RunAt(ctx, at.Add(time.Hour))
		require.NoError(t, err)
		assert.Empty(t, res)
		var st models.SpendAnomalyState
		require.NoError(t, db.Take(&st).Error)
		assert.Nil(t, st.HourWatermark)

		set.s.Enabled = true
		later := at.Add(6 * time.Hour)
		res, err = s.ev.RunAt(ctx, later)
		require.NoError(t, err)
		require.NotEmpty(t, res)
		assert.Equal(t, RunHourly, res[0].Kind)
		assert.True(t, res[0].Window.Start.Equal(later.Add(-time.Hour-EvalGrace).Truncate(time.Hour)))
		assert.Equal(t, 1, countKind(res, RunHourly), "only the latest window, not the backlog")
	})
}

func countKind(rs []RunResult, k RunKind) int {
	n := 0
	for _, r := range rs {
		if r.Kind == k {
			n++
		}
	}
	return n
}

// EC-30: a tick while a run is in flight is skipped.
func TestSchedulerSkipsAnOverlappingTick_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "steady", 1, nil)
		s.lc.block, s.lc.entered = make(chan struct{}), make(chan struct{}, 1)
		sch := NewScheduler(s.ev)
		sch.isLeader = func() bool { return true }
		sch.now = func() time.Time { return s.ds.EvaluateAt[0] }
		ctx := context.Background()
		require.True(t, sch.Tick(ctx))
		// Wait on the run reaching Apply rather than probing the evaluator's
		// mutex: a TryLock probe could take the lock first and make the run
		// skip (midsommar-clean-rnnk.94).
		select {
		case <-s.lc.entered:
		case <-time.After(time.Minute):
			t.Fatal("the first run never reached Apply")
		}
		assert.False(t, sch.Tick(ctx), "overlapping tick skipped")
		close(s.lc.block)
		sch.Wait()
		assert.NotEmpty(t, s.lc.runs)
		sch.isLeader = func() bool { return false }
		assert.False(t, sch.Tick(ctx), "only the leader runs")
	})
}

func TestDueWindows(t *testing.T) {
	at := time.Date(2026, 3, 10, 14, 7, 0, 0, time.UTC)
	ws := dueWindows(models.SpendAnomalyState{}, at)
	require.Len(t, ws, 3)
	assert.Equal(t, time.Date(2026, 3, 10, 13, 0, 0, 0, time.UTC), ws[0].win.Start)
	assert.Equal(t, time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC), ws[1].win.Start)
	assert.Equal(t, RunEarlySignal, ws[2].kind)

	// 14:04 is inside the grace of hour 13.
	ws = dueWindows(models.SpendAnomalyState{}, at.Add(-3*time.Minute))
	assert.Equal(t, time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC), ws[0].win.Start)

	wm := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
	dwm := time.Date(2026, 3, 9, 0, 0, 0, 0, time.UTC)
	early := at.Add(-10 * time.Minute)
	ws = dueWindows(models.SpendAnomalyState{HourWatermark: &wm, DayWatermark: &dwm, LastEarlySignalAt: &early}, at)
	require.Len(t, ws, 3, "hours 11, 12, 13; no day; no early signal yet")
	for i, w := range ws {
		assert.Equal(t, wm.Add(time.Duration(i+1)*time.Hour), w.win.Start)
	}
}

// EC-23 (.79): after detection is switched on, no window starting before
// enabled_since is evaluated; the next UTC day resumes normally.
func TestDueWindowsAfterSwitchOn(t *testing.T) {
	at := time.Date(2026, 3, 10, 14, 7, 0, 0, time.UTC)
	kinds := func(ws []due) []string {
		var out []string
		for _, w := range ws {
			out = append(out, string(w.kind)+" "+w.win.Start.Format("02T15"))
		}
		return out
	}

	// Switched on at 13:20: hour 13 started before it, so nothing hourly
	// yet; no daily (yesterday) and no early signal for today.
	on := time.Date(2026, 3, 10, 13, 20, 0, 0, time.UTC)
	assert.Empty(t, dueWindows(models.SpendAnomalyState{EnabledSince: &on}, at))

	// Switched on at 12:00 sharp: hour 12 is due, and hour 13 is the latest.
	on = time.Date(2026, 3, 10, 12, 0, 0, 0, time.UTC)
	assert.Equal(t, []string{"hourly 10T13"}, kinds(dueWindows(models.SpendAnomalyState{EnabledSince: &on}, at)))
	wm := time.Date(2026, 3, 10, 10, 0, 0, 0, time.UTC)
	assert.Equal(t, []string{"hourly 10T12", "hourly 10T13"},
		kinds(dueWindows(models.SpendAnomalyState{EnabledSince: &on, HourWatermark: &wm}, at)), "a catch-up starts at the switch-on")

	// The next day resumes normally: yesterday (the switch-on day) is
	// skipped, today's early signal runs.
	next := time.Date(2026, 3, 11, 9, 7, 0, 0, time.UTC)
	assert.Equal(t, []string{"hourly 11T08", "early_signal 11T00"}, kinds(dueWindows(models.SpendAnomalyState{EnabledSince: &on}, next)))
	day2 := time.Date(2026, 3, 12, 0, 7, 0, 0, time.UTC)
	assert.Contains(t, kinds(dueWindows(models.SpendAnomalyState{EnabledSince: &on}, day2)), "daily 11T00")

	// Switched on at midnight: that day's early signal runs.
	mid := time.Date(2026, 3, 10, 0, 0, 0, 0, time.UTC)
	assert.Contains(t, kinds(dueWindows(models.SpendAnomalyState{EnabledSince: &mid}, at)), "early_signal 10T00")
}

// .82: a run that read the settings as off before a switch-on committed
// clears the watermarks but keeps the switch-on's enabled_since, so the
// next run still skips the off period (EC-23).
func TestDisabledRunKeepsEnabledSince_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		on := time.Date(2026, 3, 10, 13, 20, 0, 0, time.UTC)
		wm := on.Add(-3 * time.Hour)
		require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, EnabledSince: &on, HourWatermark: &wm}).Error)
		e := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: &recordingLifecycle{db: db},
			Settings: &settingsFake{s: models.SpendAnomalySettings{Enabled: false}}})
		res, err := e.RunAt(context.Background(), on.Add(time.Hour))
		require.NoError(t, err)
		assert.Empty(t, res)
		var st models.SpendAnomalyState
		require.NoError(t, db.Take(&st).Error)
		assert.Nil(t, st.HourWatermark)
		require.NotNil(t, st.EnabledSince)
		assert.True(t, st.EnabledSince.Equal(on))
	})
}

// EC-23 (.79): no new-spender for the day detection was switched on in,
// since the spend since first seen includes the off period.
func TestNoNewSpenderOnTheSwitchOnDay_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "new_app", 1, nil)
		on := s.ds.EvaluateAt[0].Add(-time.Hour - EvalGrace)
		require.Equal(t, on.Truncate(day), s.ds.EvaluateAt[len(s.ds.EvaluateAt)-1].Add(-time.Hour-EvalGrace).Truncate(day), "the scenario's runs are on one day")
		require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, EnabledSince: &on}).Error)
		s.run(t)
		assert.Empty(t, ofType(s.lc.candidates(), TypeNewSpender), "%+v", s.lc.candidates())
		assert.NotEmpty(t, s.lc.runs, "hourly windows from the switch-on are evaluated")
	})
}
