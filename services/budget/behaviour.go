package budget

import (
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// MaxAlertThresholds is how many alert thresholds one budget may have.
const MaxAlertThresholds = 10

// DefaultAlertThresholds returns the percentages at which a budget without
// thresholds of its own alerts.
func DefaultAlertThresholds() []int { return []int{80, 100} }

// AlertThresholds returns the percentages at which a budget with these
// settings alerts, in ascending order.
func AlertThresholds(b models.BudgetBehaviour) []int {
	if len(b.Thresholds) == 0 {
		return DefaultAlertThresholds()
	}
	return slices.Sorted(slices.Values(b.Thresholds))
}

// BehaviourSource gives budget services the settings of a budget
// (models.BudgetBehaviour). services.Service is one.
type BehaviourSource interface {
	// BudgetBehaviour returns the settings of a budget, cached. A budget
	// without settings gets the zero value, which means the defaults. An error
	// means that the settings are not known: alert at the defaults and enforce.
	// The source has logged it. Do not call it inside a transaction, it may
	// read the database.
	BudgetBehaviour(scope models.BudgetScope, scopeID uint) (models.BudgetBehaviour, error)
}

// BehaviourAware is implemented by budget and team budget services that apply
// budget settings (Enterprise). The community stubs do not.
type BehaviourAware interface {
	SetBehaviourSource(BehaviourSource)
}

// Refusal is the error of a CheckBudget that found a budget used up. It reads
// as Err; errors.As gives the details.
type Refusal struct {
	// Budget says which budget it is, such as "team weekly budget". It has no
	// names of teams, projects or users.
	Budget  string
	Scope   models.BudgetScope
	ScopeID uint
	// SessionCap names a session cap (SessionCapData.Name), which has no Scope
	// and ScopeID.
	SessionCap string
	// ResetsAt is when the budget's next period starts.
	ResetsAt time.Time
	// Mode and BudgetExhaustion are the budget's settings, "" for the
	// defaults, with the action that applies at its spend (Exhausted). A
	// service only passes them on; its caller acts on them.
	Mode string
	models.BudgetExhaustion
	Err error
}

func (r *Refusal) Error() string { return r.Err.Error() }

func (r *Refusal) Unwrap() error { return r.Err }
