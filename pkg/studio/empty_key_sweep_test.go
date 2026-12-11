//go:build !enterprise

package studio

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The empty-key secret sweep trial-decrypts every secret, so it runs on the
// start that upgrades the database, not on every start: a restart at the
// same schema version skips it, and an older recorded version sweeps again.
func TestEmptyKeySecretSweepRunsOnUpgradeStartOnly(t *testing.T) {
	sweeps := 0
	sweepEmptyKeySecrets = func(*gorm.DB) error { sweeps++; return nil }
	t.Cleanup(func() {
		sweepEmptyKeySecrets = defaultSweepEmptyKeySecrets
	})

	opts := newTestOptions(t)
	start := func() {
		t.Helper()
		s, err := New(opts)
		require.NoError(t, err)
		stopStudio(t, s)
	}

	start()
	assert.Equal(t, 1, sweeps, "the first start (no recorded version) sweeps")
	start()
	assert.Equal(t, 1, sweeps, "a restart at the same schema version does not")

	require.NoError(t, opts.DB.Model(&models.StudioSchema{}).Where("1 = 1").Update("version", models.SchemaVersion-1).Error)
	start()
	assert.Equal(t, 2, sweeps, "an upgrade from an older schema version sweeps")
}
