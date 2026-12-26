package ledger

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	rollInterval = 15 * time.Second
	keepInterval = time.Minute // prices, the lag, and whether something is to be pruned
	// rollWorkers sessions are computed at a time, so a long one does not hold up
	// the others. See workersFor.
	rollWorkers = 8
	rollFetch   = 500
	// A worker writes up to groupSize sessions of an App and user together, so
	// their days are written once. It does not collect them for longer than
	// groupTime.
	groupSize = 50
	groupTime = 5 * time.Second
	// A session that took slowRoll or longer waits slowFactor times that before
	// it is computed again.
	slowRoll   = 5 * time.Second
	slowFactor = 20
	// A session that failed waits for as long as it has waited, within these.
	rollRetry    = 5 * time.Minute
	rollRetryMax = 6 * time.Hour
)

// roller keeps the rollups up to date, on the leading replica: it computes the
// sessions that requests ask for (models.RequestLedgerRolls) from all their rows
// and replaces what is stored of them.
type roller struct {
	db     *gorm.DB
	leader partition.Leader
	now    func() time.Time // time.Now, except in tests
	limit  sizeLimit

	prices   atomic.Pointer[priceList]
	keys     atomic.Pointer[map[int32]*contextledger.Key] // see fingerprintKeys
	repriced atomic.Bool                                  // stored costs changed

	mu      sync.Mutex
	waiting [][]models.LedgerRollRequest // groups
	taken   map[models.SessionKey]bool   // in waiting or being computed
	slow    map[models.SessionKey]time.Time
	over    map[models.SessionKey]bool // reported by isOver
	pruned  time.Time
}

func newRoller(db *gorm.DB, leader partition.Leader) *roller {
	return &roller{db: dbhold.Unheld(db), leader: leader, now: time.Now, limit: sizeLimit{maxCalls, maxBlocks},
		taken: map[models.SessionKey]bool{}, over: map[models.SessionKey]bool{}, slow: map[models.SessionKey]time.Time{}}
}

// StartRoller keeps the rollups of the ledger up to date and prunes them, on the
// leading replica, until stop. It goes on while the ledger is off, for what was
// stored before. In Community Edition it does nothing.
//
// stop has to be called before the lease is released.
func StartRoller(db *gorm.DB, leader partition.Leader) (stop func()) {
	if !config.IsEnterprise() {
		return func() {}
	}
	r := newRoller(db, leader)
	ctx, cancel := context.WithCancel(context.Background())
	stopSignal := replicas.OnSignal(replicas.SignalSpendRecalculated, func() { r.repriced.Store(true) })
	var done sync.WaitGroup
	every := func(name string, interval time.Duration, step func(context.Context) error) {
		done.Add(1)
		go func() {
			defer done.Done()
			safe.Loop("context ledger "+name, ctx.Done(), func() {
				ticker := time.NewTicker(interval)
				defer ticker.Stop()
				for {
					if err := step(ctx); err != nil && ctx.Err() == nil {
						logger.Errorf("Context ledger: %s failed, next attempt in %s: %v", name, interval, err)
					}
					select {
					case <-ctx.Done():
						return
					case <-ticker.C:
					}
				}
			})
		}()
	}
	every("upkeep", keepInterval, r.keep)
	for range workersFor(db) {
		every("rollups", rollInterval, r.work)
	}
	return func() {
		stopSignal()
		cancel()
		stopped := make(chan struct{})
		go func() {
			done.Wait()
			close(stopped)
		}()
		waitFor(stopped, "the rollups")
	}
}

// workersFor is how many sessions are computed at a time. SQLite has one writer.
// Each worker takes a connection, and a pool with a limit
// (DATABASE_MAX_OPEN_CONNS) has at least half of them left for the rest of
// Studio.
func workersFor(db *gorm.DB) int {
	if isSQLite(db) {
		return 1
	}
	pool, err := db.DB()
	if err != nil {
		return 1
	}
	if limit := pool.Stats().MaxOpenConnections; limit > 0 {
		return max(min(rollWorkers, limit/2), 1)
	}
	return rollWorkers
}

