package grpc

import (
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// identitySpend keeps the spend of the users and agent types that have a
// budget (models.IdentityBudget), as budgetUsageTracker does for Apps. A
// scope without budgets reads no records and keeps nothing.
type identitySpend struct {
	users      *spendTracker[uint]
	agentTypes *spendTracker[string]
}

// identityBudgets returns every identity budget with its spend, for edges:
// empty when there are none, which lifts every block they hold.
func (s *BudgetSyncService) identityBudgets(now time.Time) ([]budget.IdentityBudgetData, error) {
	rows, err := models.ListIdentityBudgets(s.db)
	if err != nil {
		return nil, err
	}
	var users []budgetOwner[uint]
	var agentTypes []budgetOwner[string]
	for _, b := range rows {
		kind := budget.PeriodKind(b.BudgetPeriod)
		if b.Scope == models.IdentityBudgetAgentType {
			agentTypes = append(agentTypes, budgetOwner[string]{ID: b.Key, BudgetPeriod: kind, BudgetStartDate: b.BudgetStartDate})
		} else if id, ok := identityUserID(b.Key); ok {
			users = append(users, budgetOwner[uint]{ID: id, BudgetPeriod: kind, BudgetStartDate: b.BudgetStartDate})
		}
	}
	userSpend, err := trackIdentities(s.db, &s.identity.users, models.IdentityBudgetUser, users, now)
	if err != nil {
		return nil, err
	}
	typeSpend, err := trackIdentities(s.db, &s.identity.agentTypes, models.IdentityBudgetAgentType, agentTypes, now)
	if err != nil {
		return nil, err
	}

	out := make([]budget.IdentityBudgetData, 0, len(rows))
	for _, b := range rows {
		var u appPeriodUsage
		var ok bool
		if b.Scope == models.IdentityBudgetAgentType {
			u, ok = typeSpend[b.Key]
		} else if id, valid := identityUserID(b.Key); valid {
			u, ok = userSpend[id]
		}
		if !ok {
			continue
		}
		kind := budget.PeriodKind(b.BudgetPeriod)
		d := budget.IdentityBudgetData{
			ID: b.ID, Scope: b.Scope, Key: b.Key, Limit: b.Amount, Usage: u.cost / 10000.0,
			PeriodStart: u.start, PeriodEnd: u.end, Period: kind, StartDate: b.BudgetStartDate,
			MixedCurrency: budget.MixedCurrency(u.byCurrency),
		}
		scope := budget.IdentityBudgetScopeText(b.Scope, kind)
		switch {
		case d.Limit <= 0:
			d.Block = scope + " exceeded (budget is 0)"
		case d.MixedCurrency:
			d.Block = budget.MixedCurrencyError(scope, u.byCurrency).Error()
		case d.Usage >= d.Limit:
			d.Block = scope + " exceeded"
		}
		out = append(out, d)
	}
	return out, nil
}

func identityUserID(key string) (uint, bool) {
	id, err := strconv.ParseUint(key, 10, 32)
	return uint(id), err == nil && id != 0
}

// trackIdentities returns the spend of owners from the scope's tracker,
// made when the scope gets its first budget and dropped with its last.
func trackIdentities[K comparable](db *gorm.DB, tr **spendTracker[K], scope string, owners []budgetOwner[K], now time.Time) (map[K]appPeriodUsage, error) {
	if len(owners) == 0 {
		*tr = nil
		return nil, nil
	}
	if *tr == nil {
		*tr = newIdentitySpendTracker[K](scope)
	}
	return (*tr).usageOf(db, owners, now)
}
