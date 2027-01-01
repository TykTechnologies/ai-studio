package retention

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

const (
	// workTime is how long a pass works on one task (work), without its waits.
	workTime = 5 * time.Minute
	// sealAtOnce is how many days are sealed before the wait for reports, which
	// is one for all of them.
	sealAtOnce = 31
	// The pauses between batches let other writers have their turn: SQLite has
	// only one at a time, and those that wait look again after up to 100 ms.
	postgresPause = 20 * time.Millisecond
	sqlitePause   = 150 * time.Millisecond
	// checkpointPoll is how often writeBack looks again.
	checkpointPoll = 100 * time.Millisecond
	// readerLogged is how long a reader may hold it up before that is logged.
	readerLogged = 10 * time.Second
	// A batch that takes longer than slowBatch, with its checkpoint, halves those
	// after it, up to maxHalved times, and one below half of it doubles them again.
	slowBatch = 250 * time.Millisecond
	maxHalved = 3

	// checkTime is how long checkDeleted may take, and checkUpTo how many records
	// it counts.
	checkTime = 30 * time.Second
	checkUpTo = 1000
)

// errStopped is why a task stops with more to do: not a failure.
var errStopped = errors.New("stopped")

// Run is what a pass did with a data set.
type Run struct {
	models.RetentionRun
	// Repeated is set for a failure that removed nothing and has the same cause
	// and days as the last one stored, which is updated.
	Repeated bool
}

// Purge is one pass: it deletes what has expired, and adds the late chat records
// to the summaries of their days. leads says whether this replica is the leader,
// and is asked before every batch.
//
// A run is returned, and stored in retention_runs, for each data set where
// something was due, was removed or failed; also one that a crash interrupted
// after it had removed something. The error is for the pass as a whole.
// It is ErrClock, which is already logged, when the clock can't be trusted:
// nothing is sealed or deleted then, but late records are still added. With
// ErrOlderReplica, nothing is sealed, moved or deleted. What came of the pass is
// also in retention_status.
func (s *Service) Purge(ctx context.Context, leads func() bool) (runs []Run, err error) {
	u := s.unheld()
	unread := u.lookAtStart(ctx) // also when nothing can be deleted yet
	if !leads() {
		u.watch.mu.Lock()
		clear(u.watch.stopped)
		u.watch.mu.Unlock()
		return nil, unread
	}
	off, expires, holdsLease := false, true, leads
	defer func() {
		end := err
		if !expires && errors.Is(err, ErrClock) {
			end = nil // it only holds up deletions, and there are none
		}
		if !off {
			u.reportEnd(ctx, holdsLease, end)
		}
	}()
	runs, err = u.interrupted(ctx)
	if err != nil {
		return runs, err
	}
	settings, err := u.Settings(ctx)
	if err != nil {
		return runs, err
	}
	expires = slices.ContainsFunc(settings, func(r models.RetentionSetting) bool { _, ok := daysInEffect(r, 0); return ok })
	sealedBefore, err := models.SealedBefore(u.db.WithContext(ctx))
	if err != nil {
		return runs, err
	}
	if sealedBefore.IsZero() && !slices.ContainsFunc(settings, func(r models.RetentionSetting) bool { return r.RetentionDays != nil }) {
		off = true
		return runs, unread // everything is kept
	}
	u.reportRunning(ctx, holdsLease, "", "")
	if err := u.olderReplicas(ctx); err != nil {
		return runs, err
	}
	leads = u.whileNoneIsOlder(ctx, leads)

	do := func(s *Service, dataset models.RetentionDataset, method string, task func(ctx context.Context, w *work) error) {
		if run, ok := s.do(ctx, leads, dataset, method, task); ok {
			runs = append(runs, run)
		}
		u.reportRunning(ctx, holdsLease, "", "") // a pass can take long
	}
	p, clock := u.pass(ctx)
	if clock != nil && !errors.Is(clock, ErrClock) {
		return runs, clock
	}
	if clock == nil {
		for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
			do(p, dataset, models.RetentionBatch, func(ctx context.Context, w *work) error { return p.purgeEvents(ctx, w, dataset) })
		}
		do(p, models.RetentionChatRecords, models.RetentionBatch, p.purgeChatRecords)
	}
	late := u
	if clock == nil {
		late = p // a jump of the clock during the pass doesn't move its time
	}
	do(late, models.RetentionChatRecords, models.RetentionLate, late.purgeLate)
	return runs, clock
}

