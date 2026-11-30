package services_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Filters, script and guardrail kinds, through Apply with their real
// adapter (FilterApplyAdapter).

func guardrailFilter(name string, action string) *models.Filter {
	return &models.Filter{Name: name, Description: "d", Kind: models.FilterKindGuardrail,
		Config: models.JSONMap{"provider": "builtin", "detectors": []any{map[string]any{"name": "secrets"}}, "on_detect": action}}
}

func applyFilter(t *testing.T, svc *services.Service, extID string, d *models.Filter) (services.ApplyResult[models.Filter], error) {
	t.Helper()
	return services.Apply(context.Background(), svc.DB, svc.FilterApplyAdapter(), extID, d,
		services.ApplyOptions[models.Filter]{ManagedBy: "tyk-operator"})
}

func TestFilterApply_IdempotentReplaceD2_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		extID := uniqueExtID("filters/guard")
		name := "Apply Guard " + string(e)

		first, err := applyFilter(t, svc, extID, guardrailFilter(name, "block"))
		require.NoError(t, err)
		require.True(t, first.Created)
		stored := models.NewFilter()
		require.NoError(t, stored.Get(db, first.Object.ID))
		// The config as given is a no-op against the normalised stored one.
		for i := 0; i < 2; i++ {
			res, err := applyFilter(t, svc, extID, guardrailFilter(name, "block"))
			require.NoError(t, err)
			assert.False(t, res.Changed, "apply %d", i+2)
		}
		again := models.NewFilter()
		require.NoError(t, again.Get(db, first.Object.ID))
		assert.Equal(t, stored.UpdatedAt, again.UpdatedAt)

		// A change is an update; full replace to a script filter with an
		// explicit false.
		res, err := applyFilter(t, svc, extID, guardrailFilter(name, "log"))
		require.NoError(t, err)
		assert.True(t, res.Changed)
		script := &models.Filter{Name: name, Description: "d", Script: []byte("x"), ResponseFilter: false}
		res, err = applyFilter(t, svc, extID, script)
		require.NoError(t, err)
		require.True(t, res.Changed)
		got := models.NewFilter()
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Equal(t, models.FilterKindScript, got.Kind)
		assert.Empty(t, got.Config)
		assert.False(t, got.ResponseFilter)

		// An invalid guardrail config is refused, nothing written.
		_, err = applyFilter(t, svc, extID, &models.Filter{Name: name, Description: "d", Kind: models.FilterKindGuardrail,
			Config: models.JSONMap{"provider": "no-such-provider"}})
		require.Error(t, err)
		require.NoError(t, got.Get(db, first.Object.ID))
		assert.Equal(t, models.FilterKindScript, got.Kind)

		// D2: delete, then the same spec again.
		require.NoError(t, svc.DeleteFilter(first.Object.ID))
		res, err = applyFilter(t, svc, extID, guardrailFilter(name, "block"))
		require.NoError(t, err)
		assert.True(t, res.Created)
		assert.NotEqual(t, first.Object.ID, res.Object.ID)

		// Concurrent applies of one new external_id give one filter.
		cExt := uniqueExtID("filters/concurrent")
		var errs []error
		require.NoError(t, pgtest.Within(t, 60*time.Second, "10 concurrent filter applies", func() error {
			errs = pgtest.Concurrently(concurrentApplies, func(i int) error {
				_, err := applyFilter(t, svc, cExt, &models.Filter{Name: "C " + string(e), Description: "d", Script: []byte("x")})
				return err
			})
			return nil
		}))
		for i, err := range errs {
			assert.NoError(t, err, "apply %d", i)
		}
		var n int64
		require.NoError(t, db.Model(&models.Filter{}).Where("external_id = ?", cExt).Count(&n).Error)
		assert.Equal(t, int64(1), n)
	})
}
