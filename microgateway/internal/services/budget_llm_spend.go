package services

import (
	"sync"
	"time"
)

// LLMBudgetSpend keeps the spend of each LLM with a monthly budget in its
// budget period (ap6): the control plane's figure from the budget sync, which
// counts Studio and every edge as of the sync, and what this gateway has
// recorded in the period since it started. The budget check takes the larger,
// as the App ledger takes the larger of the synced and the local figure.
type LLMBudgetSpend struct {
	mu   sync.Mutex
	llms map[uint]*llmSpend
	now  func() time.Time
	// synced is set once a sync with LLM budgets has arrived; limits are
	// then the budgets it carried, for every budgeted LLM (nil: not sent).
	synced bool
	limits map[uint]*float64
}

// llmSpend is one LLM's spend in dollars in the period [start, end].
type llmSpend struct {
	start, end time.Time
	control    float64
	local      float64
}

// edgeLLMBudgetSpend is shared by the budget sync handler and the budget
// service, like the App ledger.
var edgeLLMBudgetSpend = NewLLMBudgetSpend()

// NewLLMBudgetSpend returns an empty set.
func NewLLMBudgetSpend() *LLMBudgetSpend {
	return &LLMBudgetSpend{llms: map[uint]*llmSpend{}, now: time.Now}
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
	e := s.current(llmID, p, s.now())
	return max(e.control, e.local)
}

// Record adds a request's cost, in dollars, to the LLM's local spend; p is
// the LLM's configured period (see current).
func (s *LLMBudgetSpend) Record(llmID uint, p budgetPeriodConfig, dollars float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current(llmID, p, s.now()).local += dollars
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

// ResetLocal drops the spend this gateway recorded, priced at the old
// prices, after a price recalculation on the control plane: the next Sync's
// figures, repriced and including this gateway's delivered spend, stand
// alone, even when lower.
func (s *LLMBudgetSpend) ResetLocal() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.llms {
		e.local = 0
	}
}

// Sync takes the control plane's figures. An LLM it does not name has spent
// nothing in its period as far as the control plane knows, and has no
// budget. A new period (a new month, a budget reset) starts the local spend
// again.
func (s *LLMBudgetSpend) Sync(budgets map[uint32]AppBudgetData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.synced = true
	s.limits = make(map[uint]*float64, len(budgets))
	for id, b := range budgets {
		s.limits[uint(id)] = b.Limit
	}
	for _, e := range s.llms {
		e.control = 0
	}
	for id, b := range budgets {
		e := s.llms[uint(id)]
		if e == nil || !e.start.Equal(b.PeriodStart) || !e.end.Equal(b.PeriodEnd) {
			e = &llmSpend{start: b.PeriodStart, end: b.PeriodEnd}
			s.llms[uint(id)] = e
		}
		e.control = b.Usage
	}
}
