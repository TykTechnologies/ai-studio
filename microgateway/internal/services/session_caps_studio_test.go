package services

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	studio "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Studio shows the cap of a coding session (Service.SessionCapFor) and this
// gateway enforces it (sessionCaps.lowest), each with its own code. For the same
// settings they must choose the same cap.
func TestSessionCapFor_AsStudioShowsIt(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // each connection has its own :memory: database
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&models.SessionCap{}))
	var synced []budget.SessionCapData // as the budget sync sends them
	for _, c := range []models.SessionCap{
		{Scope: models.SessionCapProject, ScopeID: "3", Amount: 5},
		{Scope: models.SessionCapProject, ScopeID: "4", Amount: 0.5},
		{Scope: models.SessionCapAgentType, ScopeID: "acme_bot", Amount: 2},
		{Scope: models.SessionCapAgentType, ScopeID: "3", Amount: 1}, // no project
	} {
		c.Action = models.BudgetActionBlock
		require.NoError(t, db.Create(&c).Error)
		synced = append(synced, budget.SessionCapData{Scope: c.Scope, ScopeID: c.ScopeID, Amount: c.Amount})
	}
	caps, svc := newSessionCaps(synced), &studio.Service{DB: db}

	chosen := map[float64]int{}
	for _, project := range []uint{0, 3, 4, 5} {
		for _, agentType := range []string{"", "acme_bot", "acme-bot", "ACME.bot", "codex", "3", "--"} {
			name := fmt.Sprintf("project %d, agent type %q", project, agentType)
			enforced, ok := caps.lowest(budget.Session{ProjectID: project, AgentType: agentType})
			shown, err := svc.SessionCapFor(t.Context(), project, agentType)
			require.NoError(t, err, name)
			require.Equal(t, ok, shown != nil, name)
			if ok {
				assert.Equal(t, enforced, shown.Amount, name)
			}
			chosen[enforced]++
		}
	}
	assert.Len(t, chosen, 5, "each cap was chosen, and none: %v", chosen)
}
