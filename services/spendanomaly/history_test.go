package spendanomaly

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly/detect"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TAS-66: an anomaly's chart shows, for its hour, the same expected amount
// and band the hourly run judged it on, and the actual above the band.
func TestHourlySeriesMatchesTheRun_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "spike", 1, nil)
		s.run(t)
		cs := s.lc.candidates()
		require.Len(t, cs, 1)
		c := cs[0]

		from, to := c.Window.Start.Add(-48*time.Hour), c.Window.Start.Add(48*time.Hour)
		pts, err := s.ev.HourlySeries(context.Background(), Key{Type: c.Scope.Type, ID: c.Scope.ID}, c.Currency, detect.MetricCost, from, to)
		require.NoError(t, err)
		require.Len(t, pts, 96)
		for i, p := range pts {
			assert.True(t, p.Hour.Equal(from.Add(time.Duration(i)*time.Hour)))
		}
		p := pts[48]
		require.True(t, p.Hour.Equal(c.Window.Start))
		require.NotNil(t, p.Expected)
		require.NotNil(t, p.BandUpper)
		assert.InDelta(t, c.Verdict.Expected/costScale, *p.Expected, 1e-9)
		assert.InDelta(t, c.Verdict.BandUpper/costScale, *p.BandUpper, 1e-9)
		assert.InDelta(t, c.Verdict.Actual/costScale, p.Actual, 1e-9)
		assert.Greater(t, p.Actual, *p.BandUpper)
		assert.LessOrEqual(t, pts[0].Actual, *pts[0].BandUpper, "a quiet hour sits inside its band")
	})
}

// Hours that have not ended are left out; a scope never seen has no band.
func TestHourlySeriesEdges_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ev := NewEvaluator(EvaluatorConfig{DB: db, Lifecycle: &recordingLifecycle{db: db}, Roller: NewRoller(db)})
		now := time.Now().UTC().Truncate(time.Hour)
		pts, err := ev.HourlySeries(context.Background(), Key{Type: ScopeApp, ID: 999}, "USD", detect.MetricCost, now.Add(-3*time.Hour), now.Add(48*time.Hour))
		require.NoError(t, err)
		require.Len(t, pts, 3)
		for _, p := range pts {
			assert.Zero(t, p.Actual)
			assert.Nil(t, p.Expected)
			assert.Nil(t, p.BandUpper)
		}
		pts, err = ev.HourlySeries(context.Background(), Key{Type: ScopeApp, ID: 999}, "USD", detect.MetricCost, now.Add(time.Hour), now.Add(2*time.Hour))
		require.NoError(t, err)
		assert.Empty(t, pts)
	})
}

// A negative rollup in an hour or its baseline leaves that hour's expected
// amount and band empty, as a run skips the series, instead of failing the
// chart.
func TestHourlySeriesNegativeRollup_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		s := newScenario(t, db, "spike", 1, nil)
		s.run(t)
		cs := s.lc.candidates()
		require.Len(t, cs, 1)
		c := cs[0]
		key := Key{Type: c.Scope.Type, ID: c.Scope.ID}
		require.NoError(t, db.Model(&models.SpendRollupHour{}).
			Where("scope_type = ? AND scope_id = ? AND currency = ? AND hour = ?", string(key.Type), key.ID, c.Currency, c.Window.Start).
			Update("cost", -1).Error)

		pts, err := s.ev.HourlySeries(context.Background(), key, c.Currency, detect.MetricCost, c.Window.Start, c.Window.Start.Add(time.Hour))
		require.NoError(t, err)
		require.Len(t, pts, 1)
		assert.Nil(t, pts[0].Expected)
		assert.Nil(t, pts[0].BandUpper)
		assert.InDelta(t, -1.0/costScale, pts[0].Actual, 1e-12)
	})
}

// TAS-66 (.112): a chart loads only its own series and the floors in
// effect now: no first-seen of every series, no names or prices, no
// aggregate. The run context is never built per request.
func TestHourlySeriesBoundedQueries_Postgres(t *testing.T) {
	t.Parallel()
	forEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		settings := &fixedSettings{s: models.SpendAnomalySettings{Enabled: true, Sensitivity: string(detect.SensitivityMedium)}}
		s := newScenario(t, db, "spike", 1, func(cfg *EvaluatorConfig) { cfg.Settings = settings })
		s.run(t)
		cs := s.lc.candidates()
		require.Len(t, cs, 1)
		c := cs[0]
		key := Key{Type: c.Scope.Type, ID: c.Scope.ID}
		series := func() SeriesPoint {
			pts, err := s.ev.HourlySeries(context.Background(), key, c.Currency, detect.MetricCost, c.Window.Start, c.Window.Start.Add(time.Hour))
			require.NoError(t, err)
			require.Len(t, pts, 1)
			require.NotNil(t, pts[0].Expected)
			require.NotNil(t, pts[0].BandUpper)
			return pts[0]
		}
		before := series()

		// An override set after the run applies to the next chart: a floor
		// far above the spend puts the band at least that far above expected.
		const floor = 1e5 // currency units
		settings.set(map[string]models.SpendAnomalyFloorOverride{c.Currency: {Hourly: ptr(floor)}})

		var sqls []string
		record := func(tx *gorm.DB) { sqls = append(sqls, tx.Statement.SQL.String()) }
		require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:series_sql", record))
		require.NoError(t, db.Callback().Row().After("gorm:row").Register("test:series_sql", record))
		require.NoError(t, db.Callback().Raw().After("gorm:raw").Register("test:series_sql", record))
		t.Cleanup(func() {
			_ = db.Callback().Query().Remove("test:series_sql")
			_ = db.Callback().Row().Remove("test:series_sql")
			_ = db.Callback().Raw().Remove("test:series_sql")
		})

		after := series()
		assert.Less(t, *before.BandUpper-*before.Expected, float64(floor))
		assert.GreaterOrEqual(t, *after.BandUpper-*after.Expected, float64(floor))

		assert.LessOrEqual(t, len(sqls), 6, "queries: %v", sqls)
		for _, q := range sqls {
			assert.NotContains(t, q, "GROUP BY", "no aggregate over every series")
			for _, table := range []string{"apps", "llms", "groups", "model_prices"} {
				assert.NotRegexp(t, `(?i)\bFROM\s+"?`+table+`"?\b`, q, "no %s load", table)
			}
		}
	})
}

// fixedSettings is a SettingsSource a test can change between calls.
type fixedSettings struct {
	mu sync.Mutex
	s  models.SpendAnomalySettings
}

func (f *fixedSettings) Settings(context.Context) (models.SpendAnomalySettings, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.s, nil
}

func (f *fixedSettings) set(o map[string]models.SpendAnomalyFloorOverride) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.s.FloorOverrides = o
}
