package services

import (
	"errors"
	"maps"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/rs/zerolog/log"
)

// IdentityBudgets holds the budgets per signed-in user and per agent type
// (Enterprise, TAS-121) and their spend. The limits come from the budget
// sync. The spend is kept as the App ledger keeps it: a sync raises it to the
// control plane's figure, which counts Studio and every edge, and never lowers
// it; what this gateway records is added on top. So nothing it recorded is
// dropped or counted twice. As for Apps, the count can be low by what others
// spent until the control plane's figure has that and this gateway's spend.
//
// Until the first sync a gateway enforces the budgets it stored, and counts on
// from the spend it stored (budget_spend_store.go). A gateway that never had a
// sync has none and refuses nothing.
type IdentityBudgets struct {
	// any is false without a budget: requests then take no lock.
	any     atomic.Bool
	mu      sync.Mutex
	entries map[identityBudgetKey]*identityBudget
	// unsaved are the budgets whose spend is to be stored.
	unsaved spendMarks[identityBudgetKey]
	now     func() time.Time
}

type identityBudgetKey struct{ scope, key string }

// identityBudget is one budget and its spend, in dollars, in the period
// [start, end].
type identityBudget struct {
	limit      float64
	period     budget.PeriodKind
	anchor     *time.Time
	start, end time.Time
	// block is why it is refused until end whatever the spend says.
	block string
	spent float64
}

// roll starts the period at now when e's has ended.
func (e *identityBudget) roll(now time.Time) {
	if now.After(e.end) {
		e.start, e.end = budget.SyncPeriod(e.period, e.anchor, now)
		e.block, e.spent = "", 0
	}
}

// edgeIdentityBudgets is shared by the budget sync handler and the budget
// service, like edgeLLMBudgetSpend.
var edgeIdentityBudgets = NewIdentityBudgets()

// NewIdentityBudgets returns an empty set.
func NewIdentityBudgets() *IdentityBudgets {
	return &IdentityBudgets{entries: map[identityBudgetKey]*identityBudget{}, unsaved: spendMarks[identityBudgetKey]{}, now: time.Now}
}

// identityBudgetKeys are the budgets a request of the verified user and
// agent type counts towards; 0 and "" are none.
func identityBudgetKeys(userID uint, agentType string) []identityBudgetKey {
	keys := make([]identityBudgetKey, 0, 2)
	if userID != 0 {
		keys = append(keys, identityBudgetKey{models.IdentityBudgetUser, strconv.FormatUint(uint64(userID), 10)})
	}
	if agentType != "" {
		keys = append(keys, identityBudgetKey{models.IdentityBudgetAgentType, agentType})
	}
	return keys
}

// current returns the entry of k in the period at now, or nil without a
// budget. An entry whose period has ended starts the next one. b.mu is held.
func (b *IdentityBudgets) current(k identityBudgetKey, now time.Time) *identityBudget {
	e := b.entries[k]
	if e != nil {
		e.roll(now)
	}
	return e
}

// Check refuses a request of the verified user and agent type when either
// has a budget that is spent, or 0. The error names the kind of budget, never
// the user or the amounts.
func (b *IdentityBudgets) Check(userID uint, agentType string) error {
	if !b.any.Load() {
		return nil
	}
	keys := identityBudgetKeys(userID, agentType)
	if len(keys) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, k := range keys {
		e := b.current(k, now)
		switch {
		case e == nil:
		case e.block != "":
			return errors.New("budget exceeded: " + e.block)
		case e.limit <= 0:
			return errors.New("budget exceeded: " + budget.IdentityBudgetScopeText(k.scope, e.period) + " exceeded (budget is 0)")
		case e.spent >= e.limit:
			return errors.New("budget exceeded: " + budget.IdentityBudgetScopeText(k.scope, e.period) + " exceeded")
		}
	}
	return nil
}

// Record adds a request's cost, in dollars, to the budgets of its verified
// user and agent type.
func (b *IdentityBudgets) Record(userID uint, agentType string, dollars float64) {
	if !b.any.Load() {
		return
	}
	keys := identityBudgetKeys(userID, agentType)
	if len(keys) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	for _, k := range keys {
		if e := b.current(k, now); e != nil {
			e.spent += dollars
			b.unsaved.add(k)
		}
	}
}

// Sync takes the control plane's complete set, and reports whether anything
// but the spend changed. A budget it leaves out is gone, its block with it.
// The spend is kept when it is above the control plane's figure and the period
// is the same, except after a price recalculation (recalculated), when it was
// priced at the old prices. Figures of a period that has ended here do not
// touch the spend of the one that followed.
func (b *IdentityBudgets) Sync(list []budget.IdentityBudgetData, recalculated bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sync(list, recalculated)
}