// keep does what is due once in a while.
func (r *roller) keep(ctx context.Context) error {
	if !r.leader.IsLeader() {
		metrics.SetLedgerRollupLag(0) // the leader's
		return nil
	}
	db, now := r.db.WithContext(ctx), r.now().UTC().Truncate(time.Microsecond)
	prices, err := loadPriceList(ctx, db)
	if err != nil {
		return err
	}
	r.prices.Store(&prices)
	r.keys.Store(nil)
	if r.repriced.Swap(false) {
		on, err := models.LedgerEnabled(db)
		if err == nil && on {
			err = requestAll(ctx, db, now)
		}
		if err != nil {
			r.repriced.Store(true)
			return err
		}
	}
	var oldest []time.Time
	if err := db.Model(&models.LedgerRollRequest{}).Order("queued_at").Limit(1).Pluck("queued_at", &oldest).Error; err != nil {
		return err
	}
	lag := time.Duration(0)
	if len(oldest) > 0 {
		lag = max(now.Sub(oldest[0]), 0)
	}
	metrics.SetLedgerRollupLag(lag)
	r.mu.Lock()
	maps.DeleteFunc(r.slow, func(_ models.SessionKey, until time.Time) bool { return !now.Before(until) })
	r.mu.Unlock()
	if now.Sub(r.pruned) >= pruneInterval {
		if err := r.prune(ctx, now); err != nil {
			return err
		}
		r.pruned = now
	}
	return nil
}

// work computes what is due until nothing is left that no other worker has.
func (r *roller) work(ctx context.Context) error {
	for ctx.Err() == nil && r.leader.IsLeader() {
		group, err := r.next(ctx)
		if err != nil || group == nil {
			return err
		}
		if err := r.rollTaken(ctx, group); err != nil {
			return err
		}
	}
	return ctx.Err()
}

// rollTaken is roll for a group from next, which it gives back.
func (r *roller) rollTaken(ctx context.Context, group []models.LedgerRollRequest) error {
	defer func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		for i := range group {
			delete(r.taken, keyOf(&group[i]))
		}
	}()
	return r.roll(ctx, group)
}

func keyOf(r *models.LedgerRollRequest) models.SessionKey {
	return models.SessionKey{AppID: r.AppID, UserID: r.UserID, SessionID: r.SessionID}
}

// next takes a group of due requests of one App and user, nil for none.
func (r *roller) next(ctx context.Context) ([]models.LedgerRollRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.waiting) == 0 {
		if err := r.fetch(ctx); err != nil || len(r.waiting) == 0 {
			return nil, err
		}
	}
	group := r.waiting[0]
	r.waiting = r.waiting[1:]
	return group, nil
}

func (r *roller) fetch(ctx context.Context) error {
	now := r.now().UTC()
	db := r.db.WithContext(ctx)
	var due []models.LedgerRollRequest
	// Those taken stay due until they are written, so look past them.
	if err := db.Where("due_at <= ?", now).Order("due_at, app_id, user_id, session_id").Limit(rollFetch + len(r.taken)).Find(&due).Error; err != nil {
		return err
	}
	groups := map[[2]uint]int{}
	for _, req := range due {
		key := keyOf(&req)
		if r.taken[key] {
			continue
		}
		if until := r.slow[key]; now.Before(until) {
			if err := ofSession(db.Model(&models.LedgerRollRequest{}), &req).Update("due_at", until).Error; err != nil {
				return err
			}
			continue
		}
		r.taken[key] = true
		of := [2]uint{req.AppID, req.UserID}
		i, ok := groups[of]
		if !ok || len(r.waiting[i]) >= groupSize {
			i = len(r.waiting)
			groups[of], r.waiting = i, append(r.waiting, nil)
		}
		r.waiting[i] = append(r.waiting[i], req)
	}
	return nil
}

// rolled is a request with what was computed for it.
type rolled struct {
	request *models.LedgerRollRequest
	rollups
	from time.Time // days before it were not computed
	// expiredOn is the stored RawExpiredOn it was computed for.
	expiredOn *time.Time
	replaces  uint // the id of the session's rollup before, 0 for none
}

