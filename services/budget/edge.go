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
	Budget   string             `json:"budget" gorm:"size:64"`
	Scope    models.BudgetScope `json:"scope" gorm:"size:16"`
	ScopeID  uint               `json:"scope_id"`
	ResetsAt time.Time          `json:"resets_at"`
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
}

// EdgeRefuser is implemented by budget and team budget services that say which
// budget blocks an App (Enterprise): EdgeBlocks with errors for texts, each a
// *Refusal when a budget is used up.
type EdgeRefuser interface {
	EdgeRefusals() (map[uint]error, error)
}
