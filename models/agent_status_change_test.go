package models_test

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Of concurrent callers of ChangeAgentStatus one makes the change, and a
// revocation that lands between another caller's read and write stays.
func TestChangeAgentStatus_Concurrent_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		owner := &models.User{Email: "owner@example.com", Name: "Owner"}
		require.NoError(t, db.Create(owner).Error)
		for range 10 {
			agent := &models.App{Name: "bot", UserID: owner.ID, Kind: models.AppKindAgent}
			require.NoError(t, agent.Create(db))
			var changed atomic.Int32
			for _, err := range pgtest.Concurrently(6, func(int) error {
				prev, err := models.ChangeAgentStatus(db, agent.ID, models.AgentStatusSuspended)
				if err == nil && prev != models.AgentStatusSuspended && prev != "" {
					changed.Add(1)
				}
				return err
			}) {
				assert.NoError(t, err)
			}
			assert.EqualValues(t, 1, changed.Load())

			statuses := []string{models.AgentStatusRevoked, models.AgentStatusActive, models.AgentStatusSuspended}
			errs := pgtest.Concurrently(len(statuses), func(i int) error {
				_, err := models.ChangeAgentStatus(db, agent.ID, statuses[i])
				return err
			})
			require.NoError(t, errs[0], "the revocation") // the others may come after it, and be refused
			require.NoError(t, db.First(agent, agent.ID).Error)
			assert.Equal(t, models.AgentStatusRevoked, agent.AgentStatus)
		}
	})
}