// roll computes and writes a group. The rows are read and computed outside of a
// transaction. One session's error does not stop the others.
func (r *roller) roll(ctx context.Context, group []models.LedgerRollRequest) error {
	var ready []rolled
	write := func() {
		if len(ready) == 0 {
			return
		}
		err := guarded(func() error { return r.write(ctx, ready) })
		for i := range ready {
			if err != nil && len(ready) > 1 { // one of them fails, the others need not
				r.later(ctx, ready[i].request, guarded(func() error { return r.write(ctx, ready[i:i+1]) }))
			} else {
				r.later(ctx, ready[i].request, err)
			}
		}
		ready = nil
	}
	started := time.Now()
	for i := range group {
		if err := ctx.Err(); err != nil {
			return err
		}
		req, at := &group[i], time.Now()
		var d rolled
		err := guarded(func() (err error) {
			d, err = r.compute(ctx, req)
			return err
		})
		if err != nil {
			r.later(ctx, req, err)
			continue
		}
		if took := time.Since(at); took >= slowRoll {
			r.mu.Lock()
			r.slow[keyOf(req)] = r.now().Add(slowFactor * took)
			r.mu.Unlock()
		}
		ready = append(ready, d)
		if time.Since(started) >= groupTime {
			write()
			started = time.Now()
		}
	}
	write()
	return ctx.Err()
}

// later puts off a request that failed with err. It keeps its place in the lag.
func (r *roller) later(ctx context.Context, req *models.LedgerRollRequest, err error) {
	if err == nil || ctx.Err() != nil || errors.Is(err, errNotLeader) {
		return
	}
	now := r.now().UTC()
	pause := min(max(now.Sub(req.QueuedAt), rollRetry), rollRetryMax)
	logger.Errorf("Context ledger: rollups of a session of App %d not updated, next attempt in %s: %v", req.AppID, pause.Round(time.Second), err)
	// Not a newer request, after another replica finished this one.
	err = ofSession(r.db.WithContext(ctx).Model(&models.LedgerRollRequest{}), req).Where("queued_at = ?", req.QueuedAt).Update("due_at", now.Add(pause)).Error
	if err != nil {
		logger.Errorf("Context ledger: %v", err)
	}
}

func (r *roller) compute(ctx context.Context, req *models.LedgerRollRequest) (rolled, error) {
	db := r.db.WithContext(ctx)
	from, err := sessionDaysFrom(db)
	d := rolled{request: req, from: from}
	if err != nil {
		return d, err
	}
	if req.SessionID == "" {
		if since := req.SinceDay.UTC(); since.After(from) {
			d.from = since
		}
		d.days, err = daysWithoutSession(db, req, d.from)
		return d, err
	}
	stored, err := storedSession(db, req)
	if err != nil {
		return d, err
	}
	if stored != nil && stored.RawExpiredOn != nil {
		d.expiredOn = stored.RawExpiredOn
		d.rollups, err = recount(db, req, stored, r.limit)
		return d, err
	}
	d.rollups, err = r.rollSession(ctx, req, allTime)
	return d, err
}

// rollSession computes a session from the raw rows of a period.
func (r *roller) rollSession(ctx context.Context, req *models.LedgerRollRequest, raw period) (got rollups, err error) {
	db := r.db.WithContext(ctx)
	rows, over, err := loadSession(db, req, raw, r.limit)
	if err != nil {
		return rollups{}, err
	}
	prices := r.prices.Load()
	if prices == nil {
		p, err := loadPriceList(ctx, db)
		if err != nil {
			return rollups{}, err
		}
		prices = &p
		r.prices.Store(prices)
	}
	if records := agentCalls(rows); len(records) > 0 {
		l := sessionLedger{newLedger(rows, records), records, prices.of}
		if slices.ContainsFunc(rows.calls, func(c models.LedgerCall) bool { return c.ChainHashReceived != nil }) {
			if l.keys, err = r.fingerprintKeys(db); err != nil {
				return rollups{}, err
			}
		}
		got = l.roll()
		got.insights, got.judged = judge(l, prices.cheaper, rules), true
	}
	if over && got.session != nil {
		r.isOver(req)
		err = addLater(db, req, rows.records, &got)
	}
	return got, err
}