// interrupted closes the runs that are still open. Only the leader has any, so they
// are of one that stopped. It returns those that have removed something.
func (s *Service) interrupted(ctx context.Context) ([]Run, error) {
	db := s.db.WithContext(ctx)
	var open []models.RetentionRun
	if err := db.Where("outcome = ?", models.RetentionRunning).Order("id").Find(&open).Error; err != nil {
		return nil, err
	}
	var runs []Run
	for _, r := range open {
		r.Outcome = models.RetentionInterrupted
		// In one transaction: once a run is closed, no later pass finds it.
		var closed int64
		err := db.Transaction(func(tx *gorm.DB) error {
			// Not if a leader that has just lost the lease stored how it ended meanwhile.
			res := tx.Model(&r).Where("outcome = ?", models.RetentionRunning).Select("outcome").Updates(&r)
			closed = res.RowsAffected
			if res.Error != nil || closed == 0 {
				return res.Error
			}
			// Again, as that leader can have removed more since the first look.
			return tx.First(&r, r.ID).Error
		})
		if err != nil {
			return runs, err
		}
		if closed == 0 {
			continue
		}
		if r.RowsRemoved > 0 {
			runs = append(runs, Run{RetentionRun: r})
		}
	}
	return runs, nil
}

// work is a task of a pass: deleting from one data set, or adding late records.
type work struct {
	s     *Service
	leads func() bool
	run   models.RetentionRun
	until time.Duration // uptime
	began time.Duration // the batch, uptime
	due   bool          // there was something to do

	// What writeBack has logged: that it failed, and that it waits for a reader.
	warned, waits bool
}

// do does a task and stores its run. ok is false when there was nothing to do.
func (s *Service) do(ctx context.Context, leads func() bool, dataset models.RetentionDataset, method string, task func(context.Context, *work) error) (run Run, ok bool) {
	start := s.clock()
	now := s.now().UTC()
	w := &work{s: s, leads: leads, until: start.uptime + workTime, run: models.RetentionRun{
		Dataset: dataset, Method: method, Cutoff: now, StartedAt: now, Outcome: models.RetentionRunning,
	}}
	err := task(ctx, w)
	switch {
	case err == nil:
		w.run.Outcome = models.RetentionDone
	case errors.Is(err, errStopped) || ctx.Err() != nil:
		w.run.Outcome = models.RetentionStopped
	default:
		w.run.Outcome, w.run.Error = models.RetentionFailed, err.Error()
	}
	if w.run.Outcome != models.RetentionFailed && !w.due && w.run.RowsRemoved == 0 {
		return Run{}, false
	}
	w.run.DurationMS = (s.clock().uptime - start.uptime).Milliseconds()
	run = Run{RetentionRun: w.run}
	// Also when Studio stops.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := s.store(ctx, &run); err != nil {
		logger.Errorf("Retention: storing the run of %s (%s, %d rows removed): %v", dataset, run.Outcome, run.RowsRemoved, err)
	}
	return run, true
}

func (s *Service) store(ctx context.Context, run *Run) error {
	db := s.db.WithContext(ctx)
	if run.ID != 0 {
		return db.Model(&run.RetentionRun).Select("duration_ms", "outcome", "error").Updates(&run.RetentionRun).Error
	}
	if run.Outcome == models.RetentionFailed {
		var last []models.RetentionRun
		if err := db.Where("dataset = ? AND method = ?", run.Dataset, run.Method).Order("id DESC").Limit(1).Find(&last).Error; err != nil {
			return err
		}
		if len(last) > 0 && problem(last[0].Error) == problem(run.Error) {
			run.Repeated = true
			// The latest numbers and time, so that the table doesn't grow. The row
			// of a run that removed something stays as it is.
			if last[0].RowsRemoved == 0 {
				run.ID = last[0].ID
				return db.Model(&run.RetentionRun).Select("cutoff", "started_at", "duration_ms", "error").Updates(&run.RetentionRun).Error
			}
		}
	}
	return db.Create(&run.RetentionRun).Error
}

var numbers = regexp.MustCompile(`\d{4}-\d{2}-\d{2}|\d+`)

// problem is the text of a failure without its numbers, which can grow while the
// problem stays the same. Its days stay in it.
func problem(text string) string {
	return numbers.ReplaceAllStringFunc(text, func(n string) string {
		if strings.Contains(n, "-") {
			return n
		}
		return "#"
	})
}

