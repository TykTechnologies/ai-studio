package budget

import (
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// What a budget.sync event tells edges so that their refusals are a *Refusal,
// as Studio's are. Hub and edges share it.

// BlockingBudget is the budget behind a block. A block without one is not a
// budget that is used up (its spend is in several currencies), or comes from
// an older control plane.
type BlockingBudget struct {
	// Budget, Scope, ScopeID and ResetsAt are as in Refusal.
	Budget   string             `json:"budget"`
	Scope    models.BudgetScope `json:"scope"`
	ScopeID  uint               `json:"scope_id"`
	ResetsAt time.Time          `json:"resets_at"`
	// Downgrade says that the budget is under its hard limit, so that its
	// requests may go on with a cheaper model (EdgeBudgetSettings). An older
	// edge blocks, and an older control plane never says it.
	Downgrade bool `json:"downgrade,omitempty"`
	// More are the other budgets of the App that are used up, when none of
	// them blocks.
	More []BlockingBudget `json:"more,omitempty"`
}

// EdgeSettings are the settings of budgets that change a refusal.
type EdgeSettings struct {
	// Members maps the App of each project member with a budget to the
	// member (models.ProjectMember.ID): its budget is the member's.
	Members map[uint32]uint `json:"members,omitempty"`
	// Budgets are the budgets with a mode or an action of their own; all
	// others enforce and block.
	Budgets []EdgeBudgetSettings `json:"budgets,omitempty"`
}

// EdgeBudgetSettings are the settings of one budget (models.BudgetBehaviour).
type EdgeBudgetSettings struct {
	Scope   models.BudgetScope `json:"scope"`
	ScopeID uint               `json:"scope_id"`
	Mode    string             `json:"mode,omitempty"`
	models.BudgetExhaustion
	// Limit is the amount of an App, LLM or project member budget with a mode,
	// nil without a budget. It holds over the edge's configuration, which says
	// 0 (none) for a log-only budget and may be older than the mode.
	Limit *float64 `json:"limit,omitempty"`
	// Block is why a log-only budget would refuse whatever the spend says: its
	// spend is in several currencies.
	Block string `json:"block,omitempty"`
}

// EdgeRefuser is implemented by budget and team budget services that say which
// budget blocks an App (Enterprise): EdgeBlocks with errors for texts, each a
// *Refusal when a budget is used up, or Refusals when several budgets are and
// none of them blocks by itself.
type EdgeRefuser interface {
	EdgeRefusals() (map[uint]error, error)
}
