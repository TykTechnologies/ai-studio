package spendanomaly

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// RollupRetention is how long hourly rollups are kept: the 4-week
	// baselines plus the window and a margin.
	RollupRetention = 35 * 24 * time.Hour
	// DefaultRollInterval is how often the roller runs.
	DefaultRollInterval = time.Minute
	// rollSettleCycles is how many cycles a chat record id must have been
	// visible before the cursor passes it. Rows above the cursor are looked
	// at again every cycle, so one whose transaction commits after rows with
	// higher ids (several replicas or edges writing) is still rolled.
	rollSettleCycles = 2
	// backfillChunk is the span the backfill recomputes at a time.
	backfillChunk = 24 * time.Hour
	// defaultBackfillBudget bounds the backfill work of one cycle, so the
	// incremental roll keeps its one-minute lag while the backfill runs.
	defaultBackfillBudget = 20 * time.Second
	// pruneEvery is how often rollups past retention are deleted.
	pruneEvery = time.Hour
	// rollupInsertBatch bounds one INSERT of rollup rows.
	rollupInsertBatch = 500
)

// Roller keeps spend_rollup_hours: every hour's usage per scope (App, LLM,
// Team, org) and currency, recomputed from llm_chat_records. It runs on the
// leader every minute:
//
//   - New chat records (by id, above the cursor in spend_anomaly_state) mark
//     the hours their time_stamp falls in dirty, and each dirty hour is
//     recomputed in full and replaced (SET, never +=). Late edge rows
//     (EC-3), replays (EC-4, deduplicated upstream) and repricing (EC-2)
//     therefore go through the same path, and a rollup always equals a sum
//     over the raw rows.
//   - On first start, and after a price recalculation
//     (replicas.SignalSpendRecalculated), it backfills the retained 35 days,
//     newest first, a day at a time, within a time budget per cycle, so
//     start-up never waits for it (EC-31). backfill_done_at marks the end.
//   - Rows for an hour at or before the hour watermark (already evaluated)
//     are counted as late (metric aistudio_spend_anomaly_late_rows_total).
//     The count is held in memory above the cursor, so a restart or leader
//     change counts the late rows of the last rollSettleCycles cycles again;
//     the rollups themselves are exact.
//
// Every replica prunes rollups older than RollupRetention.
type Roller struct {
	db *gorm.DB
	// now is the clock; isLeader gates the writes (replicas.IsLeader).
	now      Clock
	isLeader func() bool
	interval time.Duration
	// backfillBudget bounds the backfill time of one cycle (0: no bound).
	backfillBudget time.Duration

	// mu serializes cycles (the loop, OnLeading and the harness).
	mu sync.Mutex
	// recentMax is the highest chat record id seen at each recent cycle,
	// oldest first; the cursor moves to the oldest once it has settled.
	recentMax []uint
	// seenMax is the highest id already counted for late rows.
	seenMax   uint
	lastPrune time.Time
	// recalc is set by a price recalculation: the next leader cycle
	// restarts the backfill.
	recalc   atomic.Bool
	lateRows atomic.Int64

	cancel      context.CancelFunc
	done        chan struct{}
	stopLeading func()
	stopRecalc  func()
}

// NewRoller returns a roller on db with the default clock, leadership and
// interval.
func NewRoller(db *gorm.DB) *Roller {
	return &Roller{
		db:             db,
		now:            time.Now,
		isLeader:       replicas.IsLeader,
		interval:       DefaultRollInterval,
		backfillBudget: defaultBackfillBudget,
	}
}

// Start runs the roller in the background until Stop. It returns at once;
// the backfill runs in the background cycles.
func (r *Roller) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.done = make(chan struct{})
	becameLeader := make(chan struct{}, 1)
	r.stopRecalc = replicas.OnSignal(replicas.SignalSpendRecalculated, func() { r.recalc.Store(true) })
	r.stopLeading = replicas.OnLeading(func() {
		select {
		case becameLeader <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(r.done)
		safe.Loop("spend rollups", ctx.Done(), func() { r.loop(ctx, becameLeader) })
	}()
}

func (r *Roller) loop(ctx context.Context, becameLeader <-chan struct{}) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if err := r.Cycle(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Log.Error().Err(err).Msg("Spend rollup cycle failed; retrying next cycle")
		}
		select {
		case <-ctx.Done():
			return
		case <-becameLeader:
		case <-ticker.C:
		}
	}
}

// Stop stops the background loop and waits for the cycle in flight.
func (r *Roller) Stop() {
	if r.stopLeading != nil {
		r.stopLeading()
	}
	if r.stopRecalc != nil {
		r.stopRecalc()
	}
	if r.cancel != nil {
		r.cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			logger.Log.Warn().Msg("Spend rollup stop timed out")
		}
	}
}

