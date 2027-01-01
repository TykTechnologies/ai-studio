package retention

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
)

// overdueAfter is how long after a pass, or a new setting, the next one should
// have reported. A task reports when it starts and ends, and works for workTime;
// the pauses between its batches come on top. Only with ten million rows or more
// in very fast batches could they make it look overdue while it deletes.
const overdueAfter = 3 * purgeInterval

// The states of Status that the leader doesn't write.
const (
	// StatusOff: no data set has a period. With a Reason, adding late chat records
	// to the daily totals of their days waits or has failed: that goes on.
	StatusOff = "off"
	// StatusPending: no pass has reported yet, but one will soon.
	StatusPending = "pending"
	// StatusOverdue: no pass has reported for overdueAfter.
	StatusOverdue = "overdue"
)

// MaxRuns is how many runs Runs returns at most.
const MaxRuns = 100

// Status is what the purge does now.
type Status struct {
	// State is one of the above, or of models.RetentionStatus.
	State string
	// Step is what a running pass does with Dataset; see models.RetentionStatus.
	Step    string
	Dataset models.RetentionDataset
	// Totals is how far the days of the chat records are added up; nil when all
	// chat records are kept, or when it can't be read.
	Totals *Totals
	// Reason is why it waits or failed, and WaitingUntil when the wait ends by
	// itself.
	Reason       string
	WaitingUntil *time.Time
	// CheckedAt is when a pass last reported, and Node which replica did; zero
	// when none has.
	CheckedAt time.Time
	Node      string
}

// Totals are the UTC days of chat records that are added up before their records
// are deleted: Done so far, and those Left that have expired. A day without
// records counts as left until a later one is done.
type Totals struct{ Done, Left int }

// Status returns it on any replica, whether or not that one purges.
func (s *Service) Status(ctx context.Context) (Status, error) {
	settings, err := s.Settings(ctx)
	if err != nil {
		return Status{}, err
	}
	var since time.Time // of the last change
	off := true
	for _, setting := range settings {
		if _, ok := daysInEffect(setting, 0); ok {
			off = false
		}
		if setting.UpdatedAt.After(since) {
			since = setting.UpdatedAt
		}
	}
	var rows []models.RetentionStatus
	if err := s.db.WithContext(ctx).Limit(1).Find(&rows).Error; err != nil {
		return Status{}, err
	}
	changed := since
	var out Status
	if len(rows) > 0 {
		r := rows[0]
		out = Status{State: r.State, Step: r.Step, Dataset: r.Dataset, Reason: r.Reason, WaitingUntil: r.WaitingUntil, CheckedAt: r.CheckedAt, Node: r.Node}
		if r.CheckedAt.After(since) {
			since = r.CheckedAt
		}
	}
	if off && out.State != models.RetentionWaiting && out.State != models.RetentionFailed {
		return Status{State: StatusOff}, nil
	}
	now, err := s.databaseTime(s.db.WithContext(ctx))
	if err != nil {
		return Status{}, err
	}
	late := func(t time.Time) bool { return now.Sub(t) > overdueAfter }
	if off {
		// A replica writes the row while a day has its totals. One from before the
		// last period was removed can be about that.
		left := Status{State: StatusOff}
		if !out.CheckedAt.Before(changed) && !late(out.CheckedAt) {
			left.Reason, left.WaitingUntil, left.CheckedAt, left.Node = out.Reason, out.WaitingUntil, out.CheckedAt, out.Node
		}
		return left, nil
	}
	if out.CheckedAt.IsZero() || late(out.CheckedAt) {
		out.State, out.Step, out.Dataset, out.Reason, out.WaitingUntil = StatusPending, "", "", "", nil
		if late(since) {
			out.State = StatusOverdue
		}
	}
	// Not only by the row: when the older replica leads, nobody writes it.
	older, err := s.olderNames(ctx)
	if err != nil {
		return Status{}, err
	}
	if older != "" {
		out.State, out.Step, out.Dataset, out.Reason, out.WaitingUntil = models.RetentionWaiting, "", "", olderError(older).Error(), nil
	}
	if out.Totals, err = s.totals(ctx, settings); err != nil && ctx.Err() == nil {
		// What keeps this from being read, such as a record from -infinity, makes
		// the pass fail too, and then the caller has to see that.
		logger.Warnf("Retention: reading how many days are summarised: %v", err)
		err = nil
	}
	return out, err
}