// sync is Sync with b.mu held.
func (b *IdentityBudgets) sync(list []budget.IdentityBudgetData, recalculated bool) bool {
	next := make(map[identityBudgetKey]*identityBudget, len(list))
	changed := len(list) != len(b.entries)
	now := b.now()
	at := recalculatedNow(recalculated)
	for _, d := range list {
		k := identityBudgetKey{d.Scope, d.Key}
		e := &identityBudget{limit: d.Limit, period: d.Period, anchor: d.StartDate, start: d.PeriodStart, end: d.PeriodEnd,
			block: d.Block, spent: d.Usage}
		ended := now.After(e.end)
		e.roll(now)
		old := b.entries[k]
		kept := old != nil && old.start.Equal(e.start) && old.end.Equal(e.end) && (ended || !recalculated)
		if kept {
			e.spent = max(e.spent, old.spent)
		}
		if !kept || e.spent != old.spent {
			// Of the period the figure is of, which may have ended.
			b.unsaved.addFigure(k, at, d.PeriodStart.Unix(), d.PeriodEnd.Unix())
		}
		changed = changed || old == nil || !old.sameConfig(e)
		next[k] = e
	}
	b.entries = next
	b.any.Store(len(next) > 0)
	return changed
}

// restore takes the stored budgets and their stored spend, at a start. Requests
// may be served meanwhile: what they spend is recorded before or after, never
// in between. Spend that is here already stays, as do its marks.
func (b *IdentityBudgets) restore(list []budget.IdentityBudgetData, spend []database.BudgetSpend) {
	b.mu.Lock()
	defer b.mu.Unlock()
	unsaved := maps.Clone(b.unsaved)
	b.sync(list, false)
	b.unsaved = unsaved // what sync marked is what is stored
	for _, r := range spend {
		if e := b.entries[identityBudgetKey{r.Scope, r.SpendKey}]; e != nil && samePeriod(r, e.start, e.end) {
			e.spent = max(e.spent, r.Spent)
		}
	}
}

// sameConfig reports whether e and o differ in nothing but spend.
func (e *identityBudget) sameConfig(o *identityBudget) bool {
	sameAnchor := e.anchor == nil && o.anchor == nil || e.anchor != nil && o.anchor != nil && e.anchor.Equal(*o.anchor)
	return sameAnchor && e.limit == o.limit && e.period == o.period && e.block == o.block &&
		e.start.Equal(o.start) && e.end.Equal(o.end)
}

// syncIdentityBudgets applies the synced set and stores it when its limits,
// periods or blocks changed (or the last write failed).
func (h *BudgetSyncHandler) syncIdentityBudgets(list []budget.IdentityBudgetData, recalculated bool) {
	h.identitySynced = true
	if !h.identityBudgets().Sync(list, recalculated) && !h.identityUnsaved {
		return
	}
	err := database.NoteWrite(database.WriteBudgetBlocks, persistIdentityBudgets(h.db, list))
	if err != nil && !database.IsStorageFull(err) {
		log.Error().Err(err).Msg("Failed to persist user and agent type budgets")
	}
	h.identityUnsaved = err != nil
}

// identityBudgetBatch bounds one multi-row INSERT (SQLite allows 999
// variables; a row binds 9).
const identityBudgetBatch = 100

// persistIdentityBudgets replaces the stored set.
func persistIdentityBudgets(db *gorm.DB, list []budget.IdentityBudgetData) error {
	now := time.Now()
	rows := make([]database.IdentityBudget, len(list))
	for i, d := range list {
		rows[i] = database.IdentityBudget{Scope: d.Scope, IdentityKey: d.Key, LimitAmount: d.Limit, Period: string(d.Period),
			StartDate: d.StartDate, PeriodStart: d.PeriodStart, PeriodEnd: d.PeriodEnd, Block: d.Block, UpdatedAt: now}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("1 = 1").Delete(&database.IdentityBudget{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		return tx.CreateInBatches(rows, identityBudgetBatch).Error
	})
}

// loadIdentityBudgets fills the set from the stored one, unless a sync has
// brought it.
func (h *BudgetSyncHandler) loadIdentityBudgets(db *gorm.DB) error {
	if h.identitySynced {
		return nil
	}
	// Until the stored set was read, a sync's is written even if it equals
	// the empty one here: the stored one may hold budgets that are gone.
	h.identityUnsaved = true
	var rows []database.IdentityBudget
	if err := db.Find(&rows).Error; err != nil {
		return err
	}
	b := h.identityBudgets()
	spend, err := readBudgetSpend(db, b.now(), models.IdentityBudgetUser, models.IdentityBudgetAgentType)
	if err != nil {
		return err
	}
	list := make([]budget.IdentityBudgetData, len(rows))
	for i, r := range rows {
		list[i] = budget.IdentityBudgetData{Scope: r.Scope, Key: r.IdentityKey, Limit: r.LimitAmount, Period: budget.PeriodKind(r.Period),
			StartDate: r.StartDate, PeriodStart: r.PeriodStart, PeriodEnd: r.PeriodEnd, Block: r.Block}
	}
	b.restore(list, spend)
	h.identityUnsaved = false
	return nil
}
