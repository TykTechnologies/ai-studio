package grpc

import (
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// edgeRefusals returns the Apps edges must refuse, and the budget behind each
// refusal when src knows it (budget.EdgeRefuser).
func edgeRefusals(src EdgeBudgetSource) (map[uint32]string, map[uint32]budget.BlockingBudget, error) {
	blocks, budgets := map[uint32]string{}, map[uint32]budget.BlockingBudget{}
	refuser, ok := src.(budget.EdgeRefuser)
	if !ok {
		found, err := src.EdgeBlocks()
		for id, reason := range found {
			blocks[uint32(id)] = reason
		}
		return blocks, budgets, err
	}
	found, err := refuser.EdgeRefusals()
	for id, refusal := range found {
		blocks[uint32(id)] = refusal.Error()
		var several budget.Refusals
		if errors.As(refusal, &several) {
			b := blockingBudget(several[0])
			for _, r := range several[1:] {
				b.More = append(b.More, blockingBudget(r))
			}
			budgets[uint32(id)] = b
			continue
		}
		var r *budget.Refusal
		if errors.As(refusal, &r) {
			budgets[uint32(id)] = blockingBudget(r)
		}
	}
	return blocks, budgets, err
}

// sessionCaps returns every spend cap per coding session: those for every session,
// and those for a class of them.
func (s *BudgetSyncService) sessionCaps() (caps, classCaps []budget.SessionCapData, err error) {
	var rows []models.SessionCap
	if err := s.db.Order("id").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	caps = make([]budget.SessionCapData, 0, len(rows))
	for _, r := range rows {
		c := budget.SessionCapData{Scope: r.Scope, ScopeID: r.ScopeID, Amount: r.Amount, AutonomyClass: string(r.AutonomyClass), BudgetExhaustion: r.BudgetExhaustion}
		if c.AutonomyClass == "" {
			caps = append(caps, c)
		} else {
			classCaps = append(classCaps, c)
		}
	}
	return caps, classCaps, nil
}

func blockingBudget(r *budget.Refusal) budget.BlockingBudget {
	return budget.BlockingBudget{Budget: r.Budget, Scope: r.Scope, ScopeID: r.ScopeID, ResetsAt: r.ResetsAt, Downgrade: r.Downgrades()}
}

// SetIdentityAlerts has the leader hand every budget per signed-in user and
// agent type with its spend to raise, which raises the alerts due. raise runs
// outside the sync, one call at a time.
func (s *BudgetSyncService) SetIdentityAlerts(raise func([]budget.IdentityBudgetData)) {
	s.identityAlerts.Store(&raise)
}

func (s *BudgetSyncService) raiseIdentityAlerts(all []budget.IdentityBudgetData) {
	raise := s.identityAlerts.Load()
	if raise == nil || len(all) == 0 || !s.identityAlerting.CompareAndSwap(false, true) {
		return // the next sync has them again
	}
	safe.Go("identity budget alerts", func() {
		defer s.identityAlerting.Store(false)
		(*raise)(all)
	})
}

// nextPeriod is the start of the period after the one that ends at end, its
// last second.
func nextPeriod(end time.Time) time.Time { return end.Add(time.Second) }
