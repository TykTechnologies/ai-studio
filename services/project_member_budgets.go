package services

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// ApplyMemberAppBudgets gives member Apps (by App id) their budgets through
// tx (projects.Deps.ApplyMemberAppBudgets). They are written directly rather
// than through UpdateApp, whose writes do not take a transaction, so one
// failure leaves every App as it was. The App events name actorID, who made
// the change.
func (s *Service) ApplyMemberAppBudgets(_ context.Context, tx *gorm.DB, budgets map[uint]projects.MemberAppBudget, actorID uint) (func(), error) {
	if len(budgets) == 0 {
		return func() {}, nil
	}
	ids := slices.Sorted(maps.Keys(budgets))
	var apps []models.App
	if err := lockRows(tx).Select("id", "team_id", "monthly_budget").
		Where("id IN ? AND managed_by_project = ?", ids, true).Order("id").Find(&apps).Error; err != nil {
		return nil, err
	}
	if len(apps) != len(ids) {
		return nil, fmt.Errorf("%w: %d of %d Apps are not live member Apps", projects.ErrConflict, len(ids)-len(apps), len(ids))
	}
	if err := s.validateMemberAllocations(tx, apps, budgets); err != nil {
		return nil, err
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
				s.SystemEvents.EmitAppUpdated(app, id, actorID)
			}
		}
	}, nil
}

// validateMemberAllocations checks the new budgets of member Apps against
// their teams' budgets. The rule is the team budget service's.
func (s *Service) validateMemberAllocations(tx *gorm.DB, apps []models.App, budgets map[uint]projects.MemberAppBudget) error {
	if s.TeamBudget == nil {
		return nil
	}
	v, ok := s.TeamBudget.(team_budget.AllocationsValidator)
	if !ok {
		if s.TeamBudget.Enabled() {
			return errors.New("team budgets are on, but the team budget service cannot check the budgets of several Apps together")
		}
		return nil
	}
	monthly := make(map[uint]*float64, len(budgets))
	for id, b := range budgets {
		monthly[id] = b.MonthlyBudget
	}
	return v.ValidateAllocations(tx, apps, monthly)
}
