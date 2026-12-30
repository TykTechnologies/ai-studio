package services

import (
	"sync"
	"time"
)

// LLMBudgetSpend keeps the spend of each LLM with a monthly budget in its
// budget period (ap6), as the App ledger keeps an App's: a budget sync raises
// it to the control plane's figure, which counts Studio and every edge, and
// never lowers it; what this gateway records is added on top. So nothing it
// recorded is dropped or counted twice. The spend can be low by what others
// spent until the control plane's figure has that and this gateway's spend.
type LLMBudgetSpend struct {
	mu   sync.Mutex
	llms map[uint]*llmSpend
	now  func() time.Time
	// synced is set once a sync with LLM budgets has arrived; limits are
	// then the budgets it carried, for every budgeted LLM (nil: not sent).
	synced bool
	limits map[uint]*float64
	// unsaved are the LLMs whose spend is to be stored (budget_spend_store.go).
	unsaved spendMarks[uint]
	// unread is set while the stored spend could not be read. Nothing is
	// stored then: restore would add this gateway's spend to a figure that
	// has it.
	unread bool
	// restored is set once the stored spend was taken.
	restored bool
}

// llmSpend is one LLM's spend in dollars in the period [start, end].
type llmSpend struct {
	start, end time.Time
	spent      float64
}

// edgeLLMBudgetSpend is shared by the budget sync handler and the budget
// service, like the App ledger.
var edgeLLMBudgetSpend = NewLLMBudgetSpend()

// NewLLMBudgetSpend returns an empty set.
func NewLLMBudgetSpend() *LLMBudgetSpend {
	return &LLMBudgetSpend{llms: map[uint]*llmSpend{}, unsaved: spendMarks[uint]{}, now: time.Now}
}

// budgetPeriodConfig is an App's or LLM's budget period as its config gives
// it: the kind ("monthly", "weekly", "daily"; "" or unknown is monthly) and
// its anchor.
type budgetPeriodConfig struct {
	kind  string
	start *time.Time
}

// current returns the LLM's entry for the period at now. Until a sync names
// an LLM's period, the period its config gives (p) stands in for it; an
// entry whose period has ended starts again. s.mu is held.
func (s *LLMBudgetSpend) current(llmID uint, p budgetPeriodConfig, now time.Time) *llmSpend {
	e := s.llms[llmID]
	if e == nil || now.After(e.end) {
		start, end := calculateBudgetPeriod(p.kind, p.start, now)
		e = &llmSpend{start: start, end: end}
		s.llms[llmID] = e
	}
	return e
}

// Spent returns the LLM's spend in dollars in its current period; p is the
// LLM's configured period (see current).
func (s *LLMBudgetSpend) Spent(llmID uint, p budgetPeriodConfig) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current(llmID, p, s.now()).spent
}

// periodEnd is the last second of the period Spent is about.
func (s *LLMBudgetSpend) periodEnd(llmID uint, p budgetPeriodConfig) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.current(llmID, p, s.now()).end
}

// Record adds a request's cost, in dollars, to the LLM's spend; p is
// the LLM's configured period (see current).
func (s *LLMBudgetSpend) Record(llmID uint, p budgetPeriodConfig, dollars float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current(llmID, p, s.now()).spent += dollars
	s.unsaved.add(llmID)
}

// Limit returns an LLM's monthly budget as the last sync gave it (0: none,
// as for an LLM the sync does not name, which has no budget in Studio), and
// whether a sync has given one; until then the gateway's LLM config holds.
func (s *LLMBudgetSpend) Limit(llmID uint) (float64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.synced {
		return 0, false
	}
	limit, named := s.limits[llmID]
	if !named {
		return 0, true
	}
	if limit == nil {
		return 0, false
	}
	return *limit, true
}

// Sync takes the control plane's figures. An LLM it does not name has no
// budget there; what is kept of its spend counts again if it gets one in the
// same period. A new period (a new month, a budget reset) starts from the
// control plane's figure. After a price recalculation (recalculated) the
// figures stand alone, even when lower: the spend kept here was priced at the
// old prices. Figures of a period that has ended here do not touch the spend
// of the one that followed.
func (s *LLMBudgetSpend) Sync(budgets map[uint32]AppBudgetData, recalculated bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.synced, s.unread = true, false
	s.limits = make(map[uint]*float64, len(budgets))
	for id, b := range budgets {
		s.limits[uint(id)] = b.Limit
	}
	at := recalculatedNow(recalculated)
	if recalculated {
		for id, e := range s.llms {
			if _, named := s.limits[id]; !named {
				e.spent = 0
				s.unsaved.addFigure(id, at, e.start.Unix(), e.end.Unix())
			}
		}
	}
	now := s.now()
	for id, b := range budgets {
		e := s.llms[uint(id)]
		if e != nil && now.After(b.PeriodEnd) && e.start.After(b.PeriodEnd) {
			continue
		}
		if e == nil || recalculated || !e.start.Equal(b.PeriodStart) || !e.end.Equal(b.PeriodEnd) {
			e = &llmSpend{start: b.PeriodStart, end: b.PeriodEnd}
			s.llms[uint(id)] = e
			s.unsaved.addFigure(uint(id), at, e.start.Unix(), e.end.Unix())
		}
		if b.Usage > e.spent {
			e.spent = b.Usage
			s.unsaved.add(uint(id))
		}
	}
}
