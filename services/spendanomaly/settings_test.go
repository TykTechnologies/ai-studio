package spendanomaly

import (
	"context"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTeamScopeActive(t *testing.T) {
	assert.False(t, TeamScopeActive(nil), "no license")
	assert.False(t, TeamScopeActive(func() bool { return false }), "invalid license")
	assert.Equal(t, group_access.IsFilteringEnabled(), TeamScopeActive(func() bool { return true }),
		"a valid license needs Enterprise Teams too")
}

func TestValidateSettings(t *testing.T) {
	ok := DefaultSettings()
	require.NoError(t, ValidateSettings(ok))

	withOverride := DefaultSettings()
	withOverride.FloorOverrides = map[string]models.SpendAnomalyFloorOverride{"EUR": {Hourly: ptr(5.0), Daily: nil}}
	require.NoError(t, ValidateSettings(withOverride), "null clears one floor")

	for name, s := range map[string]models.SpendAnomalySettings{
		"sensitivity":    {Sensitivity: "extreme"},
		"empty":          {},
		"lower currency": {Sensitivity: "low", FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"usd": {Hourly: ptr(1.0)}}},
		"long currency":  {Sensitivity: "low", FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"USDT": {Hourly: ptr(1.0)}}},
		"zero":           {Sensitivity: "high", FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"USD": {Daily: ptr(0.0)}}},
		"negative":       {Sensitivity: "high", FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"USD": {Hourly: ptr(-2.0)}}},
	} {
		assert.ErrorIs(t, ValidateSettings(s), ErrInvalidSettings, name)
	}
}

func testSettingsStore(db *gorm.DB) *SettingsStore {
	s := NewSettingsStore(db)
	s.now = func() time.Time { return t0 }
	return s
}

func setEnabled(on bool) SettingsWrite {
	return func(stored *models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
		next := DefaultSettings()
		if stored != nil {
			next = *stored
		}
		next.Enabled = on
		return &next, nil
	}
}

func TestSettingsStore_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := testSettingsStore(db)

		got, err := s.Settings(ctx)
		require.NoError(t, err)
		assert.Equal(t, DefaultSettings(), got, "defaults without a row")
		stored, err := s.Stored(ctx)
		require.NoError(t, err)
		assert.Nil(t, stored)

		// An invalid write stores nothing.
		_, err = s.Write(ctx, func(*models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
			return &models.SpendAnomalySettings{Sensitivity: "extreme"}, nil
		})
		require.ErrorIs(t, err, ErrInvalidSettings)
		stored, err = s.Stored(ctx)
		require.NoError(t, err)
		assert.Nil(t, stored)

		got, err = s.Write(ctx, func(*models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
			return &models.SpendAnomalySettings{Enabled: true, Sensitivity: "high",
				FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"USD": {Hourly: ptr(3.0)}}}, nil
		})
		require.NoError(t, err)
		assert.EqualValues(t, models.SpendAnomalySettingsID, got.ID)
		got, err = s.Settings(ctx)
		require.NoError(t, err)
		assert.Equal(t, "high", got.Sensitivity)
		require.NotNil(t, got.FloorOverrides["USD"].Hourly)
		assert.Equal(t, 3.0, *got.FloorOverrides["USD"].Hourly)

		// Returning the stored copy writes nothing.
		before := got.UpdatedAt
		got, err = s.Write(ctx, func(stored *models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) {
			return stored, nil
		})
		require.NoError(t, err)
		assert.Equal(t, "high", got.Sensitivity)
		row, err := s.Stored(ctx)
		require.NoError(t, err)
		assert.True(t, row.UpdatedAt.Equal(before))

		// nil deletes the row: the defaults apply.
		got, err = s.Write(ctx, func(*models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) { return nil, nil })
		require.NoError(t, err)
		assert.Equal(t, DefaultSettings(), got)
		stored, err = s.Stored(ctx)
		require.NoError(t, err)
		assert.Nil(t, stored)
	})
}

// Switching detection on clears the watermarks and records enabled_since
// (EC-23); a write that leaves it on, or switches it off, does not.
func TestSettingsEnableRestartsEvaluation_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := testSettingsStore(db)
		mark := t0.Add(-48 * time.Hour)
		require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID,
			HourWatermark: &mark, DayWatermark: &mark, LastEarlySignalAt: &mark}).Error)
		state := func() models.SpendAnomalyState {
			var st models.SpendAnomalyState
			require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
			return st
		}

		_, err := s.Write(ctx, setEnabled(true)) // on (default) → on
		require.NoError(t, err)
		assert.NotNil(t, state().HourWatermark)

		_, err = s.Write(ctx, setEnabled(false))
		require.NoError(t, err)
		st := state()
		assert.NotNil(t, st.HourWatermark)
		assert.Nil(t, st.EnabledSince)

		_, err = s.Write(ctx, setEnabled(true))
		require.NoError(t, err)
		st = state()
		assert.Nil(t, st.HourWatermark)
		assert.Nil(t, st.DayWatermark)
		assert.Nil(t, st.LastEarlySignalAt)
		require.NotNil(t, st.EnabledSince)
		assert.True(t, st.EnabledSince.Equal(t0))

		// Deleting a row that had detection off switches it back on.
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).
			Updates(map[string]any{"hour_watermark": mark, "enabled_since": nil}).Error)
		_, err = s.Write(ctx, setEnabled(false))
		require.NoError(t, err)
		_, err = s.Write(ctx, func(*models.SpendAnomalySettings) (*models.SpendAnomalySettings, error) { return nil, nil })
		require.NoError(t, err)
		st = state()
		assert.Nil(t, st.HourWatermark)
		assert.NotNil(t, st.EnabledSince)
	})
}

func TestSettingsEnableCreatesState_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := testSettingsStore(db)
		_, err := s.Write(ctx, setEnabled(false))
		require.NoError(t, err)
		_, err = s.Write(ctx, setEnabled(true))
		require.NoError(t, err)
		var st models.SpendAnomalyState
		require.NoError(t, db.Take(&st, models.SpendAnomalyStateID).Error)
		assert.NotNil(t, st.EnabledSince)
	})
}

func TestWarmingUp_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		ctx := context.Background()
		s := testSettingsStore(db)
		warm, err := s.WarmingUp(ctx)
		require.NoError(t, err)
		assert.True(t, warm, "no state row")
		require.NoError(t, db.Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID}).Error)
		warm, err = s.WarmingUp(ctx)
		require.NoError(t, err)
		assert.True(t, warm, "backfill running")
		done := t0
		require.NoError(t, db.Model(&models.SpendAnomalyState{}).Where("id = ?", models.SpendAnomalyStateID).
			Update("backfill_done_at", done).Error)
		warm, err = s.WarmingUp(ctx)
		require.NoError(t, err)
		assert.False(t, warm)
	})
}
