package services

import (
	"context"
	"math"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

func TestSessionCaps_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, _ pgtest.Engine, db *gorm.DB) {
		require.NoError(t, models.InitModels(db))
		s, ctx := &Service{DB: db}, context.Background()
		p := &models.Project{Name: "P", BudgetCode: "P-1"}
		require.NoError(t, db.Create(p).Error)
		project := strconv.FormatUint(uint64(p.ID), 10)
		amounts := func(scope, id string) []float64 {
			t.Helper()
			caps, err := s.SessionCaps(ctx, scope, id)
			require.NoError(t, err)
			got := []float64{}
			for _, c := range caps {
				assert.Equal(t, models.BudgetActionBlock, c.Action)
				got = append(got, c.Amount)
			}
			return got
		}

		_, after, err := s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{{Amount: 5}})
		require.NoError(t, err)
		require.Len(t, after, 1)
		_, _, err = s.SetSessionCaps(ctx, models.SessionCapAgentType, "codex", []models.SessionCap{{Amount: 3}})
		require.NoError(t, err)

		for _, amount := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
			_, _, err := s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{{Amount: amount}})
			assert.ErrorIs(t, err, models.ErrSessionCap, "%v", amount)
			err = db.Create(&models.SessionCap{Scope: models.SessionCapProject, ScopeID: "77", Amount: amount}).Error
			assert.ErrorIs(t, err, models.ErrSessionCap, "%v, written past the service", amount)
		}
		assert.Equal(t, []float64{5}, amounts(models.SessionCapProject, project))
		assert.Equal(t, []float64{3}, amounts(models.SessionCapAgentType, "codex"))
		for scope, id := range map[string]string{models.SessionCapProject: "9999", models.SessionCapAgentType: "nope"} {
			_, _, err := s.SetSessionCaps(ctx, scope, id, []models.SessionCap{{Amount: 1}})
			assert.ErrorIs(t, err, ErrSessionCapTarget, scope)
		}

		before, after, err := s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{{Amount: 2}})
		require.NoError(t, err)
		assert.Equal(t, 5.0, before[0].Amount)
		assert.Equal(t, 2.0, after[0].Amount)
		assert.Equal(t, []float64{2}, amounts(models.SessionCapProject, project))
		for name, caps := range map[string][]models.SessionCap{
			"two caps":                    {{Amount: 1}, {Amount: 2}},
			"two for autonomous sessions": {{Amount: 1, AutonomyClass: models.AutonomyAutonomous}, {Amount: 2, AutonomyClass: models.AutonomyAutonomous}},
			"one for another class":       {{Amount: 9, AutonomyClass: models.AutonomyInteractive}},
		} {
			_, _, err := s.SetSessionCaps(ctx, models.SessionCapProject, project, caps)
			assert.ErrorIs(t, err, models.ErrSessionCap, name)
		}

		// Autonomous sessions can have one of their own, with or without the other.
		autonomous := models.SessionCap{Amount: 1, AutonomyClass: models.AutonomyAutonomous}
		_, after, err = s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{autonomous, {Amount: 2}})
		require.NoError(t, err)
		require.Len(t, after, 2)
		assert.Equal(t, []models.Autonomy{"", models.AutonomyAutonomous}, []models.Autonomy{after[0].AutonomyClass, after[1].AutonomyClass}, "the one for every session first")
		assert.Equal(t, models.JSONMap{"any": 2.0, "autonomous": 1.0}, models.NewSessionCapSet(after).SessionCaps, "the audit record has both")
		_, after, err = s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{autonomous})
		require.NoError(t, err)
		require.Len(t, after, 1)
		assert.Equal(t, models.AutonomyAutonomous, after[0].AutonomyClass)

		// Two administrators at once: one cap stands, and no error.
		var wg sync.WaitGroup
		for i := range 6 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _, err := s.SetSessionCaps(ctx, models.SessionCapProject, project, []models.SessionCap{{Amount: float64(i + 1)}})
				assert.NoError(t, err)
			}()
		}
		wg.Wait()
		assert.Len(t, amounts(models.SessionCapProject, project), 1)

		// Caps go with their project or agent type.
		require.NoError(t, db.Delete(p).Error)
		assert.Empty(t, amounts(models.SessionCapProject, project))
		types := NewAgentTypeService(db, nil)
		name := "Acme"
		_, err = types.Create("acme_bot", AgentTypeInput{Name: &name}, 1)
		require.NoError(t, err)
		_, _, err = s.SetSessionCaps(ctx, models.SessionCapAgentType, "acme_bot", []models.SessionCap{{Amount: 1}})
		require.NoError(t, err)
		require.NoError(t, types.Delete("acme_bot", 1))
		assert.Empty(t, amounts(models.SessionCapAgentType, "acme_bot"))
		assert.Len(t, amounts(models.SessionCapAgentType, "codex"), 1)

		// One with a cap is not dropped for not being seen.
		old := time.Now().Add(-2 * models.DiscoveredAgentTypeRetention)
		for _, id := range []string{"capped", "unused"} {
			require.NoError(t, db.Create(&models.CatalogAgentType{ID: id, Name: id, Kind: models.AgentTypeKindCodingAgent, Status: models.AgentTypeStatusDiscovered, LastSeenAt: &old}).Error)
		}
		_, _, err = s.SetSessionCaps(ctx, models.SessionCapAgentType, "capped", []models.SessionCap{{Amount: 1}})
		require.NoError(t, err)
		n, err := models.PurgeDiscoveredAgentTypes(db, time.Now())
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		_, err = types.Get("capped")
		assert.NoError(t, err)
	})
}

func TestSessionCaps_Downgrade(t *testing.T) {
	db := pgtest.OpenSQLite(t)
	s, ctx := NewService(db), context.Background()
	p := &models.Project{Name: "P", BudgetCode: "P-1"}
	require.NoError(t, db.Create(p).Error)
	id := strconv.FormatUint(uint64(p.ID), 10)
	set := func(limit float64) ([]models.SessionCap, error) {
		_, after, err := s.SetSessionCaps(ctx, models.SessionCapProject, id, []models.SessionCap{{Amount: 5,
			BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionDowngrade, Model: "small", HardLimit: &limit}}})
		return after, err
	}
	_, err := set(5)
	assert.ErrorIs(t, err, models.ErrSessionCap)
	after, err := set(6)
	require.NoError(t, err)
	require.Len(t, after, 1)
	assert.Equal(t, "small", after[0].Model)
	six := 6.0
	assert.Equal(t, models.JSONMap{"any": map[string]any{"amount": 5.0, "action": "downgrade", "model": "small", "hard_limit": &six}},
		models.NewSessionCapSet(after).SessionCaps)
}