// next is asked before every batch: may it go on?
func (w *work) next() error {
	w.began = w.s.clock().uptime
	return w.goesOn()
}

func (w *work) goesOn() error {
	if !w.leads() || w.s.clock().uptime >= w.until {
		return errStopped
	}
	return nil
}

// pause waits, which is not work.
func (w *work) pause(ctx context.Context, d time.Duration) error {
	before := w.s.clock().uptime
	err := w.s.wait(ctx, d)
	w.until += w.s.clock().uptime - before
	return err
}

// betweenBatches lets other writers go first.
func (w *work) betweenBatches(ctx context.Context) error {
	if isPostgres(w.s.db) {
		return w.pause(ctx, postgresPause)
	}
	if err := w.writeBack(ctx); err != nil {
		return err
	}
	return w.pause(ctx, sqlitePause)
}

// writeBack moves what the last batch has changed from SQLite's write-ahead log
// to the database file. SQLite does that in the commit of any writer that finds
// the log too long. If that is another one, it waits for the disk as long as the
// deletion goes on and fills the log again: seconds, with all that it has to
// store. So the deletion does it, and goes no faster than the disk. PASSIVE takes
// no lock that a writer needs. It counts as work.
//
// A reader that began before the batch holds it up. The deletion waits for it
// until its time is up, and the next pass goes on. So one that never ends all but
// stops the purge, which is logged.
func (w *work) writeBack(ctx context.Context) error {
	log := -1 // pages in it after the batch
	// SQLite may already have done it in the batch's own commit.
	began := w.s.clock().uptime
	batch, longest := began-w.began, time.Duration(0) // without the waits for readers
	for w.goesOn() == nil {
		var now struct{ Busy, Log, Checkpointed int } // without a log, -1 or 0 pages
		before := w.s.clock().uptime
		err := w.s.db.WithContext(ctx).Raw("PRAGMA wal_checkpoint(PASSIVE)").Scan(&now).Error
		longest = max(longest, w.s.clock().uptime-before)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			// The batch is deleted all the same.
			if !w.warned {
				logger.Warnf("Retention: writing back the changes to %s: %v", w.run.Dataset, err)
			}
			w.warned = true
			return nil
		}
		if now.Busy == 0 { // or else another one is at it
			if log < 0 {
				log = now.Log
			}
			// Fewer pages: all was written back, and the log began again.
			if now.Checkpointed >= log || now.Log < log {
				w.s.adapt(batch + longest)
				return nil
			}
			if !w.waits && w.s.clock().uptime-began >= readerLogged {
				logger.Warnf("Retention: the purge of %s waits: a transaction that reads is still open", w.run.Dataset)
				w.waits = true
			}
		}
		if err := w.s.wait(ctx, checkpointPoll); err != nil {
			return err
		}
	}
	return nil
}

// adapt makes the batches smaller when the disk is slow: while it is busy with one,
// another writer's commit can wait for it.
func (s *Service) adapt(took time.Duration) {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	switch {
	case took > slowBatch:
		s.watch.halved = min(s.watch.halved+1, maxHalved)
	case took < slowBatch/2:
		s.watch.halved = max(s.watch.halved-1, 0)
	}
}

// batchSize is how many rows of a full batch go at a time now. On Postgres it is
// always full.
func (s *Service) batchSize(full int) int {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	return full >> s.watch.halved
}

// cutoff returns the UTC midnight before which a data set has expired, by its
// setting or its minimum period; ok is false when everything is kept.
func (s *Service) cutoff(ctx context.Context, dataset models.RetentionDataset) (cutoff time.Time, ok bool, err error) {
	settings, err := s.Settings(ctx)
	if err != nil {
		return time.Time{}, false, err
	}
	i := slices.IndexFunc(settings, func(r models.RetentionSetting) bool { return r.Dataset == dataset })
	setting := settings[i]
	if _, ok := daysInEffect(setting, 0); !ok {
		return time.Time{}, false, nil
	}
	limits, err := s.Limits(ctx, dataset)
	if err != nil {
		return time.Time{}, false, err
	}
	days, _ := daysInEffect(setting, limits.Minimum)
	s.watch.mu.Lock()
	raised := 0
	if days > *setting.RetentionDays {
		raised = days
	}
	if raised != 0 && s.watch.raised[dataset] != raised {
		logger.Warnf("Retention: %s are kept for %d days instead of the %d that are set%s", dataset, days, *setting.RetentionDays, limits.because())
	}
	s.watch.raised[dataset] = raised
	s.watch.mu.Unlock()

	cutoff, err = s.daysAgo(ctx, days)
	return cutoff, err == nil, err
}

