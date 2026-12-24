// Package performance keeps the LLM performance rollups (TAS-135): hourly
// latency histograms and error counts per LLM, model and streaming flag,
// recomputed from llm_chat_records and proxy_logs.
package performance

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// DefaultRollInterval is how often the roller runs.
	DefaultRollInterval = time.Minute
	// rollSettleCycles is how many cycles an id must have been visible
	// before a cursor passes it. Rows above the cursor are looked at again
	// every cycle, so one whose transaction commits after rows with higher
	// ids (several replicas or edges writing) is still rolled.
	rollSettleCycles = 2
	// backfillChunk is the span the backfill recomputes at a time, and
	// backfillPause the sleep after each chunk, so the backfill reads in
	// short bursts and leaves the database to the gateway's writes.
	backfillChunk = 6 * time.Hour
	backfillPause = 250 * time.Millisecond
	// defaultBackfillBudget bounds the backfill work of one cycle, so the
	// incremental roll keeps its one-minute lag while the backfill runs.
	defaultBackfillBudget = 20 * time.Second
	// readBatch is how many chat records are read at a time.
	readBatch = 2000
	// logReadBatch is how many proxy logs one aggregate reads at a time.
	logReadBatch = 5000
	// pruneEvery is how often rollups past retention are deleted.
	pruneEvery = time.Hour
	// insertBatch bounds one INSERT of rollup rows.
	insertBatch = 500
)

// Roller keeps performance_rollup_hours and performance_router_hours (a
// router's attempts and errors per target). It runs on the leader every
// minute, the way the spend roller does (services/spendanomaly):
//
//   - New chat records and proxy logs (by id, above the cursors in
//     performance_rollup_state) mark the hours their time_stamp falls in
//     dirty, and each dirty hour is recomputed in full and replaced (SET,
//     never +=), so a rollup always equals the raw rows and two replicas,
//     or a rerun, write the same rows.
//   - On first start it records the time (timings_recorded_from: TTFT and
//     the phase timings exist only from the upgrade on) and backfills the
//     retention, newest first, backfillChunk at a time with a pause after
//     each, within a time budget per cycle. Older rows carry end-to-end
//     latency and errors only; their timing columns are NULL.
//
// Every replica prunes rollups older than the retention.
type Roller struct {
	db       *gorm.DB
	conf     config.PerformanceConfig
	now      func() time.Time
	isLeader func() bool
	interval time.Duration
	// backfillBudget bounds the backfill time of one cycle (0: no bound);
	// pause is the sleep after each backfill chunk.
	backfillBudget time.Duration
	pause          time.Duration
	// chunk is the backfill's current span: backfillChunk, halved (to
	// whole hours, at least one) each time a chunk runs past the budget.
	chunk time.Duration

	// mu serializes cycles.
	mu sync.Mutex
	// recent is the highest chat record and proxy log ids seen at each
	// recent cycle, oldest first; the cursors move to the oldest once it
	// has settled.
	recent    []cursors
	lastPrune time.Time

	cancel context.CancelFunc
	done   chan struct{}
	// stopLeading removes the OnLeading hook.
	stopLeading func()
}

type cursors struct{ chat, log uint }

// NewRoller returns a roller on db with conf (zero values take the
// defaults), the default clock, leadership and interval.
func NewRoller(db *gorm.DB, conf config.PerformanceConfig) *Roller {
	return &Roller{
		db:             db,
		conf:           withDefaults(conf),
		now:            time.Now,
		isLeader:       replicas.IsLeader,
		interval:       DefaultRollInterval,
		backfillBudget: defaultBackfillBudget,
		pause:          backfillPause,
		chunk:          backfillChunk,
	}
}

// withDefaults gives zero values in conf their defaults.
func withDefaults(conf config.PerformanceConfig) config.PerformanceConfig {
	if conf.RetentionDays <= 0 {
		conf.RetentionDays = config.DefaultPerformanceRetentionDays
	}
	if conf.MinOutputTokens <= 0 {
		conf.MinOutputTokens = config.DefaultPerformanceMinOutputTokens
	}
	if conf.MinTailSamples <= 0 {
		conf.MinTailSamples = config.DefaultPerformanceMinTailSamples
	}
	return conf
}

// Retention is how long rollups are kept.
func (r *Roller) Retention() time.Duration {
	return time.Duration(r.conf.RetentionDays) * 24 * time.Hour
}

