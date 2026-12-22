package proxy

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// IdentityBudgetChecker is implemented by budget services that enforce
// budgets per signed-in user and per agent type (the Enterprise
// Microgateway, TAS-121). Studio's embedded gateway does not enforce them.
type IdentityBudgetChecker interface {
	// CheckIdentityBudget returns an error when the budget of the verified
	// user (0: none) or agent type ("": none) refuses a request.
	CheckIdentityBudget(userID uint, agentType string) error
}

// checkBudget is the budget check of a request on llm: the App's and the
// LLM's budgets, then those of its verified user and agent type. It charges
// nothing: spend is recorded once, with the request's analytics record.
func (p *Proxy) checkBudget(r *http.Request, app *models.App, llm *models.LLM) error {
	if _, _, err := p.budgetService.CheckBudget(app, llm); err != nil {
		return err
	}
	c, ok := p.budgetService.(IdentityBudgetChecker)
	if !ok {
		return nil
	}
	ident := AuthIdentityFromContext(r.Context())
	if ident == nil {
		return nil
	}
	return c.CheckIdentityBudget(ident.BudgetIdentity())
}
