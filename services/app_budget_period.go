package services

import (
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// WithAppBudgetPeriod sets the App's budget period ("" unsets it: the
// team's period, or monthly). Without it a create stores "" and an update
// keeps the stored period.
func WithAppBudgetPeriod(kind budget.PeriodKind) AppOption {
	return func(o *appOptions) { o.budgetPeriod = &kind }
}

// applyAppBudgetPeriod sets app's period from the options, refusing an
// unknown one.
func applyAppBudgetPeriod(app *models.App, o appOptions) error {
	if o.budgetPeriod == nil {
		return nil
	}
	kind, err := budget.ParsePeriodKind(string(*o.budgetPeriod))
	if err != nil {
		return err
	}
	app.BudgetPeriod = string(kind)
	return nil
}