func (s *Service) totals(ctx context.Context, settings []models.RetentionSetting) (*Totals, error) {
	i := slices.IndexFunc(settings, func(r models.RetentionSetting) bool { return r.Dataset == models.RetentionChatRecords })
	limits, err := s.Limits(ctx, models.RetentionChatRecords)
	if err != nil {
		return nil, err
	}
	days, ok := daysInEffect(settings[i], limits.Minimum)
	if !ok {
		return nil, nil
	}
	cutoff, err := s.daysAgo(ctx, days)
	if err != nil {
		return nil, err
	}
	db := s.db.WithContext(ctx)
	var done int64
	if err := db.Model(&models.UsageDailyState{}).Count(&done).Error; err != nil {
		return nil, err
	}
	out := &Totals{Done: int(done)}
	next, ok, err := s.NextUnsealed(ctx, cutoff)
	if err != nil {
		return nil, err
	}
	if ok {
		out.Left = int(cutoff.Sub(next) / (24 * time.Hour))
	}
	return out, nil
}

// reportRunning says what a running pass does, whoever wrote the row. A replica
// that has lost the lease still ends its pass, but says nothing: the row can be
// the new leader's.
func (s *Service) reportRunning(ctx context.Context, leads func() bool, dataset models.RetentionDataset, step string) {
	if leads() {
		s.report(ctx, models.RetentionStatus{State: models.RetentionRunning, Dataset: dataset, Step: step}, true)
	}
}

// reportEnd says how a pass ended. A pass that failed at once has not reported yet,
// so the leader takes the row for it; without the lease, the row is only changed
// when it is still this replica's.
func (s *Service) reportEnd(ctx context.Context, leads func() bool, err error) {
	r := models.RetentionStatus{State: models.RetentionIdle}
	switch {
	case err == nil || ctx.Err() != nil:
	case errors.Is(err, ErrOlderReplica):
		r.State, r.Reason = models.RetentionWaiting, err.Error()
	case errors.Is(err, ErrClock):
		r.State, r.Reason, r.WaitingUntil = models.RetentionWaiting, err.Error(), s.heldUntil()
	default:
		r.State, r.Reason = models.RetentionFailed, err.Error()
	}
	s.report(ctx, r, err != nil && leads())
}

// heldUntil is when the hold for a doubt about the clock ends, by Studio's clock;
// nil without one.
func (s *Service) heldUntil() *time.Time {
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	now := s.clock()
	if now.uptime >= s.watch.heldUntil {
		return nil
	}
	until := now.wall.Add(s.watch.heldUntil - now.uptime).UTC()
	return &until
}

// report stores r as this replica's. Without take it does so only when the row is
// this replica's already. A purge doesn't fail when it can't be stored.
func (s *Service) report(ctx context.Context, r models.RetentionStatus, take bool) {
	// Also when Studio stops.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	checked, args := "?", []any{1, s.node, r.State, r.Step, r.Dataset, r.Reason, r.WaitingUntil}
	if isPostgres(s.db) {
		checked = "clock_timestamp()"
	} else {
		args = append(args, s.now().UTC())
	}
	err := s.db.WithContext(ctx).Exec(`INSERT INTO retention_status (id, node, state, step, dataset, reason, waiting_until, checked_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, `+checked+`) ON CONFLICT (id) DO UPDATE SET node = excluded.node, state = excluded.state,
		step = excluded.step, dataset = excluded.dataset,
		reason = excluded.reason, waiting_until = excluded.waiting_until, checked_at = excluded.checked_at
		WHERE retention_status.node = excluded.node OR ?`, append(args, take)...).Error
	if err != nil {
		logger.Warnf("Retention: storing the status of the purge: %v", err)
	}
}

