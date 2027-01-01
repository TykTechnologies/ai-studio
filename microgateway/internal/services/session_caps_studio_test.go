package services

import (
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	studio "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Studio shows the cap of a coding session (Service.SessionCapFor), and this gateway
// holds what the session spent against it, from what the budget sync sends.
func TestSessionCapFor_AsStudioShowsIt(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // each connection has its own :memory: database
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&models.SessionCap{}))
	var all, byClass []budget.SessionCapData // as the budget sync sends them
	for _, c := range []models.SessionCap{
		{Scope: models.SessionCapProject, ScopeID: "3", Amount: 5},
		{Scope: models.SessionCapProject, ScopeID: "3", Amount: 3, AutonomyClass: models.AutonomyAutonomous},
		{Scope: models.SessionCapProject, ScopeID: "4", Amount: 0.5},
		{Scope: models.SessionCapProject, ScopeID: "4", Amount: 9, AutonomyClass: models.AutonomyAutonomous},
		{Scope: models.SessionCapProject, ScopeID: "6", Amount: 4, AutonomyClass: models.AutonomyAutonomous},
		{Scope: models.SessionCapAgentType, ScopeID: "acme_bot", Amount: 2},
		{Scope: models.SessionCapAgentType, ScopeID: "3", Amount: 1}, // no project
	} {
		c.Action = models.BudgetActionBlock
		require.NoError(t, db.Create(&c).Error)
		data := budget.SessionCapData{Scope: c.Scope, ScopeID: c.ScopeID, Amount: c.Amount, AutonomyClass: string(c.AutonomyClass)}
		if c.AutonomyClass == "" {
			all = append(all, data)
		} else {
			byClass = append(byClass, data)
		}
	}
	caps, svc := budget.NewSessionCaps(all, byClass), &studio.Service{DB: db}

	chosen := map[float64]int{}
	for _, project := range []uint{0, 3, 4, 5, 6} {
		for _, agentType := range []string{"", "acme_bot", "acme-bot", "ACME.bot", "codex", "3", "--"} {
			for _, autonomy := range []string{"", "interactive", "supervised", "autonomous", "unknown"} {
				of := budget.Session{AppID: 1, UserID: 2, ID: "s", ProjectID: project, AgentType: agentType, Autonomy: autonomy}
				shown, err := svc.SessionCapFor(t.Context(), of)
				require.NoError(t, err, "%+v", of)
				if autonomy != "autonomous" && shown != nil {
					assert.Empty(t, shown.AutonomyClass, "%+v", of)
				}
				// The session and one that an interactive session started are refused at that cap.
				for _, parent := range []string{"", "above"} {
					of.ParentID = parent
					spends := NewSessionSpends()
					if parent != "" {
						spends.Record(budget.Session{AppID: 1, UserID: 2, ID: parent, Autonomy: "interactive"}, 0.01)
					}
					if shown == nil {
						spends.Record(of, 1000)
						assert.Empty(t, spends.Reached(of, caps), "%+v", of)
						chosen[0]++
						continue
					}
					spends.Record(of, shown.Amount*0.75)
					assert.Empty(t, spends.Reached(of, caps), "%+v below %v", of, shown)
					spends.Record(of, shown.Amount*0.25)
					assert.NotEmpty(t, spends.Reached(of, caps), "%+v at %v", of, shown)
					chosen[shown.Amount]++
				}
			}
		}
	}
	// Not 9: the cap for every session in that project is lower.
	assert.ElementsMatch(t, []float64{0, 0.5, 1, 2, 3, 4, 5}, slices.Collect(maps.Keys(chosen)), "each cap that can be the lowest was chosen, and none")
}