// daysAgo is the UTC midnight that many days ago, by the earlier of Studio's clock
// and the database's.
func (s *Service) daysAgo(ctx context.Context, days int) (time.Time, error) {
	now := s.now()
	if isPostgres(s.db) {
		var database time.Time
		if err := s.db.WithContext(ctx).Raw("SELECT now()").Scan(&database).Error; err != nil {
			return time.Time{}, err
		}
		if database.Before(now) {
			now = database
		}
	}
	return models.UTCDay(now).AddDate(0, 0, -days), nil
}

// purgeEvents deletes the expired proxy logs or compliance events. When none are
// left, it doesn't search again until the cutoff changes, so until the next day:
// while something still reads, Postgres would read again all that was deleted.
// Expired rows that come back from a backup wait until then, or for a restart.
func (s *Service) purgeEvents(ctx context.Context, w *work, dataset models.RetentionDataset) error {
	cutoff, ok, err := s.cutoff(ctx, dataset)
	if err != nil || !ok {
		return err
	}
	if s.finished(dataset, cutoff) {
		return nil
	}
	w.run.Cutoff = cutoff
	s.reportRunning(ctx, w.leads, dataset, models.RetentionDeleting)
	err = s.deleteAll(ctx, w, cutoff, func(p *position) (int64, error) {
		// The setting is in the statement: when it was changed, nothing more goes.
		return s.deleteEventsBatch(ctx, dataset, cutoff, p, &w.run)
	})
	if err != nil {
		return err
	}
	// Not finished when the setting has let nothing go meanwhile. One that was also
	// changed back, or on SQLite a clock that was set back over midnight, isn't
	// noticed: what is left then waits for the next day.
	now, ok, err := s.cutoff(ctx, dataset)
	if err != nil || !ok || !now.Equal(cutoff) {
		return err
	}
	if err := s.countKept(ctx, dataset, cutoff); err != nil {
		return err
	}
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	s.watch.finished[dataset] = cutoff
	return nil
}

// deleteAll deletes batch by batch until nothing is left. before is the cutoff, or
// the day of chat records. The last search is always from the oldest row: rows can
// have been stored behind the position, which can be of an earlier pass, and
// another replica, whose lease has just ended, can have deleted the rows that a
// batch picked.
func (s *Service) deleteAll(ctx context.Context, w *work, before time.Time, batch func(p *position) (int64, error)) error {
	p := s.goOn(w, before)
	empty := false
	for {
		// The search after an empty one may take longer than a pass works, or a slow
		// one would never finish.
		if err := w.next(); err != nil && (!empty || !w.leads()) {
			s.stopAt(w, before, p)
			return err
		}
		n, err := batch(&p)
		if err != nil || n == 0 && empty {
			return err
		}
		if empty = n == 0; empty {
			p = position{}
			continue
		}
		if err := w.betweenBatches(ctx); err != nil {
			return err
		}
	}
}

// stopped is where a run was stopped by its time.
type stopped struct {
	cutoff, before time.Time // as for deleteAll
	position       position
}

// goOn returns the position at which the pass before was stopped in the same rows,
// or else none. It is used once, so a run that fails leaves none.
func (s *Service) goOn(w *work, before time.Time) position {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	last := s.watch.stopped[w.run.Dataset]
	if !last.cutoff.Equal(w.run.Cutoff) || !last.before.Equal(before) {
		return position{}
	}
	delete(s.watch.stopped, w.run.Dataset)
	return last.position
}

// stopAt keeps the position for the next pass, unless the lease has ended.
func (s *Service) stopAt(w *work, before time.Time, p position) {
	if p.id == 0 || !w.leads() {
		return
	}
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	s.watch.stopped[w.run.Dataset] = stopped{cutoff: w.run.Cutoff, before: before, position: p}
}

