package services

import (
	"cmp"
	"slices"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
	"github.com/rs/zerolog/log"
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

// id is the row's key in the table.
func (r spendRow) id() [2]string { return [2]string{r.Scope, r.SpendKey} }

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
	// held are rows the database keeps refusing, not part of this flush.
	held [][]spendRow
}

// takeBudgetSpend takes the spend to store now: all that is unsaved, but for
// the rows failing holds back.
func takeBudgetSpend(sources []spendSource, failing spendFailures) *budgetSpendFlush {
	f := &budgetSpendFlush{sources: sources, rows: make([][]spendRow, len(sources)), held: make([][]spendRow, len(sources))}
	now := time.Now()
	for i, s := range sources {
		for _, r := range s.takeUnsaved() {
			if now.Before(failing[r.id()].retryAt) {
				f.held[i] = append(f.held[i], r)
			} else {
				f.rows[i] = append(f.rows[i], r)
			}
		}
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

// written notes that every row was written.
func (f *budgetSpendFlush) written(failing spendFailures) {
	if len(failing) > 0 {
		for _, rows := range f.rows {
			for _, r := range rows {
				delete(failing, r.id())
			}
		}
	}
	clear(f.rows)
}

// finish puts back the rows that were not written.
func (f *budgetSpendFlush) finish() {
	for i, s := range f.sources {
		if rows := append(f.rows[i], f.held[i]...); len(rows) > 0 {
			s.putBack(rows)
		}
	}
}

// spendRetryEvery is how often a row that the database has refused for
// ledgerGiveUpAfter is still tried. It is never dropped: the spend of a budget
// that is used up does not change again, so after an outage nothing else would
// store it.
const spendRetryEvery = time.Minute

// spendFailure is since when the database has refused a row, and until when it
// is left out of the flushes.
type spendFailure struct{ since, retryAt time.Time }

// spendFailures are the rows the database refuses, by spendRow.id.
type spendFailures map[[2]string]spendFailure

// writeEach writes every row in a transaction of its own, run by run, so one
// the database refuses costs only itself, as BudgetLedger's writeEach. It
// keeps the rows that were not written, for finish, and returns the last
// error. A row refused for ledgerGiveUpAfter is then tried only every
// spendRetryEvery, as each try makes a flush write its rows one by one; it
// still counts here. When no row can be written, the database is the problem:
// it stops after writerMaxRowFailures.
func (f *budgetSpendFlush) writeEach(run func(func(tx *gorm.DB) error) error, failing spendFailures) error {
	var last error
	written, failed := 0, 0
	for i, rows := range f.rows {
		var left []spendRow
		for j, r := range rows {
			if written == 0 && failed >= writerMaxRowFailures {
				left = append(left, rows[j:]...)
				break
			}
			err := run(func(tx *gorm.DB) error { return writeSpend(tx, []spendRow{r}) })
			if err == nil {
				written++
				delete(failing, r.id())
				continue
			}
			failed++
			last = err
			now, was := time.Now(), failing[r.id()]
			if was.since.IsZero() {
				was.since = now
			}
			if now.Sub(was.since) >= ledgerGiveUpAfter {
				if was.retryAt.IsZero() {
					log.Error().Err(err).Str("scope", r.Scope).Str("key", r.SpendKey).
						Msg("Budget spend: the database keeps refusing it; now trying once a minute. It still counts towards the budget")
				}
				was.retryAt = now.Add(spendRetryEvery)
			}
			failing[r.id()] = was
			left = append(left, r)
		}
		f.rows[i] = left
	}
	return last
}

// budgetSpendBatch bounds one multi-row INSERT (SQLite allows 999 variables;
// a row binds 6).
const budgetSpendBatch = 100

// write stores the rows inside tx.
func (f *budgetSpendFlush) write(tx *gorm.DB) error {
	return writeSpend(tx, slices.Concat(f.rows...))
}

// writeSpend stores rows inside tx, in the order of their keys, so that
// gateways sharing a database do not wait for each other's rows in a circle.
func writeSpend(tx *gorm.DB, rows []spendRow) error {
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

// configuredLLMPeriods returns the budget periods the config gives the
// gateway's LLMs. Without rows to compare with, it reads nothing.
func configuredLLMPeriods(db *gorm.DB, rows []database.BudgetSpend) (map[uint]budgetPeriodConfig, error) {
	if len(rows) == 0 {
		return nil, nil
	}
	var llms []database.LLM
	if err := db.Select("id", "budget_period", "budget_start_date").Find(&llms).Error; err != nil {
		return nil, err
	}
	periods := make(map[uint]budgetPeriodConfig, len(llms))
	for _, l := range llms {
		periods[l.ID] = budgetPeriodConfig{kind: l.BudgetPeriod, start: l.BudgetStartDate}
	}
	return periods, nil
}

// The UTC offsets in use, and the step between them.
const (
	minUTCOffset  = -12 * time.Hour
	maxUTCOffset  = 14 * time.Hour
	utcOffsetStep = 15 * time.Minute
)

// isConfiguredPeriod reports whether row is of the period p gives at now. A
// monthly period begins at midnight local time, and the row can have the
// control plane's, which may be in another time zone: so it is the period in
// any time zone. Its start and its end are compared on their own, as daylight
// saving time can begin in between.
func isConfiguredPeriod(row database.BudgetSpend, p budgetPeriodConfig, now time.Time) bool {
	var startOK, endOK bool
	for offset := minUTCOffset; offset <= maxUTCOffset; offset += utcOffsetStep {
		zone := time.FixedZone("", int(offset/time.Second))
		starts := []*time.Time{p.start}
		if p.start != nil {
			// Its day of the month, too, is that of a time zone.
			local := p.start.In(zone)
			starts = append(starts, &local)
		}
		for _, anchor := range starts {
			start, end := calculateBudgetPeriod(p.kind, anchor, now.In(zone))
			startOK = startOK || row.PeriodStart == start.Unix()
			endOK = endOK || row.PeriodEnd == end.Unix()
		}
	}
	return startOK && endOK
}

// restore adds the stored spend to what was recorded since the start. After a
// sync the control plane's figures stand and it does nothing.
//
// A row counts only in the period the LLM's config gives now (configured), as
// the limit until a sync is the config's too: spend from before the kind or
// the start date changed says nothing about that limit. The entry then has the
// row's bounds, not those of this gateway's time zone: they are the control
// plane's, and its next figure is for the same ones.
func (s *LLMBudgetSpend) restore(rows []database.BudgetSpend, configured map[uint]budgetPeriodConfig) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unread = false
	if s.synced {
		return
	}
	first := !s.restored
	s.restored = true
	now := s.now()
	for _, r := range rows {
		id, err := strconv.ParseUint(r.SpendKey, 10, 64)
		if err != nil {
			continue
		}
		p, known := configured[uint(id)]
		if !known || !isConfiguredPeriod(r, p, now) {
			continue
		}
		e := &llmSpend{start: time.Unix(r.PeriodStart, 0), end: time.Unix(r.PeriodEnd, 0), spent: r.Spent}
		if old := s.llms[uint(id)]; old != nil {
			if old.start.After(e.end) {
				continue // the next period has begun meanwhile
			}
			if first {
				e.spent += old.spent
			} else {
				// Restored before: the count here has what was stored.
				e.spent = max(e.spent, old.spent)
			}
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