// Period is how long a data set is kept.
type Period struct {
	models.RetentionSetting
	// InEffect is the period that the purge uses: longer than RetentionDays when
	// the minimum has risen since; nil when everything is kept.
	InEffect *int
	// ConfirmBelow is the period below which Save asks for a confirmation; nil
	// when it does for each.
	ConfirmBelow *int
	Limits       Limits
}

// Periods returns the period of every data set, in the order of Settings.
func (s *Service) Periods(ctx context.Context) ([]Period, error) {
	settings, err := s.Settings(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]Period, len(settings))
	for i, setting := range settings {
		limits, err := s.Limits(ctx, setting.Dataset)
		if err != nil {
			return nil, err
		}
		out[i] = Period{RetentionSetting: setting, ConfirmBelow: confirmBelow(setting), Limits: limits}
		if days, ok := daysInEffect(setting, limits.Minimum); ok {
			out[i].InEffect = &days
		}
	}
	return out, nil
}

// Runs returns the last runs, the latest first, of one data set or, with "", of all.
func (s *Service) Runs(ctx context.Context, dataset models.RetentionDataset, limit int) ([]models.RetentionRun, error) {
	if limit < 1 || limit > MaxRuns {
		return nil, fmt.Errorf("%w: limit must be 1 to %d", ErrInvalid, MaxRuns)
	}
	q := s.db.WithContext(ctx).Order("started_at DESC, id DESC").Limit(limit)
	if dataset != "" {
		if !slices.Contains(models.RetentionDatasets, dataset) {
			return nil, fmt.Errorf("%w: unknown data set %q", ErrInvalid, dataset)
		}
		q = q.Where("dataset = ?", dataset)
	}
	runs := []models.RetentionRun{}
	err := q.Find(&runs).Error
	return runs, err
}

// LastRuns returns the last run of a data set by each method, the latest first. By
// method, as a run that added late records would hide that the deletion before it
// failed.
func (s *Service) LastRuns(ctx context.Context, dataset models.RetentionDataset) ([]models.RetentionRun, error) {
	methods := []string{models.RetentionBatch}
	if dataset == models.RetentionChatRecords {
		// Only these can have late ones. For the others, the search for one would
		// read all their runs.
		methods = append(methods, models.RetentionLate)
	}
	var out []models.RetentionRun
	for _, method := range methods {
		var last []models.RetentionRun
		if err := s.db.WithContext(ctx).Where("dataset = ? AND method = ?", dataset, method).Order("started_at DESC, id DESC").Limit(1).Find(&last).Error; err != nil {
			return nil, err
		}
		out = append(out, last...)
	}
	slices.SortStableFunc(out, func(a, b models.RetentionRun) int { return b.StartedAt.Compare(a.StartedAt) })
	return out, nil
}

// RemovedBefore returns, for each data set that records were removed from, the UTC
// midnight before which they were. Some from before it can still be there: a pass
// that stopped, or records that are never deleted.
func (s *Service) RemovedBefore(ctx context.Context) (map[models.RetentionDataset]time.Time, error) {
	db := s.db.WithContext(ctx)
	out := map[models.RetentionDataset]time.Time{}
	// Not by the last sealed day, as sealing removes nothing, nor by the runs, whose
	// cutoff can be days after the last one that lost records. Deleted records that
	// no page showed (soft-deleted) or that came late to a day that still has all
	// its others don't count.
	var purged []models.UsageDailyState
	if err := db.Where("purged > 0").Order("day DESC").Limit(1).Find(&purged).Error; err != nil {
		return nil, err
	}
	if len(purged) > 0 {
		out[models.RetentionChatRecords] = models.UTCDay(purged[0].Day).AddDate(0, 0, 1)
	}
	for _, dataset := range []models.RetentionDataset{models.RetentionProxyLogs, models.RetentionComplianceEvents} {
		// Not by the setting, which can be longer by now.
		var last []models.RetentionRun
		if err := db.Where("dataset = ? AND rows_removed > 0", dataset).Order("cutoff DESC").Limit(1).Find(&last).Error; err != nil {
			return nil, err
		}
		if len(last) > 0 {
			out[dataset] = last[0].Cutoff.UTC()
		}
	}
	return out, nil
}