// purgeChatRecords seals the days that have expired and deletes their records. A
// day that can't be sealed keeps the ones after it from being sealed; one whose
// count is wrong keeps only its own records.
func (s *Service) purgeChatRecords(ctx context.Context, w *work) error {
	cutoff, ok, err := s.cutoff(ctx, models.RetentionChatRecords)
	if err != nil || !ok {
		return err
	}
	w.run.Cutoff = cutoff
	_, unsealed, err := s.NextUnsealed(ctx, cutoff)
	if err != nil {
		return err
	}
	var settled Settled
	if unsealed {
		w.due = true
		if err := w.next(); err != nil {
			return err
		}
		// While a transaction that writes chat records stays open, nothing is
		// sealed or deleted.
		s.reportRunning(ctx, w.leads, models.RetentionChatRecords, models.RetentionSummarising)
		before := s.clock().uptime
		if settled, err = s.Settle(ctx); err != nil {
			return err
		}
		w.until += s.clock().uptime - before // a wait
	}
	var failed []error
	var searched time.Time
	purge := func() (err error) {
		if searched, err = s.databaseTime(s.db.WithContext(ctx)); err != nil {
			return err
		}
		return s.purgeDays(ctx, w, cutoff, &failed)
	}
	stop := purge() // first what an earlier pass has left
	for unsealed && stop == nil {
		s.reportRunning(ctx, w.leads, models.RetentionChatRecords, models.RetentionSummarising)
		var sealed int
		sealed, unsealed, err = s.sealDays(ctx, w, cutoff, settled)
		if errors.Is(err, errStopped) || ctx.Err() != nil {
			stop = err // the next pass deletes the records of the days just sealed
			break
		}
		if err != nil {
			failed, unsealed = append(failed, err), false
		}
		if sealed == 0 {
			break
		}
		// A second more, as the statement compares with the end of the minute.
		if stop = w.pause(ctx, reportTime+time.Second); stop == nil {
			stop = purge()
		}
	}
	if check := s.toCheck(w); check && stop == nil && len(failed) == 0 {
		stop = s.checkDeleted(ctx, cutoff, searched)
	}
	if stop == nil {
		stop = s.countKept(ctx, models.RetentionChatRecords, cutoff)
	}
	return joined(failed, stop)
}

// joined returns the failures, each once, or else why the task stopped.
func joined(failed []error, stop error) error {
	if len(failed) == 0 {
		return stop
	}
	if stop != nil && !errors.Is(stop, errStopped) {
		failed = append(failed, stop)
	}
	var texts []string
	for _, err := range failed {
		if text := err.Error(); !slices.Contains(texts, text) {
			texts = append(texts, text)
		}
	}
	return errors.New(strings.Join(texts, "; "))
}

// sealDays seals up to sealAtOnce days, oldest first. more is true when there may
// be others. The error is that of a day that can't be sealed, or of next.
func (s *Service) sealDays(ctx context.Context, w *work, cutoff time.Time, settled Settled) (sealed int, more bool, err error) {
	for sealed < sealAtOnce {
		if err := w.next(); err != nil {
			return sealed, true, err
		}
		day, ok, err := s.NextUnsealed(ctx, cutoff)
		if err != nil || !ok {
			return sealed, false, err
		}
		if err := s.Seal(ctx, day, settled); err != nil {
			if errors.Is(err, ErrNotExpired) { // the setting was changed
				err = nil
			}
			return sealed, false, err
		}
		sealed++
		// Before anything is deleted, all of the day's records are there. When
		// Studio stops after the first batch, that can't be shown any more: from
		// then on it is what is left and usage_daily_state.purged that add up.
		if _, err := s.checkDay(ctx, day); err != nil {
			return sealed, false, err
		}
	}
	return sealed, true, nil
}

