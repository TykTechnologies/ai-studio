// internal/services/budget_adapter.go
package services

import (
	"context"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// BudgetServiceAdapter adapts our DatabaseBudgetService to implement services.BudgetServiceInterface
type BudgetServiceAdapter struct {
	budgetService BudgetServiceInterface
	gatewayService GatewayServiceInterface
}

// NewBudgetServiceAdapter creates a new adapter that implements services.BudgetServiceInterface
func NewBudgetServiceAdapter(
	budgetService BudgetServiceInterface,
	gatewayService GatewayServiceInterface,
) services.BudgetServiceInterface {
	return &BudgetServiceAdapter{
		budgetService:  budgetService,
		gatewayService: gatewayService,
	}
}

// budgetStatusChecker is implemented by budget services that can return the
// current spend and limit from the check itself.
type budgetStatusChecker interface {
	CheckBudgetStatus(appID uint, llmID *uint, estimatedCost float64) (usage, limit float64, err error)
}

// CheckBudget validates if the request is within budget limits
func (a *BudgetServiceAdapter) CheckBudget(app *models.App, llm *models.LLM) (float64, float64, error) {
	// Convert models to internal format and check budget
	var llmID *uint
	if llm != nil {
		llmID = &llm.ID
	}

	// A service that reports spend with its check answers in one pass; the
	// generic path below reads the app and its usage twice per request.
	if sc, ok := a.budgetService.(budgetStatusChecker); ok {
		return sc.CheckBudgetStatus(app.ID, llmID, 0.0)
	}

	err := a.budgetService.CheckBudget(app.ID, llmID, 0.0) // We'll estimate cost as 0 for pre-check
	if err != nil {
		return 0, 0, err
	}

	// Get budget status to return current usage and limits
	status, err := a.budgetService.GetBudgetStatus(app.ID, llmID)
	if err != nil {
		return 0, 0, err
	}

	// Handle nil status (Community Edition returns nil)
	if status == nil {
		return 0, 0, nil // No budget enforcement in CE
	}

	// Return current usage and budget limit
	currentUsage := status.CurrentUsage
	budgetLimit := status.MonthlyBudget

	return currentUsage, budgetLimit, nil
}

// CheckBudgetLogOnly implements budget.LogOnlyChecker.
func (a *BudgetServiceAdapter) CheckBudgetLogOnly(app *models.App, llm *models.LLM) ([]*budget.Refusal, error) {
	c, ok := a.budgetService.(interface {
		CheckBudgetLogOnly(appID uint, llmID *uint) ([]*budget.Refusal, error)
	})
	if !ok {
		_, _, err := a.CheckBudget(app, llm)
		return nil, err
	}
	var llmID *uint
	if llm != nil {
		llmID = &llm.ID
	}
	return c.CheckBudgetLogOnly(app.ID, llmID)
}

// AnyBudgetDowngrades implements budget.DowngradeSource.
func (a *BudgetServiceAdapter) AnyBudgetDowngrades() bool {
	s, ok := a.budgetService.(budget.DowngradeSource)
	return ok && s.AnyBudgetDowngrades()
}

// identityBudgetService is implemented by budget services that enforce
// budgets per signed-in user and per agent type (Enterprise).
type identityBudgetService interface {
	CheckIdentityBudget(userID uint, agentType string) error
	RecordIdentityUsage(userID uint, agentType string, dollars float64)
}

// CheckIdentityBudget implements the proxy's IdentityBudgetChecker; a
// service without identity budgets allows every request.
func (a *BudgetServiceAdapter) CheckIdentityBudget(userID uint, agentType string) error {
	if s, ok := a.budgetService.(identityBudgetService); ok {
		return s.CheckIdentityBudget(userID, agentType)
	}
	return nil
}

// CheckIdentityBudgetLogOnly implements the proxy's IdentityLogOnlyChecker.
func (a *BudgetServiceAdapter) CheckIdentityBudgetLogOnly(userID uint, agentType string) ([]*budget.Refusal, error) {
	if s, ok := a.budgetService.(interface {
		CheckIdentityBudgetLogOnly(userID uint, agentType string) ([]*budget.Refusal, error)
	}); ok {
		return s.CheckIdentityBudgetLogOnly(userID, agentType)
	}
	return nil, a.CheckIdentityBudget(userID, agentType)
}

// sessionCapService is implemented by budget services that cap the spend of
// coding sessions (Enterprise).
type sessionCapService interface {
	CheckSessionCap(ctx context.Context, of budget.Session) ([]*budget.Refusal, error)
	RecordSessionUsage(of budget.Session, dollars float64)
}

// CheckSessionCap implements the proxy's SessionCapChecker.
func (a *BudgetServiceAdapter) CheckSessionCap(ctx context.Context, of budget.Session) ([]*budget.Refusal, error) {
	if s, ok := a.budgetService.(sessionCapService); ok {
		return s.CheckSessionCap(ctx, of)
	}
	return nil, nil
}

// AnalyzeBudgetUsage analyzes budget usage for an app and LLM combination
func (a *BudgetServiceAdapter) AnalyzeBudgetUsage(app *models.App, llm *models.LLM) {
	// This is typically called asynchronously to update budget metrics
	// For now, we'll just log that analysis was requested
	
	var llmID *uint
	if llm != nil {
		llmID = &llm.ID
	}

	// We could trigger a background analysis here, but for simplicity
	// we'll just ensure the budget status is up to date
	_, err := a.budgetService.GetBudgetStatus(app.ID, llmID)
	if err != nil {
		// Log error but don't fail since this is analysis, not blocking validation
		fmt.Printf("Budget analysis failed for app %d, llm %v: %v\n", app.ID, llmID, err)
	}
}