// LateRows is how many late chat records this roller has counted.
func (r *Roller) LateRows() int64 { return r.lateRows.Load() }

// Cycle runs one roller cycle: prune (every replica), then, on the leader
// only, roll the dirty hours and do a slice of the backfill.
func (r *Roller) Cycle(ctx context.Context) error {
	return r.cycle(ctx, r.backfillBudget)
}

// CatchUp rolls every new row and finishes the backfill in one call (the
// harness's evaluate endpoint, and tests), ignoring the per-cycle budget.
func (r *Roller) CatchUp(ctx context.Context) error {
	return r.cycle(ctx, 0)
}

// cycle is Cycle with a backfill budget (0: until done).
func (r *Roller) cycle(ctx context.Context, backfillBudget time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	start := time.Now()
	defer func() { metrics.ObserveSpendAnomalyRun(ctx, "roll", time.Since(start).Seconds()) }()

	now := r.now().UTC()
	if err := r.pruneIfDue(ctx, now); err != nil {
		return err
	}
	if !r.isLeader() {
		// The next leadership starts from the stored cursor.
		r.recentMax, r.seenMax = nil, 0
		return nil
	}
	st, err := r.loadState(ctx, now)
	if err != nil {
		return err
	}
	if r.recalc.Swap(false) {
		if err := r.restartBackfill(ctx, &st, now); err != nil {
			r.recalc.Store(true)
			return err
		}
	}
	if err := r.rollNew(ctx, &st); err != nil {
		return err
	}
	return r.backfill(ctx, &st, now, backfillBudget)
}

// loadState reads the state row, initialising the roller's part of it on
// first start: the cursor at the current last chat record, and a backfill
// of everything before it. The lifecycle may have created the row first
// (with a watermark only), so a row with neither backfill_from nor
// backfill_done_at counts as not started, whoever created it.
func (r *Roller) loadState(ctx context.Context, now time.Time) (models.SpendAnomalyState, error) {
	db := r.db.WithContext(ctx)
	var st models.SpendAnomalyState
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&models.SpendAnomalyState{ID: models.SpendAnomalyStateID, UpdatedAt: now}).Error; err != nil {
		return st, err
	}
	if err := db.First(&st, models.SpendAnomalyStateID).Error; err != nil {
		return st, err
	}
	if st.BackfillFrom == nil && st.BackfillDoneAt == nil {
		maxID, err := r.maxChatRecordID(db)
		if err != nil {
			return st, err
		}
		from := nextHour(now)
		// Conditional, so only one initialisation wins.
		res := db.Model(&models.SpendAnomalyState{}).
			Where("id = ? AND backfill_from IS NULL AND backfill_done_at IS NULL", models.SpendAnomalyStateID).
			Updates(map[string]any{"roll_cursor_id": maxID, "backfill_from": from, "updated_at": now})
		if res.Error != nil {
			return st, res.Error
		}
		if res.RowsAffected > 0 {
			logger.Log.Info().Uint("cursor", maxID).Msg("Spend rollups: backfilling the last 35 days in the background")
		}
		if err := db.First(&st, models.SpendAnomalyStateID).Error; err != nil {
			return st, err
		}
	}
	if r.seenMax < st.RollCursorID {
		r.seenMax = st.RollCursorID
	}
	return st, nil
}

// restartBackfill makes the backfill recompute the whole retention again
// (stored costs were rewritten by a price recalculation).
func (r *Roller) restartBackfill(ctx context.Context, st *models.SpendAnomalyState, now time.Time) error {
	from := nextHour(now)
	st.BackfillFrom, st.BackfillDoneAt = &from, nil
	logger.Log.Info().Msg("Spend rollups: prices were recalculated; rebuilding the last 35 days")
	return r.db.WithContext(ctx).Model(st).Updates(map[string]any{
		"backfill_from": from, "backfill_done_at": nil, "updated_at": now,
	}).Error
}

// dirtyHour is an hour with new chat records, and how many of them were not
// seen before.
type dirtyHour struct {
	Hour string
	New  int64
}

