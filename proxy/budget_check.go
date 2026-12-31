package proxy

import (
	"context"
	"net/http"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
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

// SessionCapChecker is implemented by budget services that cap the spend of a
// coding session (the Enterprise Microgateway). Studio's embedded gateway does
// not.
type SessionCapChecker interface {
	// CheckSessionCap returns the error of a cap that refuses, or the refusals
	// of the caps that want a cheaper model.
	CheckSessionCap(ctx context.Context, of budget.Session) (passed []*budget.Refusal, err error)
}

// checkBudget is the budget check of a request on llm: the App's and the
// LLM's budgets, then those of its verified user and agent type, then the
// spend cap of its coding session. It charges nothing: spend is recorded once,
// with the request's analytics record. A budget that wants a cheaper model
// refuses a request that did not get it (downgrade). What log-only budgets would
// have refused, and the switches, are recorded when no other one refuses.
func (p *Proxy) checkBudget(r *http.Request, app *models.App, llm *models.LLM) error {
	passed, err := p.askBudgets(r, app, llm)
	if err != nil {
		return err
	}
	downgrades, logOnly := downgradesOf(passed)
	d := downgradedFrom(r.Context())
	if len(downgrades) > 0 {
		if d, err = p.checkDowngrades(r, app, llm, downgrades); err != nil {
			return err
		}
	}
	if d != nil && d.from != d.model {
		tellServedModel(r, d.model)
		p.logOnlyBudgets.note(r, app, llm, downgrades, d)
	}
	p.logOnlyBudgets.note(r, app, llm, logOnly, nil)
	return nil
}

// askBudgets asks every budget about a request of r's identity on llm. passed are
// the refusals that do not refuse by themselves (budget.Refusal.Passes).
func (p *Proxy) askBudgets(r *http.Request, app *models.App, llm *models.LLM) (passed []*budget.Refusal, err error) {
	if c, ok := p.budgetService.(budget.LogOnlyChecker); ok {
		passed, err = c.CheckBudgetLogOnly(app, llm)
	} else {
		_, _, err = p.budgetService.CheckBudget(app, llm)
	}
	if err != nil {
		return nil, err
	}
	identity, err := p.checkIdentityBudget(r)
	if err != nil {
		return nil, err
	}
	session, err := p.checkSessionCap(r, app)
	if err != nil {
		return nil, err
	}
	return slices.Concat(passed, identity, session), nil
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

// checkSessionCap runs after every budget, so a cap can only refuse what they
// let through.
func (p *Proxy) checkSessionCap(r *http.Request, app *models.App) ([]*budget.Refusal, error) {
	c, ok := p.budgetService.(SessionCapChecker)
	if !ok {
		return nil, nil
	}
	return c.CheckSessionCap(r.Context(), budgetSession(r, app))
}

// budgetSession is whose spend r is.
func budgetSession(r *http.Request, app *models.App) budget.Session {
	of := budget.Session{AppID: app.ID}
	if app.ProjectID != nil {
		of.ProjectID = *app.ProjectID
	}
	if ident := AuthIdentityFromContext(r.Context()); ident != nil {
		of.UserID, _ = ident.BudgetIdentity()
		of.ID = ident.SessionID
		if ident.AgentType != nil {
			of.AgentType = ident.AgentType.ID // of any source
		}
	}
	if call := agentident.CallFrom(r.Context()); call != nil {
		of.Autonomy = call.Autonomy
		if call.SessionID == of.ID {
			of.ParentID = call.ParentSessionID
		}
	}
	return of
}
