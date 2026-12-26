package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ApplyMemberAppBudgets gives member Apps (by App id) their budgets through
// tx (projects.Deps.ApplyMemberAppBudgets). They are written directly rather
// than through UpdateApp, whose writes do not take a transaction, so one
// failure leaves every App as it was.
func (s *Service) ApplyMemberAppBudgets(_ context.Context, tx *gorm.DB, budgets map[uint]projects.MemberAppBudget) (func(), error) {
	if len(budgets) == 0 {
		return func() {}, nil
	}
	ids := slices.Sorted(maps.Keys(budgets))
	var apps []models.App
	if err := forUpdate(tx).Select("id", "team_id", "monthly_budget").
		Where("id IN ? AND managed_by_project = ?", ids, true).Order("id").Find(&apps).Error; err != nil {
		return nil, err
	}
	if len(apps) != len(ids) {
		return nil, fmt.Errorf("%w: %d of %d Apps are not live member Apps", projects.ErrConflict, len(ids)-len(apps), len(ids))
	}
	if s.TeamBudget != nil {
		if err := checkTeamAllocations(tx, apps, budgets); err != nil {
			return nil, err
		}
	}
	now := time.Now()
	for _, id := range ids {
		b := budgets[id]
		period, err := budget.ParsePeriodKind(b.Period)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", projects.ErrValidation, err)
		}
		columns := map[string]interface{}{"monthly_budget": b.MonthlyBudget, "budget_period": string(period), "updated_at": now}
		if b.StartDate != nil {
			columns["budget_start_date"] = *b.StartDate
		}
		if err := tx.Model(&models.App{}).Where("id = ?", id).UpdateColumns(columns).Error; err != nil {
			return nil, err
		}
	}
	return func() {
		s.budgetsChanged()
		if s.SystemEvents == nil {
			return
		}
		for _, id := range ids {
			if app, err := s.GetAppByID(id); err == nil {
				s.SystemEvents.EmitAppUpdated(app, id, app.UserID)
			}
		}
	}, nil
}

// checkTeamAllocations refuses (team_budget.ErrAllocationExceedsPool) budgets
// that raise the allocation of any of the apps, unless what all Apps of its
// team are then allocated fits the team's budget. As for a single App, one
// that is only lowered or kept always fits.
func checkTeamAllocations(tx *gorm.DB, apps []models.App, budgets map[uint]projects.MemberAppBudget) error {
	settings, err := models.GetTeamBudgetSettings(tx)
	if err != nil || !settings.Enabled {
		return err
	}
	const epsilon = 1e-9                                     // float noise
	raised, change := map[uint]float64{}, map[uint]float64{} // by team
	for _, app := range apps {
		if app.TeamID == nil {
			continue
		}
		diff := allocationOf(budgets[app.ID].MonthlyBudget) - allocationOf(app.MonthlyBudget)
		change[*app.TeamID] += diff
		if diff > epsilon {
			raised[*app.TeamID] += diff
		}
	}
	for _, teamID := range slices.Sorted(maps.Keys(raised)) {
		// Locked, so that two projects cannot both take what is left.
		tb, err := models.GetTeamBudget(forUpdate(tx), teamID)
		if err != nil {
			return err
		}
		if !tb.IsManaged() {
			continue
		}
		var allocated float64
		if err := tx.Model(&models.App{}).Where("team_id = ? AND monthly_budget > 0", teamID).
			Select("COALESCE(SUM(monthly_budget), 0)").Scan(&allocated).Error; err != nil {
			return err
		}
		if allocated+change[teamID] <= *tb.MonthlyBudget+epsilon {
			continue
		}
		var team models.Group
		if err := tx.Select("id", "name").First(&team, teamID).Error; err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return fmt.Errorf("%w: requested %.2f more, %.2f of the budget of team %q is unallocated",
			team_budget.ErrAllocationExceedsPool, raised[teamID], math.Max(0, *tb.MonthlyBudget-allocated), team.Name)
	}
	return nil
}

// allocationOf is what an App budget takes of its team's: an App with no
// limit takes nothing.
func allocationOf(monthlyBudget *float64) float64 {
	if monthlyBudget == nil {
		return 0
	}
	return math.Max(0, *monthlyBudget)
}

// forUpdate locks the rows read through it. SQLite, which knows no such lock,
// has one writer at a time.
func forUpdate(tx *gorm.DB) *gorm.DB {
	if tx.Dialector.Name() != "postgres" {
		return tx
	}
	return tx.Clauses(clause.Locking{Strength: "UPDATE"})
}