// rollNew recomputes the hours of the rows above the cursor, counts the late
// ones, and moves the cursor past the rows that have settled.
func (r *Roller) rollNew(ctx context.Context, st *models.SpendAnomalyState) error {
	db := r.db.WithContext(ctx)
	maxID, err := r.maxChatRecordID(db)
	if err != nil {
		return err
	}
	if maxID > st.RollCursorID {
		var dirty []dirtyHour
		err := db.Model(&models.LLMChatRecord{}).
			Select(hourBucketSQL(db)+" AS hour, SUM(CASE WHEN id > ? THEN 1 ELSE 0 END) AS new", r.seenMax).
			Where("id > ? AND id <= ?", st.RollCursorID, maxID).
			Group(hourBucketSQL(db)).Scan(&dirty).Error
		if err != nil {
			return fmt.Errorf("finding dirty rollup hours: %w", err)
		}
		var late int64
		for _, d := range dirty {
			h, err := parseHourBucket(d.Hour)
			if err != nil {
				return err
			}
			if err := r.recompute(ctx, h, h.Add(time.Hour)); err != nil {
				return err
			}
			if st.HourWatermark != nil && !h.After(st.HourWatermark.UTC()) {
				late += d.New
			}
		}
		if late > 0 {
			r.lateRows.Add(late)
			metrics.RecordSpendAnomalyLateRows(ctx, late)
			logger.Log.Warn().Int64("rows", late).Msg("Spend rollups: chat records arrived for hours already evaluated; they are rolled up but those hours are not evaluated again")
		}
		r.seenMax = maxID
	}

	r.recentMax = append(r.recentMax, maxID)
	if len(r.recentMax) <= rollSettleCycles {
		return nil
	}
	target := r.recentMax[0]
	r.recentMax = r.recentMax[1:]
	if target <= st.RollCursorID {
		return nil
	}
	st.RollCursorID = target
	return db.Model(st).Updates(map[string]any{"roll_cursor_id": target, "updated_at": r.now().UTC()}).Error
}

// backfill recomputes the retention a day at a time, newest first, within
// the cycle's budget, and marks it done when it reaches the retention.
func (r *Roller) backfill(ctx context.Context, st *models.SpendAnomalyState, now time.Time, budget time.Duration) error {
	if st.BackfillDoneAt != nil || st.BackfillFrom == nil {
		return nil
	}
	db := r.db.WithContext(ctx)
	limit := now.Truncate(time.Hour).Add(-RollupRetention)
	started := time.Now()
	for {
		to := st.BackfillFrom.UTC()
		if !to.After(limit) {
			done := r.now().UTC()
			st.BackfillDoneAt = &done
			logger.Log.Info().Msg("Spend rollups: backfill complete")
			return db.Model(st).Updates(map[string]any{"backfill_done_at": done, "updated_at": done}).Error
		}
		from := to.Add(-backfillChunk)
		if from.Before(limit) {
			from = limit
		}
		if err := r.recompute(ctx, from, to); err != nil {
			return err
		}
		st.BackfillFrom = &from
		if err := db.Model(st).Updates(map[string]any{"backfill_from": from, "updated_at": r.now().UTC()}).Error; err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if budget > 0 && time.Since(started) >= budget {
			return nil
		}
	}
}

// rollupScope is how one scope type is grouped from llm_chat_records.
type rollupScope struct {
	typ string
	// id is the scope id expression; where limits the rows to the scope.
	id, where string
}

var rollupScopes = []rollupScope{
	{models.SpendScopeApp, "app_id", "app_id > 0"},
	{models.SpendScopeLLM, "llm_id", "llm_id > 0"},
	{models.SpendScopeTeam, "team_id", "team_id IS NOT NULL"},
	{models.SpendScopeOrg, "0", ""},
}

// rollupRow is one computed rollup.
type rollupRow struct {
	Hour             string
	Currency         string
	ScopeID          uint
	Cost             float64
	PromptTokens     int64
	ResponseTokens   int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	Requests         int64
}

// recompute replaces the rollups of the hours in [from, to) with sums over
// the chat records in them, for every scope type, in one transaction.
// Failed or zero-token calls count as requests (EC-5); currencies are kept
// apart (EC-7).
func (r *Roller) recompute(ctx context.Context, from, to time.Time) error {
	db := r.db.WithContext(ctx)
	now := r.now().UTC()
	var out []models.SpendRollupHour
	for _, sc := range rollupScopes {
		q := recomputeQuery(db, sc, from, to)
		var rows []rollupRow
		if err := q.Scan(&rows).Error; err != nil {
			return fmt.Errorf("rolling up %s spend: %w", sc.typ, err)
		}
		for _, row := range rows {
			h, err := parseHourBucket(row.Hour)
			if err != nil {
				return err
			}
			out = append(out, models.SpendRollupHour{
				ScopeType: sc.typ, ScopeID: row.ScopeID, Hour: h, Currency: row.Currency,
				Cost: row.Cost, PromptTokens: row.PromptTokens, ResponseTokens: row.ResponseTokens,
				CacheReadTokens: row.CacheReadTokens, CacheWriteTokens: row.CacheWriteTokens,
				Requests: row.Requests, UpdatedAt: now,
			})
		}
	}
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("hour >= ? AND hour < ?", from, to).Delete(&models.SpendRollupHour{}).Error; err != nil {
			return err
		}
		if len(out) == 0 {
			return nil
		}
		return tx.CreateInBatches(out, rollupInsertBatch).Error
	})
}

