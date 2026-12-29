package services

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// ErrInvalidBudgetBehaviour marks refused budget settings.
var ErrInvalidBudgetBehaviour = errors.New("invalid budget settings")

// budgetBehaviourTTL bounds how long a replica that missed the budget signal
// uses old settings.
const budgetBehaviourTTL = time.Minute

type budgetBehaviourKey struct {
	scope models.BudgetScope
	id    uint
}

// budgetBehaviourCache holds every budget's settings: budget services ask for
// them on each request, and few budgets have any.
type budgetBehaviourCache struct {
	mu       sync.Mutex // held while loading, so a clear is never overtaken
	rows     map[budgetBehaviourKey]models.BudgetBehaviour
	loadedAt time.Time
}

// ClearBudgetBehaviours makes the next read of budget settings load them.
func (s *Service) ClearBudgetBehaviours() {
	s.behaviours.mu.Lock()
	defer s.behaviours.mu.Unlock()
	s.behaviours.loadedAt = time.Time{}
}

// BudgetBehaviour implements budget.BehaviourSource. While the database cannot
// be read, the settings read last stay in use.
func (s *Service) BudgetBehaviour(scope models.BudgetScope, scopeID uint) (models.BudgetBehaviour, error) {
	c := &s.behaviours
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.loadedAt) >= budgetBehaviourTTL {
		var rows []models.BudgetBehaviour
		if err := s.DB.Find(&rows).Error; err != nil {
			if c.rows == nil {
				return models.BudgetBehaviour{}, err
			}
			logger.Errorf("budget settings cannot be read, the earlier ones stay in use: %v", err)
		} else {
			c.rows = make(map[budgetBehaviourKey]models.BudgetBehaviour, len(rows))
			for _, r := range rows {
				c.rows[budgetBehaviourKey{r.Scope, r.ScopeID}] = r
			}
		}
		c.loadedAt = time.Now()
	}
	b := c.rows[budgetBehaviourKey{scope, scopeID}]
	b.Thresholds = slices.Clone(b.Thresholds)
	return b, nil
}

// AppliesBudgetBehaviour reports whether this build applies the settings of
// budgets of scope.
func (s *Service) AppliesBudgetBehaviour(scope models.BudgetScope) bool {
	var ok bool
	switch scope {
	case models.BudgetScopeIdentity: // no alerts yet
	case models.BudgetScopeTeam:
		_, ok = s.TeamBudget.(budget.BehaviourAware)
	default:
		_, ok = s.Budget.(budget.BehaviourAware)
	}
	return ok
}

// GetBudgetBehaviour returns the stored settings of a budget, the zero value
// when it has none.
func (s *Service) GetBudgetBehaviour(ctx context.Context, scope models.BudgetScope, scopeID uint) (models.BudgetBehaviour, error) {
	var b models.BudgetBehaviour
	err := s.DB.WithContext(ctx).Where("scope = ? AND scope_id = ?", scope, scopeID).Take(&b).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = nil
	}
	return b, err
}

// UpdateBudgetBehaviour changes the settings of a budget: change gets the
// current ones and sets those it wants to change. The result is checked as a
// whole, also what change left alone. The caller has checked that the budget's
// object exists.
func (s *Service) UpdateBudgetBehaviour(ctx context.Context, scope models.BudgetScope, scopeID uint, change func(*models.BudgetBehaviour)) (models.BudgetBehaviour, error) {
	var b models.BudgetBehaviour
	if err := checkBudgetScope(scope, scopeID); err != nil {
		return b, err
	}
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// Two first changes at once both find the row to lock.
		first := models.BudgetBehaviour{Scope: scope, ScopeID: scopeID, BudgetExhaustion: models.BudgetExhaustion{Action: models.BudgetActionBlock}}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&first).Error; err != nil {
			return err
		}
		if err := lockRows(tx).Where("scope = ? AND scope_id = ?", scope, scopeID).Take(&b).Error; err != nil {
			return err
		}
		id, createdAt := b.ID, b.CreatedAt
		change(&b)
		b.ID, b.Scope, b.ScopeID, b.CreatedAt = id, scope, scopeID, createdAt
		if err := checkBudgetBehaviour(&b); err != nil {
			return err
		}
		return tx.Save(&b).Error
	})
	if err != nil {
		return models.BudgetBehaviour{}, err
	}
	s.budgetsChanged()
	return b, nil
}

func checkBudgetScope(scope models.BudgetScope, scopeID uint) error {
	switch scope {
	case models.BudgetScopeApp, models.BudgetScopeLLM, models.BudgetScopeTeam, models.BudgetScopeProject,
		models.BudgetScopeProjectMember, models.BudgetScopeIdentity:
	default:
		return fmt.Errorf("%w: unknown kind of budget %q", ErrInvalidBudgetBehaviour, scope)
	}
	if scopeID == 0 {
		return fmt.Errorf("%w: no budget named", ErrInvalidBudgetBehaviour)
	}
	return nil
}

// checkBudgetBehaviour checks b and puts its thresholds in order.
func checkBudgetBehaviour(b *models.BudgetBehaviour) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("%w: %s", ErrInvalidBudgetBehaviour, fmt.Sprintf(format, args...))
	}
	if n := len(b.Thresholds); n > budget.MaxAlertThresholds {
		return refuse("%d alert thresholds, at most %d are allowed", n, budget.MaxAlertThresholds)
	}
	b.Thresholds = slices.Sorted(slices.Values(b.Thresholds))
	for i, t := range b.Thresholds {
		if t < 1 || t > 100 {
			return refuse("alert threshold %d must be a whole percentage from 1 to 100", t)
		}
		if i > 0 && t == b.Thresholds[i-1] {
			return refuse("alert threshold %d is there twice", t)
		}
	}
	switch b.Mode {
	case "":
	case models.BudgetModeEnforce, models.BudgetModeLogOnly:
		if b.Scope == models.BudgetScopeTeam || b.Scope == models.BudgetScopeProject {
			return fmt.Errorf("%w: %w", ErrInvalidBudgetBehaviour, models.ErrBudgetModeScope)
		}
	default:
		return refuse("mode %q must be %s or %s", b.Mode, models.BudgetModeEnforce, models.BudgetModeLogOnly)
	}
	switch b.Action {
	case models.BudgetActionBlock, models.BudgetActionDowngrade:
	default:
		return refuse("action %q must be %s or %s", b.Action, models.BudgetActionBlock, models.BudgetActionDowngrade)
	}
	if h := b.HardLimit; h != nil && (math.IsNaN(*h) || math.IsInf(*h, 0) || *h <= 0) {
		return refuse("the hard limit must be more than 0")
	}
	return nil
}
