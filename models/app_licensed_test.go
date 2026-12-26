package models_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Only a project's revoked agent member leaves the license count, and it cannot
// come back. An agent the project merely owns counts until it is deleted.
func TestLicensedApps_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		owner := &models.User{Email: "owner@example.com", Name: "Owner"}
		require.NoError(t, db.Create(owner).Error)
		pid := uint(1)
		add := func(app *models.App) *models.App {
			app.Name, app.UserID = "app", owner.ID
			require.NoError(t, app.Create(db))
			return app
		}
		count := func() int64 {
			n, err := (&models.Apps{}).GetAppCount(db)
			require.NoError(t, err)
			return n
		}

		add(&models.App{})
		add(&models.App{ProjectID: &pid, ManagedByProject: true}) // a person's member App
		standalone := add(&models.App{Kind: models.AppKindAgent})
		agent := add(&models.App{Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject, ProjectID: &pid, ManagedByProject: true})
		require.EqualValues(t, 4, count())

		for _, a := range []*models.App{standalone, agent} {
			require.NoError(t, models.SetAgentStatus(db, a.ID, models.AgentStatusSuspended))
		}
		assert.EqualValues(t, 4, count(), "suspended agents count")

		require.NoError(t, models.SetAgentStatus(db, standalone.ID, models.AgentStatusRevoked))
		assert.EqualValues(t, 4, count(), "a standalone agent counts until it is deleted")

		require.NoError(t, models.SetAgentStatus(db, agent.ID, models.AgentStatusRevoked))
		assert.EqualValues(t, 3, count(), "a project's revoked agent does not count")
		for _, status := range []string{models.AgentStatusActive, models.AgentStatusSuspended} {
			assert.ErrorIs(t, models.SetAgentStatus(db, agent.ID, status), models.ErrAgentRevoked)
		}
		assert.EqualValues(t, 3, count())

		owned := add(&models.App{Kind: models.AppKindAgent, OwnerType: models.AppOwnerProject, ProjectID: &pid})
		require.NoError(t, models.SetAgentStatus(db, owned.ID, models.AgentStatusRevoked))
		assert.EqualValues(t, 4, count(), "an agent the project owns counts until it is deleted")
		require.NoError(t, db.Delete(&models.App{}, owned.ID).Error)

		require.NoError(t, db.Delete(&models.App{}, standalone.ID).Error)
		assert.EqualValues(t, 2, count())
	})
}
