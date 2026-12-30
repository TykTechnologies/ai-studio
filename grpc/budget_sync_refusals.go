package grpc

import (
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// edgeRefusals returns the Apps edges must refuse, and the budget behind each
// refusal when src knows it (budget.EdgeRefuser).
func edgeRefusals(src EdgeBudgetSource) (map[uint32]string, map[uint32]budget.BlockingBudget, error) {
	blocks, budgets := map[uint32]string{}, map[uint32]budget.BlockingBudget{}
	refuser, ok := src.(budget.EdgeRefuser)
	if !ok {
		found, err := src.EdgeBlocks()
		for id, reason := range found {
			blocks[uint32(id)] = reason
		}
		return blocks, budgets, err
	}
	found, err := refuser.EdgeRefusals()
	for id, refusal := range found {
		blocks[uint32(id)] = refusal.Error()
		var r *budget.Refusal
		if errors.As(refusal, &r) {
			budgets[uint32(id)] = budget.BlockingBudget{Budget: r.Budget, Scope: r.Scope, ScopeID: r.ScopeID, ResetsAt: r.ResetsAt}
		}
	}
	return blocks, budgets, err
}

// edgeSettings returns the settings of budgets that change a refusal.
func (s *BudgetSyncService) edgeSettings() (*budget.EdgeSettings, error) {
	out := &budget.EdgeSettings{}
	var rows []models.BudgetBehaviour
	if err := s.db.Where("mode <> '' OR action <> ?", models.BudgetActionBlock).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	for _, r := range rows {
		if r.Mode == models.BudgetModeEnforce && r.Action == models.BudgetActionBlock {
			continue // the default
		}
		out.Budgets = append(out.Budgets, budget.EdgeBudgetSettings{Scope: r.Scope, ScopeID: r.ScopeID, Mode: r.Mode, BudgetExhaustion: r.BudgetExhaustion})
	}
	// The latest membership of each App, as Studio's budget check takes it.
	var members []struct{ AppID, MemberID uint }
	if err := s.db.Model(&models.App{}).Joins("JOIN project_members m ON m.app_id = apps.id AND m.project_id = apps.project_id").
		Where("apps.managed_by_project = ? AND apps.monthly_budget IS NOT NULL", true).
		Select("apps.id AS app_id, MAX(m.id) AS member_id").Group("apps.id").Scan(&members).Error; err != nil {
		return nil, err
	}
	if len(members) > 0 {
		out.Members = make(map[uint32]uint, len(members))
		for _, m := range members {
			out.Members[uint32(m.AppID)] = m.MemberID
		}
	}
	return out, nil
}

// SetIdentityAlerts has the leader hand every budget per signed-in user and
// agent type with its spend to raise, which raises the alerts due. raise runs
// outside the sync, one call at a time.
func (s *BudgetSyncService) SetIdentityAlerts(raise func([]budget.IdentityBudgetData)) {
	s.identityAlerts.Store(&raise)
}

func (s *BudgetSyncService) raiseIdentityAlerts(all []budget.IdentityBudgetData) {
	raise := s.identityAlerts.Load()
	if raise == nil || len(all) == 0 || !s.identityAlerting.CompareAndSwap(false, true) {
		return // the next sync has them again
	}
	safe.Go("identity budget alerts", func() {
		defer s.identityAlerting.Store(false)
		(*raise)(all)
	})
}

// nextPeriod is the start of the period after the one that ends at end, its
// last second.
func nextPeriod(end time.Time) time.Time { return end.Add(time.Second) }