// pruneIfDue deletes rollups past retention, at most every pruneEvery.
func (r *Roller) pruneIfDue(ctx context.Context, now time.Time) error {
	if !r.lastPrune.IsZero() && now.Sub(r.lastPrune) < pruneEvery {
		return nil
	}
	cutoff := now.Truncate(time.Hour).Add(-RollupRetention)
	if err := r.db.WithContext(ctx).Where("hour < ?", cutoff).Delete(&models.SpendRollupHour{}).Error; err != nil {
		return fmt.Errorf("pruning spend rollups: %w", err)
	}
	r.lastPrune = now
	return nil
}

func (r *Roller) maxChatRecordID(db *gorm.DB) (uint, error) {
	var maxID uint
	err := db.Model(&models.LLMChatRecord{}).Select("COALESCE(MAX(id), 0)").Scan(&maxID).Error
	return maxID, err
}

// hourBucketLayout is the hour of a chat record as hourBucketSQL renders it.
const hourBucketLayout = "2006-01-02T15:00:00Z"

// hourBucketSQL renders a chat record's UTC hour as hourBucketLayout.
func hourBucketSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return `to_char(date_trunc('hour', time_stamp AT TIME ZONE 'UTC'), 'YYYY-MM-DD"T"HH24:00:00"Z"')`
	}
	return `strftime('%Y-%m-%dT%H:00:00Z', time_stamp)`
}

// recomputeQuery sums one scope's chat records per hour and currency in the
// hours [from, to). On SQLite the soft-delete predicate is written as
// +deleted_at so it can't use an index: without ANALYZE (Studio never runs it)
// the planner would otherwise pick idx_llm_chat_records_deleted_at over the
// time index, a full scan.
func recomputeQuery(db *gorm.DB, sc rollupScope, from, to time.Time) *gorm.DB {
	group := "1, 2, 3"
	if sc.id == "0" {
		group = "1, 2"
	}
	q := db.Model(&models.LLMChatRecord{})
	if db.Dialector.Name() != "postgres" {
		q = db.Unscoped().Model(&models.LLMChatRecord{}).Where("+deleted_at IS NULL")
	}
	q = q.Select(hourBucketSQL(db)+" AS hour, "+budget.CurrencySQL+" AS currency, "+sc.id+" AS scope_id, "+
		"COALESCE(SUM(cost), 0) AS cost, "+
		"COALESCE(SUM(prompt_tokens), 0) AS prompt_tokens, "+
		"COALESCE(SUM(response_tokens), 0) AS response_tokens, "+
		"COALESCE(SUM(cache_read_prompt_tokens), 0) AS cache_read_tokens, "+
		"COALESCE(SUM(cache_write_prompt_tokens), 0) AS cache_write_tokens, "+
		"COUNT(*) AS requests").
		Where(hourRangeSQL(db), hourRangeArgs(db, from, to)...)
	if sc.where != "" {
		q = q.Where(sc.where)
	}
	return q.Group(group)
}

// hourRangeSQL selects the chat records in the hours [from, to). On
// Postgres it is a time_stamp range (indexed). SQLite stores time_stamp as
// text in the writer's zone, so a text range on it disagrees with the UTC
// hour (EC: Studio writes local time); there the range is on the rendered
// UTC hour, whose layout sorts as time does.
func hourRangeSQL(db *gorm.DB) string {
	if db.Dialector.Name() == "postgres" {
		return "time_stamp >= ? AND time_stamp < ?"
	}
	// SQLite keeps time_stamp as text in the writer's zone. The bucket range
	// is exact; the text range, widened by sqliteZoneSlack on each side,
	// keeps idx_llm_chat_records_time in use.
	b := hourBucketSQL(db)
	return "time_stamp >= ? AND time_stamp < ? AND " + b + " >= ? AND " + b + " < ?"
}

// sqliteZoneSlack covers every UTC offset (-12h to +14h) with a margin.
const sqliteZoneSlack = 15 * time.Hour

func hourRangeArgs(db *gorm.DB, from, to time.Time) []any {
	if db.Dialector.Name() == "postgres" {
		return []any{from, to}
	}
	return []any{
		from.UTC().Add(-sqliteZoneSlack), to.UTC().Add(sqliteZoneSlack),
		from.UTC().Format(hourBucketLayout), to.UTC().Format(hourBucketLayout),
	}
}

func parseHourBucket(s string) (time.Time, error) {
	t, err := time.Parse(hourBucketLayout, s)
	if err != nil {
		return t, fmt.Errorf("reading a rollup hour %q: %w", s, err)
	}
	return t.UTC(), nil
}

// nextHour is the start of the hour after now's.
func nextHour(now time.Time) time.Time { return now.UTC().Truncate(time.Hour).Add(time.Hour) }
