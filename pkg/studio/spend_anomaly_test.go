//go:build !enterprise

package studio

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/spendanomaly"
)

// The spend rollups run only with SPEND_ANOMALIES_ENABLED: off, no roller
// and no state; on, the roller starts with Studio, backfills in the
// background, and stops with it.
func TestSpendRollerFollowsFlag(t *testing.T) {
	t.Run("off", func(t *testing.T) {
		s, err := New(newTestOptions(t))
		require.NoError(t, err)
		assert.Nil(t, s.spendAnomalies)
		stopStudio(t, s)
		var n int64
		require.NoError(t, s.db.Model(&models.SpendAnomalyState{}).Count(&n).Error)
		assert.Zero(t, n)
	})
	t.Run("on", func(t *testing.T) {
		opts := newTestOptions(t)
		opts.Config.SpendAnomalies.Enabled = true
		s, err := New(opts)
		require.NoError(t, err)
		require.NotNil(t, s.spendAnomalies)
		require.Eventually(t, func() bool {
			var st models.SpendAnomalyState
			return s.db.First(&st, models.SpendAnomalyStateID).Error == nil && st.BackfillDoneAt != nil
		}, 30*time.Second, 50*time.Millisecond)
		stopStudio(t, s)
	})
}

type runnerRecorder struct{ r spendanomaly.Runner }

func (r *runnerRecorder) SetSpendAnomalyRunner(x spendanomaly.Runner) { r.r = x }

type noLifecycle struct{}

func (noLifecycle) Apply(context.Context, spendanomaly.RunResult) error { return nil }

// The evaluator always backs the harness endpoint; the scheduler runs only
// outside harness mode.
func TestSpendDetectionSchedulerOffInHarnessMode(t *testing.T) {
	cfg := spendanomaly.EvaluatorConfig{Lifecycle: noLifecycle{}}
	for _, harness := range []bool{true, false} {
		api := &runnerRecorder{}
		d := startSpendDetection(config.SpendAnomaliesConfig{Enabled: true, TestHarness: harness}, cfg, api)
		assert.Same(t, d.evaluator, api.r)
		assert.Equal(t, !harness, d.scheduler != nil)
		d.Stop()
	}
}
