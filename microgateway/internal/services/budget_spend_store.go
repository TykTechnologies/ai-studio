package services

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// The spend of the LLM budgets and of the budgets per user and per agent type
// is kept in memory and stored in budget_spends by the analytics writer, with
// its batches: no request waits for a write. A restarted gateway counts on
// from the stored spend, also without the control plane; what was recorded
// since the last batch is lost when the process is killed, as for Apps.
//
// The stored figure is the whole spend of a period, not an increment.
// Gateways that share a database each know their own spend and the control
// plane's figure, so a write only raises the figure of its period, unless the
// gateway took a lower one from the control plane.

// budgetSpendLLM is the scope of an LLM's spend in budget_spends; the others
// are the identity budgets' (models.IdentityBudgetUser and so on).
const budgetSpendLLM = "llm"

// spendMarks are the keys of a set whose spend is not stored yet. The value is
// true when the figure may be lower than the stored one and replaces it. The
// lock of the set guards them.
type spendMarks[K comparable] map[K]bool

func (m spendMarks[K]) add(k K, replace bool) { m[k] = m[k] || replace }

// spendRow is one spend to store.
type spendRow struct {
	database.BudgetSpend
	replace bool
}

func newSpendRow(scope, key string, start, end time.Time, spent float64, replace bool) spendRow {
	return spendRow{BudgetSpend: database.BudgetSpend{Scope: scope, SpendKey: key,
		PeriodStart: start.Unix(), PeriodEnd: end.Unix(), Spent: spent}, replace: replace}
}

// samePeriod reports whether row is of the period [start, end].
func samePeriod(row database.BudgetSpend, start, end time.Time) bool {
	return row.PeriodStart == start.Unix() && row.PeriodEnd == end.Unix()
}

// spendSource is a set of budgets whose spend is stored.
type spendSource interface {
	// takeUnsaved returns the spend that changed since it was last taken.
	takeUnsaved() []spendRow
	// putBack marks rows that could not be written, to be taken again.
	putBack(rows []spendRow)
}

// budgetSpendFlush is what one flush of the analytics writer stores.
type budgetSpendFlush struct {
	sources []spendSource
	rows    [][]spendRow
}

func takeBudgetSpend(sources []spendSource) *budgetSpendFlush {
	f := &budgetSpendFlush{sources: sources, rows: make([][]spendRow, len(sources))}
	for i, s := range sources {
		f.rows[i] = s.takeUnsaved()
	}
	return f
}

func (f *budgetSpendFlush) empty() bool {
	for _, rows := range f.rows {
		if len(rows) > 0 {
			return false
		}
	}
	return true
}

// finish puts the rows back when they were not written.
func (f *budgetSpendFlush) finish(ok bool) {
	if ok {
		return
	}
	for i, s := range f.sources {
		s.putBack(f.rows[i])
	}
}

// budgetSpendBatch bounds one multi-row INSERT (SQLite allows 999 variables;
// a row binds 6).
const budgetSpendBatch = 100

// write stores the rows inside tx. It writes them in the order of their keys,
// so that gateways sharing a database do not wait for each other's rows in a
// circle.
func (f *budgetSpendFlush) write(tx *gorm.DB) error {
	rows := slices.Concat(f.rows...)
	slices.SortFunc(rows, func(a, b spendRow) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.SpendKey, b.SpendKey))
	})
	now := time.Now()
	for len(rows) > 0 {
		// The next rows that are written the same way.
		replace, batch := rows[0].replace, []database.BudgetSpend{}
		for len(rows) > 0 && rows[0].replace == replace && len(batch) < budgetSpendBatch {
			rows[0].UpdatedAt = now
			batch, rows = append(batch, rows[0].BudgetSpend), rows[1:]
		}
		spent := "excluded.spent"
		if !replace {
			spent = "CASE WHEN budget_spends.period_start = excluded.period_start AND budget_spends.period_end = excluded.period_end" +
				" AND budget_spends.spent > excluded.spent THEN budget_spends.spent ELSE excluded.spent END"
		}
		// A row of a later period stays: another gateway on the database, or an
		// earlier flush, is already past the period written here.
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "scope"}, {Name: "spend_key"}},
			Where: clause.Where{Exprs: []clause.Expression{gorm.Expr("budget_spends.period_start < excluded.period_end")}},
			DoUpdates: append(clause.Assignments(map[string]any{"spent": gorm.Expr(spent)}),
				clause.AssignmentColumns([]string{"period_start", "period_end", "updated_at"})...)}).Create(&batch).Error; err != nil {
			return err
		}
	}
	return nil
}

// readBudgetSpend returns the stored spend of the scopes in periods that have
// not ended at now.
func readBudgetSpend(db *gorm.DB, now time.Time, scopes ...string) ([]database.BudgetSpend, error) {
	var rows []database.BudgetSpend
	err := db.Where("scope IN ? AND period_end >= ?", scopes, now.Unix()).Find(&rows).Error
	return rows, err
}

// deleteEndedBudgetSpend deletes the spend of periods that have ended, which
// nothing reads any more.
func deleteEndedBudgetSpend(db *gorm.DB, now time.Time) error {
	return db.Where("period_end < ?", now.Unix()).Delete(&database.BudgetSpend{}).Error
}

// llmSpendKey is an LLM's key in budget_spends.
func llmSpendKey(id uint) string { return strconv.FormatUint(uint64(id), 10) }

// takeUnsaved implements spendSource.
func (s *LLMBudgetSpend) takeUnsaved() []spendRow {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unread {
		return nil
	}
	var rows []spendRow
	for id, replace := range s.unsaved {
		if e := s.llms[id]; e != nil {
			rows = append(rows, newSpendRow(budgetSpendLLM, llmSpendKey(id), e.start, e.end, e.spent, replace))
		}
	}
	clear(s.unsaved)
	return rows
}

// putBack implements spendSource.
func (s *LLMBudgetSpend) putBack(rows []spendRow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range rows {
		id, _ := strconv.ParseUint(r.SpendKey, 10, 64)
		s.unsaved.add(uint(id), r.replace)
	}
}

// restore adds the stored spend to what was recorded since the start. After a
// sync the control plane's figures stand and it does nothing.
func (s *LLMBudgetSpend) restore(rows []database.BudgetSpend) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unread = false
	if s.synced {
		return
	}
	for _, r := range rows {
		id, err := strconv.ParseUint(r.SpendKey, 10, 64)
		if err != nil {
			continue
		}
		e := &llmSpend{start: time.Unix(r.PeriodStart, 0), end: time.Unix(r.PeriodEnd, 0), spent: r.Spent}
		if old := s.llms[uint(id)]; old != nil {
			e.spent += old.spent
			s.unsaved.add(uint(id), false)
		}
		s.llms[uint(id)] = e
	}
}

// notRead keeps the spend from being stored until it is restored or synced.
func (s *LLMBudgetSpend) notRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unread = !s.synced
}

// takeUnsaved implements spendSource.
func (b *IdentityBudgets) takeUnsaved() []spendRow {
	if !b.any.Load() {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	var rows []spendRow
	for k, replace := range b.unsaved {
		if e := b.entries[k]; e != nil {
			rows = append(rows, newSpendRow(k.scope, k.key, e.start, e.end, e.spent, replace))
		}
	}
	clear(b.unsaved)
	return rows
}

// putBack implements spendSource.
func (b *IdentityBudgets) putBack(rows []spendRow) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, r := range rows {
		b.unsaved.add(identityBudgetKey{r.Scope, r.SpendKey}, r.replace)
	}
}
