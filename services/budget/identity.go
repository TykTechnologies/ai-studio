package budget

import "time"

// IdentityBudgetData is one user's or agent type's budget and spend in a
// budget.sync event (models.IdentityBudget, TAS-121). Hub and edges share it.
type IdentityBudgetData struct {
	// Scope is models.IdentityBudgetUser or IdentityBudgetAgentType, and Key
	// the user id or agent type id.
	Scope string `json:"scope"`
	Key   string `json:"key"`
	// Limit is the budget per period in dollars; 0 allows nothing.
	Limit float64 `json:"limit"`
	// Usage is the spend in the period PeriodStart..PeriodEnd in dollars,
	// across Studio and every edge.
	Usage       float64   `json:"usage"`
	PeriodStart time.Time `json:"period_start"`
	PeriodEnd   time.Time `json:"period_end"`
	// Period and StartDate let an edge start the next period on its own.
	Period    PeriodKind `json:"period,omitempty"`
	StartDate *time.Time `json:"start_date,omitempty"`
	// Block is why edges must refuse it for the rest of the period (its
	// budget is spent or cannot be compared), "" when they need not. An edge
	// keeps it across a restart, when it does not know the spend yet.
	Block string `json:"block,omitempty"`
}

// IdentityBudgetScopeText is a scope in a refusal: "user weekly budget". It
// never names the user or the agent type.
func IdentityBudgetScopeText(scope string, period PeriodKind) string {
	who := "user"
	if scope != "user" {
		who = "agent type"
	}
	return who + " " + string(period.Effective()) + " budget"
}
