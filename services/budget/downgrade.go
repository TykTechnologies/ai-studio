package budget

import (
	"errors"
	"math"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A budget with the downgrade action (models.BudgetActionDowngrade) has two
// amounts. From the first one, its requests go on with a cheaper model; from the
// second one, the hard limit, they are refused. A budget service says which it is
// in the action of the Refusal; the proxy changes the model.

// Unspendable is the spend of a budget that refuses whatever its spend is: its
// amount is 0, or the spend is in several currencies.
var Unspendable = math.Inf(1)

// DowngradeEvent is the compliance event about requests that went on with a
// cheaper model, on Studio and on edges. Its filter scope is LogOnlyEventScope.
const DowngradeEvent = "budget.downgrade"

// DowngradeRefusedEvent is the compliance event about such requests that the
// cheaper model did not take, so that they were refused. It has the status, type
// and code of the vendor's error, not its message.
const DowngradeRefusedEvent = "budget.downgrade_refused"

// DowngradeSource is implemented by budget services whose budgets can want a
// cheaper model (Enterprise), and by services.Service, which has the settings.
type DowngradeSource interface {
	// AnyBudgetDowngrades reports whether any budget or session cap has the downgrade
	// action. It is asked on every request.
	AnyBudgetDowngrades() bool
}

// Exhausted returns what applies to a budget with settings e that is used up at
// spent: a downgrade is a block from the hard limit on, and without a model or
// hard limit.
func Exhausted(e models.BudgetExhaustion, spent float64) models.BudgetExhaustion {
	if e.Action == models.BudgetActionDowngrade && (e.Model == "" || e.HardLimit == nil || !(spent < *e.HardLimit)) {
		return models.BudgetExhaustion{Action: models.BudgetActionBlock}
	}
	return e
}

// Downgrades reports whether a request may go on with r's model. A log-only
// budget changes nothing.
func (r *Refusal) Downgrades() bool {
	return r.Mode != models.BudgetModeLogOnly && r.Action == models.BudgetActionDowngrade
}

// Passes reports whether r does not refuse by itself: it is of a log-only budget,
// or one that only wants a cheaper model.
func (r *Refusal) Passes() bool { return r.Mode == models.BudgetModeLogOnly || r.Downgrades() }

// Refusals are the refusals of budgets of one App of which each wants a cheaper
// model (Refusal.Downgrades). As an error it reads as the first one.
type Refusals []*Refusal

func (r Refusals) Error() string { return r[0].Error() }

func (r Refusals) Unwrap() error { return r[0] }

// Combine returns what refuses an App that two budgets refuse, first being nil or
// that of the one that comes first: a budget that blocks holds over one that wants a
// cheaper model.
func Combine(first, next error) error {
	of := func(err error) (Refusals, bool) {
		var several Refusals
		if errors.As(err, &several) {
			return several, true
		}
		var r *Refusal
		if errors.As(err, &r) && r.Downgrades() {
			return Refusals{r}, true
		}
		return nil, false
	}
	if first == nil {
		return next
	}
	a, ok := of(first)
	if !ok {
		return first
	}
	b, ok := of(next)
	if !ok {
		return next
	}
	return append(a[:len(a):len(a)], b...)
}