// fingerprintKeys are models.LedgerKeys, read again each keepInterval.
func (r *roller) fingerprintKeys(db *gorm.DB) (map[int32]*contextledger.Key, error) {
	if keys := r.keys.Load(); keys != nil {
		return *keys, nil
	}
	keys, err := models.LedgerKeys(db)
	if err != nil {
		return nil, err
	}
	r.keys.Store(&keys)
	return keys, nil
}

// isOver reports a session above the size limit, once.
func (r *roller) isOver(req *models.LedgerRollRequest) {
	r.mu.Lock()
	seen := r.over[keyOf(req)]
	r.over[keyOf(req)] = true
	r.mu.Unlock()
	if !seen {
		metrics.RecordLedgerSessionOverLimit()
		logger.Warnf("Context ledger: a session of App %d is over the size limit (%d calls, %d blocks); later calls are counted without a breakdown", req.AppID, r.limit.calls, r.limit.blocks)
	}
}

// guarded runs fn. A panic is its error, so that it stays with one session.
func guarded(fn func() error) error {
	err := errors.New("it panicked")
	safe.CallRedacted("context ledger rollups", func() { err = fn() })
	return err
}

// errNotLeader ends a transaction of a replica that no longer leads.
var errNotLeader = errors.New("no longer the leader")

// write replaces the rollups of sessions of one App and user, and those of the
// days they have calls on, and deletes their requests, all at once.
func (r *roller) write(ctx context.Context, sessions []rolled) error {
	if !r.leader.IsLeader() {
		return errNotLeader
	}
	appID, userID := sessions[0].request.AppID, sessions[0].request.UserID
	now := r.now().UTC().Truncate(time.Microsecond)
	// Requests are locked in the order RequestLedgerRolls takes them.
	slices.SortFunc(sessions, func(a, b rolled) int { return cmp.Compare(a.request.SessionID, b.request.SessionID) })
	var judged []rolled
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lockUser(tx, appID, userID); err != nil {
			return err
		}
		changed := map[time.Time]bool{}
		for _, d := range sessions {
			var stored *models.LedgerSessionRollup
			if d.request.SessionID != "" {
				var err error
				if stored, err = storedSession(tx, d.request); err != nil {
					return err
				}
				if stored != nil && !sameDay(stored.RawExpiredOn, d.expiredOn) {
					continue // it became final meanwhile; the request stays due
				}
			}
			if ok, err := finish(tx, d.request, now); err != nil || !ok {
				if err != nil {
					return err
				}
				continue
			}
			if d.request.SessionID != "" {
				if d.session == nil { // its ledger rows came first
					continue
				}
				if err := writeSession(tx, d.request, stored, d.rollups, now); err != nil {
					return err
				}
				if d.judged {
					if stored != nil {
						d.replaces = stored.ID
					}
					judged = append(judged, d)
				}
			}
			if err := writeShares(tx, d.request, d.days, d.from, changed); err != nil {
				return err
			}
		}
		for day := range changed {
			if err := writeDay(tx, appID, userID, day, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		r.writeInsights(ctx, judged, now)
	}
	return err
}

func sameDay(a, b *time.Time) bool {
	return a == nil && b == nil || a != nil && b != nil && a.Equal(*b)
}

// finish deletes a request that nothing was added to since it was read. Else the
// result is still newer than what is stored, and the request waits again. ok is
// false when another replica has finished it: that result may be newer than this.
func finish(tx *gorm.DB, req *models.LedgerRollRequest, now time.Time) (ok bool, err error) {
	same := func() *gorm.DB { return ofSession(tx, req).Where("queued_at = ?", req.QueuedAt) }
	res := same().Where("changes = ?", req.Changes).Delete(&models.LedgerRollRequest{})
	if res.Error != nil || res.RowsAffected > 0 {
		return res.Error == nil, res.Error
	}
	again := map[string]any{"queued_at": now, "due_at": now.Add(models.LedgerRollDelay)}
	if req.SessionID != "" { // all its days are computed each time
		again["since_day"] = now.Truncate(24 * time.Hour)
	}
	res = same().Model(&models.LedgerRollRequest{}).Updates(again)
	return res.RowsAffected > 0, res.Error
}
