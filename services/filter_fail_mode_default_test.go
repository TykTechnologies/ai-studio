package services

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A response guardrail created or updated without a fail mode is stored
// with an explicit closed (E-M3), so the start-up backfill, which only
// fills a missing fail mode, never turns it open on a later restart.
func TestFilterSave_ResponseGuardrailStoresClosedFailMode(t *testing.T) {
	s := judgeTestService(t)
	spec := FilterSpec{
		Name: "resp", Kind: models.FilterKindGuardrail, ResponseFilter: true,
		Config: models.JSONMap{"provider": "builtin", "detectors": []any{map[string]any{"name": "secrets"}}, "on_detect": "block"},
	}
	f, err := s.CreateFilterFromSpec(spec)
	require.NoError(t, err)
	spec.Name = "resp-updated"
	_, err = s.UpdateFilterFromSpec(f.ID, spec)
	require.NoError(t, err)

	for i := 0; i < 2; i++ {
		require.NoError(t, models.BackfillResponseGuardrailFailMode(s.DB))
	}
	var stored models.Filter
	require.NoError(t, s.DB.First(&stored, f.ID).Error)
	require.Equal(t, "closed", stored.Config["fail_mode"])
}
