package budget

import (
	"github.com/TykTechnologies/midsommar/v2/models"
)

// A budget in log-only mode (models.BudgetModeLogOnly) never refuses: what it
// would have refused goes on and is counted (models.BudgetLogOnlyHit).

const (
	// LogOnlyEvent is the compliance event about requests that log-only budgets
	// would have refused, on Studio and on edges. Studio counts them from it.
	LogOnlyEvent = "budget.log_only"
	// LogOnlyEventScope is its filter scope, which no filter's event has.
	LogOnlyEventScope = "budget"
)

// LogOnlyHits is the metadata of a LogOnlyEvent, beside what every event of
// something in log-only mode has.
type LogOnlyHits struct {
	Scope   models.BudgetScope `json:"budget_scope"`
	ScopeID uint               `json:"budget_id"`
	// Hits is how many requests the event is about.
	Hits int64 `json:"hits"`
}

// LogOnlyChecker is implemented by budget services that apply log-only mode
// (Enterprise). Their CheckBudget passes log-only budgets over.
type LogOnlyChecker interface {
	// CheckBudgetLogOnly is CheckBudget that also returns the refusals that do
	// not refuse by themselves (Refusal.Passes): those of log-only budgets, and
	// of budgets that want a cheaper model, which CheckBudget refuses for. The
	// caller acts on them. Every budget is checked, so none of them hides one
	// that refuses.
	CheckBudgetLogOnly(app *models.App, llm *models.LLM) (passed []*Refusal, err error)
}