// Start runs the roller in the background until Stop. It returns at once.
func (r *Roller) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	r.done = make(chan struct{})
	becameLeader := make(chan struct{}, 1)
	r.stopLeading = replicas.OnLeading(func() {
		select {
		case becameLeader <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(r.done)
		safe.Loop("performance rollups", ctx.Done(), func() { r.loop(ctx, becameLeader) })
	}()
}

func (r *Roller) loop(ctx context.Context, becameLeader <-chan struct{}) {
	ticker := time.NewTicker(r.interval)
	defer ticker.Stop()
	for {
		if err := r.Cycle(ctx); err != nil && !errors.Is(err, context.Canceled) {
			logger.Log.Error().Err(err).Msg("Performance rollup cycle failed; retrying next cycle")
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
	if r == nil {
		return
	}
	if r.stopLeading != nil {
		r.stopLeading()
	}
	if r.cancel != nil {
		r.cancel()
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			logger.Log.Warn().Msg("Performance rollup stop timed out")
		}
	}
}

// Cycle runs one roller cycle: prune (every replica), then, on the leader
// only, roll the dirty hours and do a slice of the backfill.
func (r *Roller) Cycle(ctx context.Context) error {
	return r.cycle(ctx, r.backfillBudget)
}

// CatchUp rolls every new row and finishes the backfill in one call
// (tests), ignoring the per-cycle budget.
func (r *Roller) CatchUp(ctx context.Context) error {
	return r.cycle(ctx, 0)
}

func (r *Roller) cycle(ctx context.Context, backfillBudget time.Duration) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now().UTC()
	if err := r.pruneIfDue(ctx, now); err != nil {
		return err
	}
	if !r.isLeader() {
		// The next leadership starts from the stored cursors.
		r.recent = nil
		return nil
	}
	st, err := r.loadState(ctx, now)
	if err != nil {
		return err
	}
	if err := r.rollNew(ctx, &st); err != nil {
		return err
	}
	return r.backfill(ctx, &st, now, backfillBudget)
}

// loadState reads the state row, initialising it on first start: the
// cursors at the current last rows, a backfill of everything before them,
// and the time timings are recorded from. Conditional, so only one
// initialisation wins.
func (r *Roller) loadState(ctx context.Context, now time.Time) (models.PerformanceRollupState, error) {
	db := r.db.WithContext(ctx)
	var st models.PerformanceRollupState
	if err := db.Clauses(clause.OnConflict{DoNothing: true}).
		Create(&models.PerformanceRollupState{ID: models.PerformanceRollupStateID, UpdatedAt: now}).Error; err != nil {
		return st, err
	}
	if err := db.First(&st, models.PerformanceRollupStateID).Error; err != nil {
		return st, err
	}
	if st.BackfillFrom != nil || st.BackfillDoneAt != nil {
		return st, nil
	}
	maxIDs, err := r.maxIDs(db)
	if err != nil {
		return st, err
	}
	from := nextHour(now)
	res := db.Model(&models.PerformanceRollupState{}).
		Where("id = ? AND backfill_from IS NULL AND backfill_done_at IS NULL", models.PerformanceRollupStateID).
		Updates(map[string]any{
			"chat_cursor_id": maxIDs.chat, "log_cursor_id": maxIDs.log,
			"backfill_from": from, "timings_recorded_from": now, "updated_at": now,
		})
	if res.Error != nil {
		return st, res.Error
	}
	if res.RowsAffected > 0 {
		logger.Log.Info().Int("days", r.conf.RetentionDays).Msg("Performance rollups: backfilling end-to-end latency and errors in the background")
	}
	err = db.First(&st, models.PerformanceRollupStateID).Error
	return st, err
}

// dirtyHours are the UTC hours of the rows of model above cursor (up to
// max).
func dirtyHours(db *gorm.DB, model any, cursor, max uint) ([]time.Time, error) {
	if max <= cursor {
		return nil, nil
	}
	var hours []string
	if err := db.Model(model).Distinct(hourBucketSQL(db)).
		Where("id > ? AND id <= ?", cursor, max).Pluck(hourBucketSQL(db), &hours).Error; err != nil {
		return nil, err
	}
	out := make([]time.Time, 0, len(hours))
	for _, h := range hours {
		t, err := parseHourBucket(h)
		if err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, nil
}

// rollNew recomputes the hours of the rows above the cursors, and moves the
// cursors past the rows that have settled.
func (r *Roller) rollNew(ctx context.Context, st *models.PerformanceRollupState) error {
	db := r.db.WithContext(ctx)
	maxIDs, err := r.maxIDs(db)
	if err != nil {
		return err
	}
	chatHours, err := dirtyHours(db, &models.LLMChatRecord{}, st.ChatCursorID, maxIDs.chat)
	if err != nil {
		return fmt.Errorf("finding dirty performance hours: %w", err)
	}
	logHours, err := dirtyHours(db, &models.ProxyLog{}, st.LogCursorID, maxIDs.log)
	if err != nil {
		return fmt.Errorf("finding dirty performance hours: %w", err)
	}
	seen := map[time.Time]bool{}
	for _, h := range append(chatHours, logHours...) {
		if seen[h] {
			continue
		}
		seen[h] = true
		if err := r.recompute(ctx, h, h.Add(time.Hour), time.Time{}); err != nil {
			return err
		}
	}

	r.recent = append(r.recent, maxIDs)
	if len(r.recent) <= rollSettleCycles {
		return nil
	}
	target := r.recent[0]
	r.recent = r.recent[1:]
	if target.chat <= st.ChatCursorID && target.log <= st.LogCursorID {
		return nil
	}
	st.ChatCursorID = max(st.ChatCursorID, target.chat)
	st.LogCursorID = max(st.LogCursorID, target.log)
	return db.Model(st).Updates(map[string]any{
		"chat_cursor_id": st.ChatCursorID, "log_cursor_id": st.LogCursorID, "updated_at": r.now().UTC(),
	}).Error
}

// backfill recomputes the retention backfillChunk at a time, newest first,
// within the cycle's budget, and marks it done when it reaches the
// retention. A chunk also gets the budget for itself, checked between two
// pages: a chunk still reading when it runs out is dropped unwritten, and
// the chunks are halved from the next cycle on, so the backfill still moves on
// a busy install. A one-hour chunk always runs to its end.
func (r *Roller) backfill(ctx context.Context, st *models.PerformanceRollupState, now time.Time, budget time.Duration) error {
	if st.BackfillDoneAt != nil || st.BackfillFrom == nil {
		return nil
	}
	db := r.db.WithContext(ctx)
	limit := now.Truncate(time.Hour).Add(-r.Retention())
	started := time.Now()
	for {
		to := st.BackfillFrom.UTC()
		if !to.After(limit) {
			done := r.now().UTC()
			st.BackfillDoneAt = &done
			logger.Log.Info().Msg("Performance rollups: backfill complete")
			return db.Model(st).Updates(map[string]any{"backfill_done_at": done, "updated_at": done}).Error
		}
		chunk := r.chunk
		if chunk <= 0 {
			chunk = backfillChunk
		}
		from := to.Add(-chunk)
		if from.Before(limit) {
			from = limit
		}
		// A chunk starts only with budget left, and may itself take up
		// to the budget: one cycle takes less than twice the budget.
		var deadline time.Time
		if budget > 0 && chunk > time.Hour {
			deadline = time.Now().Add(budget)
		}
		if err := r.recompute(ctx, from, to, deadline); err != nil {
			if errors.Is(err, errOverBudget) {
				r.chunk = max(chunk/time.Hour/2, 1) * time.Hour
				logger.Log.Info().Dur("chunk", r.chunk).Msg("Performance rollups: backfill chunk over the cycle's budget, halving it")
				return nil
			}
			return err
		}
		st.BackfillFrom = &from
		if err := db.Model(st).Updates(map[string]any{"backfill_from": from, "updated_at": r.now().UTC()}).Error; err != nil {
			return err
		}
		if budget > 0 && time.Since(started) >= budget {
			return nil
		}
		if r.pause > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(r.pause):
			}
		} else if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// pruneIfDue deletes rollups past retention, at most every pruneEvery.
func (r *Roller) pruneIfDue(ctx context.Context, now time.Time) error {
	if !r.lastPrune.IsZero() && now.Sub(r.lastPrune) < pruneEvery {
		return nil
	}
	cutoff := now.Truncate(time.Hour).Add(-r.Retention())
	for _, m := range []any{&models.PerformanceRollupHour{}, &models.PerformanceRouterHour{}} {
		if err := r.db.WithContext(ctx).Where("hour < ?", cutoff).Delete(m).Error; err != nil {
			return fmt.Errorf("pruning performance rollups: %w", err)
		}
	}
	r.lastPrune = now
	return nil
}

func (r *Roller) maxIDs(db *gorm.DB) (cursors, error) {
	var c cursors
	if err := db.Model(&models.LLMChatRecord{}).Select("COALESCE(MAX(id), 0)").Scan(&c.chat).Error; err != nil {
		return c, err
	}
	err := db.Model(&models.ProxyLog{}).Select("COALESCE(MAX(id), 0)").Scan(&c.log).Error
	return c, err
}

// nextHour is the start of the hour after now's.
func nextHour(now time.Time) time.Time { return now.UTC().Truncate(time.Hour).Add(time.Hour) }
