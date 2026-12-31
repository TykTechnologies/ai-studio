package proxy

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
)

// logOnlyBudgetInterval is how often the hits of a log-only budget are
// recorded, after its first one.
const logOnlyBudgetInterval = time.Hour

// logOnlyBudgets records what log-only budgets would have refused: the first
// hit of a budget at once, the later ones as one event per interval, as a
// used-up budget gets a hit with every request. The zero value is ready.
type logOnlyBudgets struct {
	interval time.Duration // 0: logOnlyBudgetInterval

	mu      sync.Mutex
	budgets map[logOnlyBudgetKey]*logOnlyBudget
}

type logOnlyBudgetKey struct {
	scope models.BudgetScope
	id    uint
	// resetsAt keeps the hits of two budget periods apart.
	resetsAt int64
}

type logOnlyBudget struct {
	timer *time.Timer
	// lastRequest is not counted again: a failover checks the budgets for each
	// attempt.
	lastRequest string
	hits        int64 // not recorded yet
	event       logOnlyBudgetEvent
}

// logOnlyBudgetEvent is an event before its hits are known. Those of the
// request are of the last one.
type logOnlyBudgetEvent struct {
	ctx           context.Context
	at            time.Time
	budget        string
	scope         models.BudgetScope
	scopeID       uint
	appID, llmID  uint
	vendor, reqID string
}

// note counts r as a hit of each of refusals, which the request was not
// refused for.
func (l *logOnlyBudgets) note(r *http.Request, app *models.App, llm *models.LLM, refusals []*budget.Refusal) {
	if len(refusals) == 0 {
		return
	}
	ev := logOnlyBudgetEvent{
		ctx: analytics.HandlerOnly(r.Context()), at: time.Now().UTC(),
		appID: app.ID, llmID: llm.ID, vendor: string(llm.Vendor), reqID: filterRequestID(r),
	}
	for _, refusal := range refusals {
		ev.budget, ev.scope, ev.scopeID = refusal.Budget, refusal.Scope, refusal.ScopeID
		l.hit(ev, refusal.ResetsAt)
	}
}

func (l *logOnlyBudgets) hit(ev logOnlyBudgetEvent, resetsAt time.Time) {
	key := logOnlyBudgetKey{ev.scope, ev.scopeID, resetsAt.Unix()}
	l.mu.Lock()
	b, known := l.budgets[key]
	if !known {
		if l.budgets == nil {
			l.budgets = map[logOnlyBudgetKey]*logOnlyBudget{}
		}
		b = &logOnlyBudget{lastRequest: ev.reqID}
		l.budgets[key] = b
		b.timer = time.AfterFunc(l.every(), func() { safe.Call("log-only-budgets", func() { l.due(key, b) }) })
	} else if ev.reqID == "" || ev.reqID != b.lastRequest {
		b.lastRequest, b.event = ev.reqID, ev
		b.hits++
	}
	l.mu.Unlock()
	if !known {
		ev.record(1)
	}
}

func (l *logOnlyBudgets) every() time.Duration {
	if l.interval > 0 {
		return l.interval
	}
	return logOnlyBudgetInterval
}

// due records the hits of the interval that ended. Without any the budget is
// forgotten, so that its next hit is recorded at once.
func (l *logOnlyBudgets) due(key logOnlyBudgetKey, b *logOnlyBudget) {
	l.mu.Lock()
	if l.budgets[key] != b { // flushed
		l.mu.Unlock()
		return
	}
	hits, ev := b.hits, b.event
	b.hits = 0
	if hits == 0 {
		delete(l.budgets, key)
	} else {
		b.timer.Reset(l.every())
	}
	l.mu.Unlock()
	if hits > 0 {
		ev.record(hits)
	}
}

// flush records the hits there are, before the gateway stops.
func (l *logOnlyBudgets) flush() {
	l.mu.Lock()
	budgets := l.budgets
	l.budgets = nil
	l.mu.Unlock()
	for _, b := range budgets {
		b.timer.Stop()
		if b.hits > 0 {
			b.event.record(b.hits)
		}
	}
}

// logOnlyBudgetMetadata names the budget by its kind and id only.
type logOnlyBudgetMetadata struct {
	budget.LogOnlyHits
	LogOnly       bool   `json:"log_only"`
	Action        string `json:"action"`
	WouldBeAction string `json:"would_be_action"`
	RequestID     string `json:"request_id,omitempty"`
}

func (ev logOnlyBudgetEvent) record(hits int64) {
	meta, err := json.Marshal(logOnlyBudgetMetadata{
		LogOnlyHits: budget.LogOnlyHits{Scope: ev.scope, ScopeID: ev.scopeID, Hits: hits},
		LogOnly:     true, Action: "log", WouldBeAction: models.BudgetActionBlock, RequestID: ev.reqID,
	})
	if err != nil {
		slog.Error("the event of a log-only budget could not be built", "error", err)
		return
	}
	analytics.RecordComplianceEvents(ev.ctx, []*models.ComplianceEvent{{
		AppID: ev.appID, LLMID: ev.llmID, Vendor: ev.vendor,
		FilterName: ev.budget, FilterScope: budget.LogOnlyEventScope,
		EventType: budget.LogOnlyEvent, Severity: "warning",
		Description: "the " + ev.budget + " is used up and would have refused requests",
		Metadata:    string(meta), TimeStamp: ev.at,
	}})
}
