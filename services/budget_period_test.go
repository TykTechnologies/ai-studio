package services_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// budget_period on apps, llms and team_budgets (TAS-46): a stored period
// round-trips, a row written without one reads as "" (monthly), and an
// unknown period is refused. On SQLite and Postgres (CI: the studio suite).
func TestBudgetPeriodRoundTripAndDefault_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		svc := services.NewService(db)
		user := models.NewUser()
		user.Email = fmt.Sprintf("budget-period-%s@example.com", e)
		user.Name = "Owner"
		user.Password = "hash"
		require.NoError(t, user.Create(db))

		// Apps: set on create, kept by an update without the option,
		// changed or cleared by one with it.
		app, err := svc.CreateApp("weekly app", "", user.ID, nil, nil, nil, nil, nil, nil, services.WithAppBudgetPeriod(budget.PeriodWeekly))
		require.NoError(t, err)
		assert.Equal(t, "weekly", storedApp(t, db, app.ID).BudgetPeriod)
		_, err = svc.UpdateApp(app.ID, "weekly app", "renamed", user.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "weekly", storedApp(t, db, app.ID).BudgetPeriod, "an update without a period keeps it")
		_, err = svc.UpdateApp(app.ID, "weekly app", "", user.ID, nil, nil, nil, nil, nil, nil, services.WithAppBudgetPeriod(budget.PeriodDaily))
		require.NoError(t, err)
		assert.Equal(t, "daily", storedApp(t, db, app.ID).BudgetPeriod)
		_, err = svc.UpdateApp(app.ID, "weekly app", "", user.ID, nil, nil, nil, nil, nil, nil, services.WithAppBudgetPeriod(""))
		require.NoError(t, err)
		assert.Equal(t, "", storedApp(t, db, app.ID).BudgetPeriod)
		_, err = svc.UpdateApp(app.ID, "weekly app", "", user.ID, nil, nil, nil, nil, nil, nil, services.WithAppBudgetPeriod("Weekly"))
		assert.Error(t, err)
		_, err = svc.CreateApp("bad app", "", user.ID, nil, nil, nil, nil, nil, nil, services.WithAppBudgetPeriod("fortnightly"))
		assert.Error(t, err)

		plain, err := svc.CreateApp("plain app", "", user.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "", storedApp(t, db, plain.ID).BudgetPeriod)

		// LLMs: the option on create and update; without it an update keeps
		// the stored period.
		llm, err := svc.CreateLLM("daily llm", "", "https://api.openai.com/v1", 50, "", "", "", models.OPENAI, true, nil,
			"gpt-4o", nil, nil, nil, false, nil, nil, services.WithLLMBudgetPeriod("daily"))
		require.NoError(t, err)
		assert.Equal(t, "daily", storedLLM(t, db, llm.ID).BudgetPeriod)
		_, err = svc.UpdateLLM(llm.ID, "daily llm", "", "https://api.openai.com/v1", 50, "", "", "", models.OPENAI, true, nil,
			"gpt-4o", nil, nil, nil, "", false, nil, nil)
		require.NoError(t, err)
		assert.Equal(t, "daily", storedLLM(t, db, llm.ID).BudgetPeriod)
		_, err = svc.UpdateLLM(llm.ID, "daily llm", "", "https://api.openai.com/v1", 50, "", "", "", models.OPENAI, true, nil,
			"gpt-4o", nil, nil, nil, "", false, nil, nil, services.WithLLMBudgetPeriod("weekly"))
		require.NoError(t, err)
		assert.Equal(t, "weekly", storedLLM(t, db, llm.ID).BudgetPeriod)
		_, err = svc.UpdateLLM(llm.ID, "daily llm", "", "https://api.openai.com/v1", 50, "", "", "", models.OPENAI, true, nil,
			"gpt-4o", nil, nil, nil, "", false, nil, nil, services.WithLLMBudgetPeriod("hourly"))
		var verr *services.LLMValidationError
		assert.True(t, errors.As(err, &verr), "an unknown period is a validation error: %v", err)

		// Team budgets: the column round-trips, and a row inserted without
		// it (as older code writes one) reads as "".
		group := &models.Group{Name: fmt.Sprintf("budget period team %s", e)}
		require.NoError(t, db.Create(group).Error)
		require.NoError(t, db.Create(&models.TeamBudget{GroupID: group.ID, BudgetPeriod: "weekly", Enforcement: models.TeamBudgetAlertOnly}).Error)
		tb, err := models.GetTeamBudget(db, group.ID)
		require.NoError(t, err)
		assert.Equal(t, "weekly", tb.BudgetPeriod)
		other := &models.Group{Name: fmt.Sprintf("budget period legacy team %s", e)}
		require.NoError(t, db.Create(other).Error)
		require.NoError(t, db.Exec("INSERT INTO team_budgets (group_id, enforcement) VALUES (?, ?)", other.ID, models.TeamBudgetAlertOnly).Error)
		tb, err = models.GetTeamBudget(db, other.ID)
		require.NoError(t, err)
		assert.Equal(t, "", tb.BudgetPeriod)
		assert.Equal(t, budget.PeriodMonthly, budget.PeriodKind(tb.BudgetPeriod).Effective())

	})
}

func storedApp(t *testing.T, db *gorm.DB, id uint) models.App {
	t.Helper()
	var app models.App
	require.NoError(t, db.First(&app, id).Error)
	return app
}

func storedLLM(t *testing.T, db *gorm.DB, id uint) models.LLM {
	t.Helper()
	var llm models.LLM
	require.NoError(t, db.First(&llm, id).Error)
	return llm
}
