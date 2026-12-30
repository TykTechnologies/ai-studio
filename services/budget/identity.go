package budget

import "time"

// TopicIdentityThreshold is the event for each alert threshold that the budget
// of a signed-in user or agent type reaches, once per period (by default 80%
// and 100%). It is published on the local bus, and so available to webhooks.
const TopicIdentityThreshold = "budget.identity.threshold"

// IdentityBudgetData is one user's or agent type's budget and spend in a
// budget.sync event (models.IdentityBudget, TAS-121). Hub and edges share it.
type IdentityBudgetData struct {
	// ID is the budget's id; 0 from an older control plane.
	ID uint `json:"id,omitempty"`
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
	// MixedCurrency says that the spend is in several currencies, so Usage
	// cannot be compared with Limit. The block is then no used up budget,
	// unless Limit is 0.
	MixedCurrency bool `json:"mixed_currency,omitempty"`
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
