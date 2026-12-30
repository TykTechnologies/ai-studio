package proxy

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// IdentityBudgetChecker is implemented by budget services that enforce
// budgets per signed-in user and per agent type (the Enterprise
// Microgateway, TAS-121). Studio's embedded gateway does not enforce them.
type IdentityBudgetChecker interface {
	// CheckIdentityBudget returns an error when the budget of the verified
	// user (0: none) or agent type ("": none) refuses a request.
	CheckIdentityBudget(userID uint, agentType string) error
}

// IdentityLogOnlyChecker is implemented by an IdentityBudgetChecker that
// applies log-only mode, as budget.LogOnlyChecker is for the other budgets.
type IdentityLogOnlyChecker interface {
	CheckIdentityBudgetLogOnly(userID uint, agentType string) (logOnly []*budget.Refusal, err error)
}

// checkBudget is the budget check of a request on llm: the App's and the
// LLM's budgets, then those of its verified user and agent type. It charges
// nothing: spend is recorded once, with the request's analytics record. What
// log-only budgets would have refused is recorded when no other one refuses.
func (p *Proxy) checkBudget(r *http.Request, app *models.App, llm *models.LLM) error {
	var logOnly []*budget.Refusal
	var err error
	if c, ok := p.budgetService.(budget.LogOnlyChecker); ok {
		logOnly, err = c.CheckBudgetLogOnly(app, llm)
	} else {
		_, _, err = p.budgetService.CheckBudget(app, llm)
	}
	if err != nil {
		return err
	}
	identity, err := p.checkIdentityBudget(r)
	if err != nil {
		return err
	}
	p.logOnlyBudgets.note(r, app, llm, append(logOnly, identity...))
	return nil
}

func (p *Proxy) checkIdentityBudget(r *http.Request) ([]*budget.Refusal, error) {
	c, ok := p.budgetService.(IdentityBudgetChecker)
	if !ok {
		return nil, nil
	}
	ident := AuthIdentityFromContext(r.Context())
	if ident == nil {
		return nil, nil
	}
	if c, ok := p.budgetService.(IdentityLogOnlyChecker); ok {
		return c.CheckIdentityBudgetLogOnly(ident.BudgetIdentity())
	}
	return nil, c.CheckIdentityBudget(ident.BudgetIdentity())
}
