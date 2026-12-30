package grpc

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// An edge that does not know log-only budgets would enforce one. The budget
// sync is one event for all edges, so what such an edge reads, of a sync and of
// its configuration, never has a log-only budget: it is there as no budget. The
// limit and mode are in the settings (budget.EdgeBudgetSettings), which newer
// edges put before the rest.

type budgetScopeID struct {
	scope models.BudgetScope
	id    uint
}

// edgeBudgetModes are the budget settings that edges get, by budget.
type edgeBudgetModes struct {
	settings *budget.EdgeSettings
	byBudget map[budgetScopeID]int // index in settings.Budgets
}

// readEdgeBudgetModes reads the settings that change a refusal, and which
// project member each App is of.
func readEdgeBudgetModes(db *gorm.DB) (*edgeBudgetModes, error) {
	m := &edgeBudgetModes{settings: &budget.EdgeSettings{}, byBudget: map[budgetScopeID]int{}}
	var rows []models.BudgetBehaviour
	if err := db.Where("mode <> '' OR action <> ?", models.BudgetActionBlock).Order("id").Find(&rows).Error; err != nil {
		return nil, err
	}
	// The latest membership of each App, as Studio's budget check takes it.
	var members []struct {
		AppID, MemberID uint
		Budget          *float64
	}
	if err := db.Model(&models.App{}).Joins("JOIN project_members m ON m.app_id = apps.id AND m.project_id = apps.project_id").
		Where("apps.managed_by_project = ? AND apps.monthly_budget IS NOT NULL", true).
		Select("apps.id AS app_id, MAX(m.id) AS member_id, MAX(apps.monthly_budget) AS budget").Group("apps.id").Scan(&members).Error; err != nil {
		return nil, err
	}
	limits := map[budgetScopeID]*float64{}
	if len(members) > 0 {
		m.settings.Members = make(map[uint32]uint, len(members))
	}
	for _, r := range members {
		m.settings.Members[uint32(r.AppID)] = r.MemberID
		limits[budgetScopeID{models.BudgetScopeProjectMember, r.MemberID}] = r.Budget
	}
	if err := readModeLimits(db, rows, limits); err != nil {
		return nil, err
	}
	for _, r := range rows {
		k := budgetScopeID{r.Scope, r.ScopeID}
		set := budget.EdgeBudgetSettings{Scope: r.Scope, ScopeID: r.ScopeID, Mode: r.Mode, BudgetExhaustion: r.BudgetExhaustion}
		if r.Mode != "" {
			set.Limit = limits[k]
		}
		if r.Mode == models.BudgetModeEnforce && r.Action == models.BudgetActionBlock && set.Limit == nil {
			continue // the default
		}
		m.byBudget[k] = len(m.settings.Budgets)
		m.settings.Budgets = append(m.settings.Budgets, set)
	}
	return m, nil
}

// readModeLimits adds the amounts of the App and LLM budgets that have a mode.
func readModeLimits(db *gorm.DB, rows []models.BudgetBehaviour, limits map[budgetScopeID]*float64) error {
	for scope, model := range map[models.BudgetScope]any{models.BudgetScopeApp: &models.App{}, models.BudgetScopeLLM: &models.LLM{}} {
		var ids []uint
		for _, r := range rows {
			if r.Scope == scope && r.Mode != "" {
				ids = append(ids, r.ScopeID)
			}
		}
		for len(ids) > 0 {
			n := min(len(ids), 500)
			var amounts []struct {
				ID            uint
				MonthlyBudget *float64
			}
			if err := db.Model(model).Select("id", "monthly_budget").Where("id IN ?", ids[:n]).Scan(&amounts).Error; err != nil {
				return err
			}
			for _, a := range amounts {
				limits[budgetScopeID{scope, a.ID}] = a.MonthlyBudget
			}
			ids = ids[n:]
		}
	}
	return nil
}

// of returns the settings of a budget, nil when it has none.
func (m *edgeBudgetModes) of(scope models.BudgetScope, id uint) *budget.EdgeBudgetSettings {
	i, ok := m.byBudget[budgetScopeID{scope, id}]
	if !ok {
		return nil
	}
	return &m.settings.Budgets[i]
}

// ofApp is of for an App's own budget: that of a project member's App is the
// member's.
func (m *edgeBudgetModes) ofApp(appID uint) *budget.EdgeBudgetSettings {
	if member, ok := m.settings.Members[uint32(appID)]; ok {
		return m.of(models.BudgetScopeProjectMember, member)
	}
	return m.of(models.BudgetScopeApp, appID)
}

// configured returns the budget of an App or LLM as its configuration on edges
// has it: 0, none, in log-only mode.
func configured(amount float64, set *budget.EdgeBudgetSettings) float64 {
	if set != nil && set.Mode == models.BudgetModeLogOnly {
		return 0
	}
	return amount
}

// appBudgetLogOnly reports whether the App's own budget is in log-only mode.
func appBudgetLogOnly(db *gorm.DB, app *models.App) (bool, error) {
	q := db.Model(&models.BudgetBehaviour{}).Where("mode = ?", models.BudgetModeLogOnly)
	if app.ManagedByProject {
		q = q.Where("scope = ? AND scope_id = (SELECT MAX(id) FROM project_members WHERE app_id = ? AND project_id = ?)",
			models.BudgetScopeProjectMember, app.ID, app.ProjectID)
	} else {
		q = q.Where("scope = ? AND scope_id = ?", models.BudgetScopeApp, app.ID)
	}
	var n int64
	err := q.Count(&n).Error
	return n > 0, err
}

// ownBudget reports whether b is an App's own, not that of its team or project.
func ownBudget(b budget.BlockingBudget) bool {
	return b.Scope == models.BudgetScopeApp || b.Scope == models.BudgetScopeProjectMember
}

// dropOwnBlocks takes the Apps out of the blocks whose own budget blocks them
// in log-only mode; those of a team or project stay.
func (m *edgeBudgetModes) dropOwnBlocks(blocks map[uint32]string, budgets map[uint32]budget.BlockingBudget) {
	for id, b := range budgets {
		if set := m.ofApp(uint(id)); ownBudget(b) && set != nil && set.Mode == models.BudgetModeLogOnly {
			delete(blocks, id)
			delete(budgets, id)
		}
	}
}

// splitIdentity takes the log-only budgets out of all.
func (m *edgeBudgetModes) splitIdentity(all []budget.IdentityBudgetData) (enforced, logOnly []budget.IdentityBudgetData) {
	for _, b := range all {
		if set := m.of(models.BudgetScopeIdentity, b.ID); set != nil && set.Mode == models.BudgetModeLogOnly {
			logOnly = append(logOnly, b)
		} else {
			enforced = append(enforced, b)
		}
	}
	return enforced, logOnly
}