// purgeDays deletes the records of the sealed days before cutoff, and adds the
// days that it can't to failed. It returns why it stopped before the end.
func (s *Service) purgeDays(ctx context.Context, w *work, cutoff time.Time, failed *[]error) error {
	days, err := s.sealedDays(ctx, cutoff)
	if err != nil {
		return err
	}
	if len(days) > 0 {
		s.reportRunning(ctx, w.leads, models.RetentionChatRecords, models.RetentionDeleting)
	}
	for _, day := range days {
		err := s.purgeDay(ctx, w, day)
		if mismatch := (*CountError)(nil); errors.As(err, &mismatch) {
			*failed = append(*failed, err)
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// purgeDay checks the count of a sealed day and deletes its records. It is the
// only caller of deleteSealedBatch.
func (s *Service) purgeDay(ctx context.Context, w *work, day time.Time) error {
	if err := w.next(); err != nil {
		return err
	}
	left, err := s.checkDay(ctx, day)
	if err != nil {
		return err
	}
	if left == 0 {
		return nil
	}
	// It ends too when only records are left that stay (countKept), or when the
	// setting was changed.
	return s.deleteAll(ctx, w, day, func(p *position) (int64, error) { return s.deleteSealedBatch(ctx, day, p, &w.run) })
}

// sealedDays returns the sealed days before cutoff that have records.
func (s *Service) sealedDays(ctx context.Context, cutoff time.Time) ([]time.Time, error) {
	db := s.db.WithContext(ctx)
	var states []models.UsageDailyState
	if err := db.Where("day < ?", cutoff).Order("day").Find(&states).Error; err != nil || len(states) == 0 {
		return nil, err
	}
	var texts []string
	day := "CAST(" + models.UTCDaySQL(db) + " AS text)"
	if isPostgres(db) { // where a cast writes it as DateStyle says; -infinity is NULL
		day = "COALESCE(to_char(" + models.UTCDaySQL(db) + ", 'YYYY-MM-DD'), '')"
	}
	end := models.UTCDay(states[len(states)-1].Day).AddDate(0, 0, 1)
	if err := db.Unscoped().Model(&models.LLMChatRecord{}).Where(models.TimeRange(db, "time_stamp", time.Time{}, end)).
		Distinct().Pluck(day, &texts).Error; err != nil {
		return nil, err
	}
	var days []time.Time
	for _, state := range states {
		if slices.Contains(texts, models.UTCDay(state.Day).Format(time.DateOnly)) {
			days = append(days, models.UTCDay(state.Day))
		}
	}
	return days, nil
}

// checkDeleted fails when chat records that had to go are still there after a run
// that got through all days. It reads chat records only of days of which
// usage_daily_state says that some are left, and by their time, not as the run
// found them. So a healthy run doesn't read again what it has deleted.
//
// Late records aren't in those numbers, and neither are records that were deleted
// softly: the run deletes those too, but it isn't noticed here if they stay. A day
// that was sealed too recently for the last search doesn't count. searched is when
// that began, by the clock that the deletion uses: the time of the count can be
// much later, as it can wait for a lock.
//
// A check that takes too long is given up until the cutoff changes, unless it has
// already found some.
func (s *Service) checkDeleted(ctx context.Context, cutoff, searched time.Time) error {
	limited, cancel := context.WithTimeout(ctx, s.checkFor)
	defer cancel()
	left, tooRecent, err := s.leftBehind(limited, cutoff, searched)
	givenUp := err != nil && limited.Err() != nil && ctx.Err() == nil
	switch {
	case left >= checkUpTo, givenUp && left > 0:
		return fmt.Errorf("expired chat records that were not deleted: at least %d", left)
	case givenUp:
		logger.Warnf("Retention: it wasn't checked whether all expired chat records were deleted, as that took longer than %s", s.checkFor)
	case err != nil:
		return err
	case left > 0:
		return fmt.Errorf("expired chat records that were not deleted: %d", left)
	case tooRecent:
		return nil // the next pass checks again
	}
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	s.watch.checked = checked{cutoff: cutoff, givenUp: givenUp}
	return nil
}

// leftBehind counts the records for checkDeleted, up to checkUpTo. With an error,
// left is what it had found by then. tooRecent says that a day with records was
// sealed too recently to count.
func (s *Service) leftBehind(ctx context.Context, cutoff, searched time.Time) (left int64, tooRecent bool, err error) {
	db := s.db.WithContext(ctx)
	var days []models.UsageDailyState
	if err := db.Where("day < ? AND records > purged", cutoff).Order("day").Find(&days).Error; err != nil || len(days) == 0 {
		return 0, false, err
	}
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	if err != nil {
		return 0, false, err
	}
	before := searched.UTC().Add(-reportTime)
	for _, state := range days {
		tooRecent = tooRecent || !state.SealedAt.Before(before)
		day := models.UTCDay(state.Day)
		var n int64
		err := db.Raw(`SELECT COUNT(*) FROM (SELECT 1 FROM llm_chat_records r JOIN usage_daily_state s ON s.day = ?
			WHERE ? AND r.id <= s.through_id AND ? AND ? LIMIT ?) x`, day, models.TimeRange(db, "r.time_stamp", day, day.AddDate(0, 0, 1)),
			inSummary(db, clause.Expr{SQL: "?", Vars: []any{before}}), s.expired(db, models.RetentionChatRecords, cutoff, limits.Minimum), checkUpTo-left).Scan(&n).Error
		if err != nil {
			return left, tooRecent, err
		}
		if left += n; left >= checkUpTo {
			break
		}
	}
	return left, tooRecent, nil
}

// checked is the last check that passed for all days, or was given up.
type checked struct {
	cutoff  time.Time
	givenUp bool
}

// toCheck says whether a run is checked if it got through all its work: once for
// each cutoff, and again when there was something to do, by this run or by one
// before it that wasn't checked. A check that was given up isn't made again.
func (s *Service) toCheck(w *work) bool {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	if (w.due || w.run.RowsRemoved > 0) && !s.watch.checked.givenUp {
		s.watch.checked = checked{}
	}
	return !s.watch.checked.cutoff.Equal(w.run.Cutoff)
}

// purgeLate adds the late chat records to the summaries.
func (s *Service) purgeLate(ctx context.Context, w *work) error {
	sealedBefore, err := models.SealedBefore(s.db.WithContext(ctx))
	if err != nil || sealedBefore.IsZero() {
		return err
	}
	w.run.Cutoff = sealedBefore
	first := true
	_, err = s.addLate(ctx, &w.run, func() error {
		w.due = true
		if !first {
			if err := w.betweenBatches(ctx); err != nil {
				return err
			}
		}
		first = false
		return w.next()
	})
	if errors.Is(err, errMoved) || errors.Is(err, errJustSealed) {
		return errStopped
	}
	return err
}

// finished says whether a run up to cutoff got to its end, with nothing left to
// delete. Only this process knows, so a restart searches again.
func (s *Service) finished(dataset models.RetentionDataset, cutoff time.Time) bool {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	return s.watch.finished[dataset].Equal(cutoff)
}

// countKept counts the records that are never deleted, because they have no time,
// or, before cutoff, no usable time at which they were stored. It logs the number
// when it changes. It counts once for each cutoff, so once a day: that reads all
// that is kept, and with old statistics Postgres can read the whole table.
func (s *Service) countKept(ctx context.Context, dataset models.RetentionDataset, cutoff time.Time) error {
	s.watch.mu.Lock()
	counted := s.watch.keptAt[dataset].Equal(cutoff)
	s.watch.mu.Unlock()
	if counted {
		return nil
	}
	db := s.db.WithContext(ctx)
	noTime := db.Table(string(dataset)).Where("time_stamp IS NULL")
	if !isPostgres(db) {
		// Nor one that SQLite can't read. These conditions use the index. One that
		// begins like a time ("2026-13-45") counts from when it would expire.
		noTime = db.Table(string(dataset)).Where("time_stamp IS NULL OR time_stamp < '0' OR time_stamp >= ':' OR time_stamp < ? AND "+sqliteUTC("time_stamp")+" IS NULL", cutoff.Format(time.DateOnly))
	}
	stored := "r.created_at IS NULL"
	if !isPostgres(db) {
		stored = sqliteUTC("r.created_at") + " IS NULL"
	}
	expired := models.TimeRange(db, "r.time_stamp", time.Time{}, cutoff)
	notStored := db.Table(string(dataset) + " r").Where(expired)
	if dataset == models.RetentionChatRecords {
		later := "r.created_at > s.sealed_at"
		if !isPostgres(db) {
			later = sqliteUTC("r.created_at") + " > " + sqliteUTC("s.sealed_at")
		}
		notStored = notStored.Joins("JOIN usage_daily_state s ON s.through_id >= r.id AND s.day = " + stateDaySQL(db)).Where("(" + stored + " OR " + later + ")")
	} else {
		notStored = notStored.Where(stored)
	}
	var kept int64
	for _, q := range []*gorm.DB{noTime, notStored} {
		var n int64
		if err := q.Count(&n).Error; err != nil {
			return err
		}
		kept += n
	}
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	s.watch.keptAt[dataset] = cutoff
	if s.watch.kept[dataset] != kept {
		s.watch.kept[dataset] = kept
		logger.Warnf("Retention: %d rows of %s are never deleted, as they have no usable time_stamp or created_at", kept, dataset)
	}
	return nil
}
