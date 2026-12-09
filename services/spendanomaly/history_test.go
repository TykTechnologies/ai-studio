package spendanomaly

import (
	"context"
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
