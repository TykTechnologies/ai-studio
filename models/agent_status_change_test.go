package models_test

import (
	"sync"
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
			var wg sync.WaitGroup
			for range 6 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if prev, err := models.ChangeAgentStatus(db, agent.ID, models.AgentStatusSuspended); err == nil && prev != models.AgentStatusSuspended && prev != "" {
						changed.Add(1)
					}
				}()
			}
			wg.Wait()
			assert.EqualValues(t, 1, changed.Load())

			for _, status := range []string{models.AgentStatusRevoked, models.AgentStatusActive, models.AgentStatusSuspended} {
				wg.Add(1)
				go func() { defer wg.Done(); _, _ = models.ChangeAgentStatus(db, agent.ID, status) }()
			}
			wg.Wait()
			require.NoError(t, db.First(agent, agent.ID).Error)
			assert.Equal(t, models.AgentStatusRevoked, agent.AgentStatus)
		}
	})
}
