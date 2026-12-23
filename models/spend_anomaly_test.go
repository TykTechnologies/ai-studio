package models_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func spendAnomaly(scopeID uint, currency, status string, windowStart time.Time) *models.SpendAnomaly {
	return &models.SpendAnomaly{
		ScopeType: models.SpendScopeApp, ScopeID: scopeID, Currency: currency, Metric: "cost",
		Type: models.SpendAnomalyTypeHourly, Granularity: "hour",
		WindowStart: windowStart, WindowEnd: windowStart.Add(time.Hour),
		Status: status, Severity: "medium", Confidence: "normal", OpenedAt: windowStart.Add(time.Hour),
	}
}

// idx_spend_anomalies_open allows one open or acknowledged anomaly per scope
// and currency (EC-29), any number of closed ones, and one per currency;
// idx_spend_anomalies_window allows one anomaly per scope window.
func TestSpendAnomalyOpenIndex_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

		require.NoError(t, db.Create(spendAnomaly(1, "USD", models.SpendAnomalyStatusOpen, h)).Error)
		assert.Error(t, db.Create(spendAnomaly(1, "USD", models.SpendAnomalyStatusOpen, h.Add(time.Hour))).Error,
			"a second open anomaly for the scope and currency")
		assert.Error(t, db.Create(spendAnomaly(1, "USD", models.SpendAnomalyStatusAcknowledged, h.Add(2*time.Hour))).Error,
			"acknowledged counts as open")

		require.NoError(t, db.Create(spendAnomaly(1, "EUR", models.SpendAnomalyStatusOpen, h.Add(time.Hour))).Error,
			"another currency")
		require.NoError(t, db.Create(spendAnomaly(2, "USD", models.SpendAnomalyStatusOpen, h)).Error,
			"another scope")
		for i, st := range []string{models.SpendAnomalyStatusResolved, models.SpendAnomalyStatusExpected, models.SpendAnomalyStatusResolved} {
			require.NoError(t, db.Create(spendAnomaly(1, "USD", st, h.Add(time.Duration(3+i)*time.Hour))).Error,
				"closed anomalies are not limited")
		}

		assert.Error(t, db.Create(spendAnomaly(1, "USD", models.SpendAnomalyStatusResolved, h)).Error,
			"the same scope window twice")

		// Resolving the open one frees the slot.
		require.NoError(t, db.Model(&models.SpendAnomaly{}).
			Where("scope_id = ? AND currency = ? AND status = ?", 1, "USD", models.SpendAnomalyStatusOpen).
			Update("status", models.SpendAnomalyStatusResolved).Error)
		require.NoError(t, db.Create(spendAnomaly(1, "USD", models.SpendAnomalyStatusOpen, h.Add(10*time.Hour))).Error)
	})
}

// The JSON columns and singleton rows round-trip, and the external_id of a
// mute is unique among mutes.
func TestSpendAnomalyTablesRoundTrip_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		h := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
		limit, pct := 100.0, 12.5
		a := spendAnomaly(9, "USD", models.SpendAnomalyStatusOpen, h)
		a.Contributors = []models.SpendAnomalyStoredContributor{{Dimension: "model", Value: "gpt-4o", Expected: 1, Actual: 9}}
		a.RelatedScopes = []models.SpendAnomalyRelatedScope{{Type: models.SpendScopeLLM, ID: 3, Name: "OpenAI"}}
		a.Budget = &models.SpendAnomalyBudget{HasBudget: true, Limit: &limit, PctUsed: &pct}
		require.NoError(t, db.Create(a).Error)
		var got models.SpendAnomaly
		require.NoError(t, db.First(&got, a.ID).Error)
		assert.Equal(t, a.Contributors, got.Contributors)
		assert.Equal(t, a.RelatedScopes, got.RelatedScopes)
		assert.Equal(t, a.Budget, got.Budget)
		assert.Nil(t, got.DeviationPct)

		over := 5.0
		s := models.SpendAnomalySettings{ID: models.SpendAnomalySettingsID, Enabled: false, Sensitivity: "high",
			FloorOverrides: map[string]models.SpendAnomalyFloorOverride{"USD": {Daily: &over}}}
		require.NoError(t, db.Save(&s).Error)
		var gs models.SpendAnomalySettings
		require.NoError(t, db.First(&gs, models.SpendAnomalySettingsID).Error)
		assert.False(t, gs.Enabled)
		assert.Equal(t, s.FloorOverrides, gs.FloorOverrides)

		roll := func() *models.SpendRollupHour {
			return &models.SpendRollupHour{ScopeType: models.SpendScopeOrg, Hour: h, Currency: "USD", Cost: 12345, Requests: 3}
		}
		require.NoError(t, db.Create(roll()).Error)
		assert.Error(t, db.Create(roll()).Error, "one rollup row per scope, hour and currency")

		mute := func() *models.SpendAnomalyMute {
			return &models.SpendAnomalyMute{ExternalRef: models.ExternalRef{ExternalID: "mutes/load-test"},
				ScopeType: models.SpendScopeApp, ScopeID: 9, StartsAt: h, EndsAt: h.Add(time.Hour), Reason: "load test"}
		}
		require.NoError(t, db.Create(mute()).Error)
		assert.Error(t, db.Create(mute()).Error, "external_id is unique among mutes")
	})
}

// Saving a group never writes its Owners: no group_owners rows and no user
// rows, whatever the struct holds (owners are set on their own, .11).
func TestGroupSaveDoesNotWriteOwners_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		member := models.User{Email: fmt.Sprintf("owner-%d@example.com", time.Now().UnixNano()), Name: "Owner"}
		require.NoError(t, db.Create(&member).Error)
		var users int64
		require.NoError(t, db.Model(&models.User{}).Count(&users).Error)

		g := &models.Group{Name: "owned", Owners: []models.User{member, {Email: "new@example.com", Name: "New"}}}
		require.NoError(t, g.Create(db))
		g.Name = "owned, renamed"
		require.NoError(t, g.Update(db))

		var owners, after int64
		require.NoError(t, db.Table("group_owners").Count(&owners).Error)
		require.NoError(t, db.Model(&models.User{}).Count(&after).Error)
		assert.Zero(t, owners, "no group_owners rows")
		assert.Equal(t, users, after, "no user rows created")
	})
}
