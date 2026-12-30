package services

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// maxLogOnlyHits is the most one event counts for: more than a gateway serves
// in the time an event covers, so that a wrong number cannot break the count.
const maxLogOnlyHits = 100_000_000

// CountLogOnlyBudgetHits adds the stored events of log-only budgets, Studio's
// own and those of edges, to models.BudgetLogOnlyHit. It never panics into the
// caller, the analytics writer.
func (s *Service) CountLogOnlyBudgetHits(events []*models.ComplianceEvent) {
	safe.Call("budget_log_only_hits", func() {
		for _, ev := range events {
			// A filter chooses its events' types, never their scope.
			if ev == nil || ev.EventType != budget.LogOnlyEvent || ev.FilterScope != budget.LogOnlyEventScope {
				continue
			}
			if err := s.countLogOnlyBudgetHit(ev); err != nil {
				logger.Errorf("budget hits in log-only mode: compliance event %d is not counted: %v", ev.ID, err)
			}
		}
	})
}

func (s *Service) countLogOnlyBudgetHit(ev *models.ComplianceEvent) error {
	var hits budget.LogOnlyHits
	if err := json.Unmarshal([]byte(ev.Metadata), &hits); err != nil {
		return err
	}
	if hits.Hits < 1 || hits.ScopeID == 0 {
		return errors.New("it names no budget or no hits")
	}
	at := ev.TimeStamp
	if now := time.Now(); at.IsZero() || at.After(now) {
		at = now
	}
	start, err := s.logOnlyPeriodStart(context.Background(), hits.Scope, hits.ScopeID, at)
	if err != nil {
		return err
	}
	at = at.UTC()
	return s.DB.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "scope"}, {Name: "scope_id"}, {Name: "period_start"}},
		DoUpdates: clause.Assignments(map[string]any{
			"count":         gorm.Expr("budget_log_only_hits.count + excluded.count"),
			"first_seen_at": gorm.Expr("CASE WHEN excluded.first_seen_at < budget_log_only_hits.first_seen_at THEN excluded.first_seen_at ELSE budget_log_only_hits.first_seen_at END"),
			"last_seen_at":  gorm.Expr("CASE WHEN excluded.last_seen_at > budget_log_only_hits.last_seen_at THEN excluded.last_seen_at ELSE budget_log_only_hits.last_seen_at END"),
		}),
	}).Create(&models.BudgetLogOnlyHit{
		Scope: hits.Scope, ScopeID: hits.ScopeID, PeriodStart: start,
		Count: min(hits.Hits, maxLogOnlyHits), FirstSeenAt: at, LastSeenAt: at,
	}).Error
}

// logOnlyPeriodStart is the start of the budget's period at a time, as the
// budget sync has it.
func (s *Service) logOnlyPeriodStart(ctx context.Context, scope models.BudgetScope, id uint, at time.Time) (time.Time, error) {
	db := s.DB.WithContext(ctx)
	var q *gorm.DB
	switch scope {
	case models.BudgetScopeApp:
		q = db.Model(&models.App{}).Where("id = ?", id)
	case models.BudgetScopeProjectMember:
		q = db.Model(&models.App{}).Where("id = (SELECT app_id FROM project_members WHERE id = ?)", id)
	case models.BudgetScopeLLM:
		q = db.Model(&models.LLM{}).Where("id = ?", id)
	case models.BudgetScopeIdentity:
		q = db.Model(&models.IdentityBudget{}).Where("id = ?", id)
	default:
		return time.Time{}, errors.New("a budget of this kind has no log-only mode")
	}
	var b struct {
		BudgetPeriod    string
		BudgetStartDate *time.Time
	}
	if err := q.Select("budget_period", "budget_start_date").Take(&b).Error; err != nil {
		return time.Time{}, err
	}
	start, _ := budget.SyncPeriod(budget.PeriodKind(b.BudgetPeriod), b.BudgetStartDate, at.Local())
	return start.UTC(), nil
}

// LogOnlyBudgetHits returns the hits of a budget in its current period, nil
// when there are none.
func (s *Service) LogOnlyBudgetHits(ctx context.Context, scope models.BudgetScope, id uint) (*models.BudgetLogOnlyHit, error) {
	start, err := s.logOnlyPeriodStart(ctx, scope, id, time.Now())
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil // such as a project member without an App
	}
	if err != nil {
		return nil, err
	}
	var hit models.BudgetLogOnlyHit
	err = s.DB.WithContext(ctx).Where("scope = ? AND scope_id = ? AND period_start = ?", scope, id, start).Take(&hit).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &hit, err
}

// AppliesBudgetLogOnly reports whether a budget of scope can be put in
// log-only mode: teams and projects have an enforcement setting instead, and
// a build that would go on refusing must not offer the mode. Edges go on when
// the budget service does not say which budget a block is of (EdgeRefuser):
// the budget sync cannot take out those of a log-only budget.
func (s *Service) AppliesBudgetLogOnly(scope models.BudgetScope) bool {
	if scope == models.BudgetScopeTeam || scope == models.BudgetScopeProject {
		return false
	}
	_, checks := s.Budget.(budget.LogOnlyChecker)
	_, refuses := s.Budget.(budget.EdgeRefuser)
	return checks && refuses
}

// budgetModeChanged makes the configuration of edges out of date: an App or
// LLM has its budget there only while it is enforced. Identity budgets are not
// in the configuration.
func (s *Service) budgetModeChanged(ctx context.Context, scope models.BudgetScope, id uint) {
	if s.SystemEvents == nil {
		return
	}
	var err error
	switch scope {
	case models.BudgetScopeLLM:
		var llm *models.LLM
		if llm, err = s.GetLLMByID(id); err == nil {
			s.SystemEvents.EmitLLMUpdated(llm, id, 0)
		}
	case models.BudgetScopeApp, models.BudgetScopeProjectMember:
		apps := []uint{id}
		if scope == models.BudgetScopeProjectMember {
			apps = nil
			err = s.DB.WithContext(ctx).Model(&models.ProjectMember{}).Where("id = ? AND app_id IS NOT NULL", id).Pluck("app_id", &apps).Error
		}
		for _, appID := range apps {
			var app *models.App
			if app, err = s.GetAppByID(appID); err == nil {
				s.SystemEvents.EmitAppUpdated(app, appID, 0)
			}
		}
	}
	if err != nil {
		logger.Errorf("budget mode of %s %d: Microgateways are not marked as out of date: %v", scope, id, err)
	}
}
