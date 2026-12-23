package services

import (
	"cmp"
	"slices"
	"strconv"
	"sync"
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
// plane's figure, so a write only raises the figure of its period, except after
// a price recalculation: the control plane's figure then stands, even if lower,
// against what was stored before. Nothing else lowers a figure within its
// period: a budget reset, or another change of the period, gives other bounds,
// and each period has its own row.

// budgetSpendLLM is the scope of an LLM's spend in budget_spends; the others
// are the identity budgets' (models.IdentityBudgetUser and so on).
const budgetSpendLLM = "llm"

// spendMarks are the keys of a set whose spend is not stored yet. The lock of
// the set guards them.
type spendMarks[K comparable] map[K]spendMark

// spendMark is when the control plane last recalculated the spend, if that is
// not stored either, and of which period (unix seconds).
type spendMark struct {
	recalculated time.Time
	start, end   int64
}

func (m spendMarks[K]) add(k K) { m[k] = m[k] }

// addFigure marks k's figure in the period [start, end], recalculated then (or
// zero).
func (m spendMarks[K]) addFigure(k K, recalculated time.Time, start, end int64) {
	mark := m[k]
	if recalculated.After(mark.recalculated) {
		mark = spendMark{recalculated, start, end}
	}
	m[k] = mark
}

// row returns the row to store for a marked spend. A recalculation of another
// period says nothing about this one.
func (m spendMark) row(scope, key string, start, end time.Time, spent float64) spendRow {
	r := newSpendRow(scope, key, start, end, spent, m.recalculated)
	if r.PeriodStart != m.start || r.PeriodEnd != m.end {
		r.recalculated = time.Time{}
	}
	return r
}

// recalculatedNow is the mark of a sync's figure: now after a price
// recalculation, else none.
func recalculatedNow(recalculated bool) time.Time {
	if !recalculated {
		return time.Time{}
	}
	return spendClock.now()
}

// spendClock gives the times of spend and of recalculations. It is this
// gateway's clock, but never goes back while the process runs, so the order of
// its own times is right whatever happens to the clock. In UTC, as SQLite
// compares times as text.
var spendClock monotonicClock

type monotonicClock struct {
	mu   sync.Mutex
	last time.Time
	wall func() time.Time // time.Now, but for tests
}

func (c *monotonicClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	wall := time.Now
	if c.wall != nil {
		wall = c.wall
	}
	t := wall().UTC().Round(0)
	if !t.After(c.last) {
		t = c.last.Add(time.Nanosecond)
	}
	c.last = t
	return t
}

// spendRow is one spend to store. If it was recalculated, it replaces a higher
// figure that was taken before or at that time, but not one that another
// gateway took since: that one has the new prices, or is replaced when that
// gateway gets the recalculation. (One that is stopped before it does leaves a
// figure at the old prices, which counts too much for a restarted gateway until
// its first sync.)
//
// The other gateway's time is of its own clock. A time that is still to come,
// from a clock that was ahead or was set back, says nothing: the recalculated
// figure then replaces it too.
type spendRow struct {
	database.BudgetSpend
	recalculated time.Time
}

// id is the row's key in the table.
func (r spendRow) id() [2]string { return [2]string{r.Scope, r.SpendKey} }

func newSpendRow(scope, key string, start, end time.Time, spent float64, recalculated time.Time) spendRow {
	return spendRow{BudgetSpend: database.BudgetSpend{Scope: scope, SpendKey: key, PeriodStart: start.Unix(), PeriodEnd: end.Unix(),
		Spent: spent, UpdatedAt: spendClock.now()}, recalculated: recalculated}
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
	for len(rows) > 0 {
		// The next rows that are written the same way.
		recalculated, batch := rows[0].recalculated, []database.BudgetSpend{}
		for len(rows) > 0 && rows[0].recalculated.Equal(recalculated) && len(batch) < budgetSpendBatch {
			batch, rows = append(batch, rows[0].BudgetSpend), rows[1:]
		}
		// A stored figure that stays keeps its time, too.
		replaces := gorm.Expr("excluded.spent >= budget_spends.spent")
		if !recalculated.IsZero() {
			replaces = gorm.Expr("excluded.spent >= budget_spends.spent OR budget_spends.updated_at <= ? OR budget_spends.updated_at > ?",
				recalculated, spendClock.now())
		}
		if err := tx.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "scope"}, {Name: "spend_key"}, {Name: "period_start"}, {Name: "period_end"}},
			Where:     clause.Where{Exprs: []clause.Expression{replaces}},
			DoUpdates: clause.AssignmentColumns([]string{"spent", "updated_at"})}).Create(&batch).Error; err != nil {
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

// endedSpendEvery is how often a running gateway deletes the spend of periods
// that have ended; it also does so at its start.
const endedSpendEvery = time.Hour

// endedSpendKept is how long the spend of an ended period stays: the clock of
// another gateway on the database can be behind.
const endedSpendKept = 48 * time.Hour

// deleteEndedBudgetSpend deletes the spend of periods that have ended for every
// gateway on the database.
func deleteEndedBudgetSpend(db *gorm.DB, now time.Time) error {
	return db.Where("period_end < ?", now.Add(-endedSpendKept).Unix()).Delete(&database.BudgetSpend{}).Error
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
	for id, mark := range s.unsaved {
		if e := s.llms[id]; e != nil {
			rows = append(rows, mark.row(budgetSpendLLM, llmSpendKey(id), e.start, e.end, e.spent))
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
		s.unsaved.addFigure(uint(id), r.recalculated, r.PeriodStart, r.PeriodEnd)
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

// newerSpend reports whether a, not b, is the spend to go on from, of two rows
// of an LLM's configured period. Rows that begin further apart than the time
// zones are of two periods, and the later one counts. Else they are the same
// period in two time zones, from gateways that had a sync and that had none:
// the higher one counts, so a gateway that knows little opens no used-up
// budget. After a recalculation that can be one at the old prices, which counts
// too much until the first sync.
func newerSpend(a, b database.BudgetSpend) bool {
	if apart := time.Duration(a.PeriodStart-b.PeriodStart) * time.Second; apart.Abs() > maxUTCOffset-minUTCOffset {
		return apart > 0
	}
	return a.Spent > b.Spent
}

// restore adds the stored spend to what was recorded since the start. After a
// sync the control plane's figures stand and it does nothing.
//
// A row counts only in the period the LLM's config gives now (configured), as
// the limit until a sync is the config's too: spend from before the kind or
// the start date changed says nothing about that limit. The entry then has the
// row's bounds, not those of this gateway's time zone: they are the control
// plane's, and its next figure is for the same ones. One row counts of several
// (newerSpend), never their sum.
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
	best := make(map[uint]database.BudgetSpend, len(rows))
	for _, r := range rows {
		id, err := strconv.ParseUint(r.SpendKey, 10, 64)
		if err != nil {
			continue
		}
		p, known := configured[uint(id)]
		if !known || !isConfiguredPeriod(r, p, now) {
			continue
		}
		if other, ok := best[uint(id)]; !ok || newerSpend(r, other) {
			best[uint(id)] = r
		}
	}
	for id, r := range best {
		e := &llmSpend{start: time.Unix(r.PeriodStart, 0), end: time.Unix(r.PeriodEnd, 0), spent: r.Spent}
		if old := s.llms[id]; old != nil {
			switch {
			case old.start.After(e.end):
				continue // the next period has begun meanwhile
			case now.After(old.end):
				// Recorded in a period that has ended: not part of this one.
			case first:
				e.spent += old.spent
			default:
				// Restored before: the count here has what was stored.
				e.spent = max(e.spent, old.spent)
			}
			s.unsaved.add(id)
		}
		s.llms[id] = e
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
	for k, mark := range b.unsaved {
		if e := b.entries[k]; e != nil {
			rows = append(rows, mark.row(k.scope, k.key, e.start, e.end, e.spent))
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
		b.unsaved.addFigure(identityBudgetKey{r.Scope, r.SpendKey}, r.recalculated, r.PeriodStart, r.PeriodEnd)
	}
}
