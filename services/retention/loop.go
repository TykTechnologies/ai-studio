package retention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/partition"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

const (
	purgeInterval = 10 * time.Minute
	stopWait      = 10 * time.Second
	// askReplicas is how often a pass looks for older replicas.
	askReplicas = 5 * time.Second
	// wholePass is the data set in the metrics when a pass failed as a whole.
	wholePass = "all"
)

// ErrOlderReplica is returned, and already logged, while a replica runs that
// doesn't read the summaries of sealed days.
var ErrOlderReplica = errors.New("nothing is deleted, as older replicas would leave the removed days out of their reports")

// Start runs a pass now, every purgeInterval and when this replica starts to
// lead, until stop, which waits for it. trail returns the audit trail, or nil.
//
// stop has to be called before the lease is released and the trail is stopped.
func (s *Service) Start(leader partition.Leader, trail func() audit.Service) (stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	wake := make(chan struct{}, 1)
	stopLeading := leader.OnLeading(func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(done)
		safe.Loop("retention", ctx.Done(), func() {
			ticker := time.NewTicker(s.every)
			defer ticker.Stop()
			for {
				s.runPass(ctx, leader.IsLeader, trail)
				select {
				case <-ctx.Done():
					return
				case <-wake:
				case <-ticker.C:
				}
			}
		})
	}()
	return func() {
		stopLeading()
		cancel()
		select {
		case <-done:
		case <-time.After(stopWait):
			logger.Warnf("Retention: stopping timed out")
		}
	}
}

// runPass is a pass with its metrics, audit records and logs.
func (s *Service) runPass(ctx context.Context, leads func() bool, trail func() audit.Service) {
	runs, err := s.Purge(ctx, leads)
	ctx, stopped := context.WithoutCancel(ctx), ctx.Err() != nil
	for _, run := range runs {
		if run.Outcome == models.RetentionInterrupted { // it isn't known how long it took
			metrics.RecordRetentionRows(ctx, string(run.Dataset), run.Method, run.RowsRemoved)
		} else {
			metrics.RecordRetentionRun(ctx, string(run.Dataset), run.Method, run.Outcome, run.RowsRemoved, float64(run.DurationMS)/1000)
		}
		if run.Outcome == models.RetentionFailed {
			metrics.RecordRetentionFailure(ctx, string(run.Dataset))
			if !run.Repeated {
				logger.Errorf("Retention: %s: %s", run.Dataset, run.Error)
			}
		}
		if run.RowsRemoved > 0 {
			logger.Infof("Retention: removed %d rows of %s (%s, %s)", run.RowsRemoved, run.Dataset, run.Method, run.Outcome)
		}
		if run.RowsRemoved > 0 || run.Outcome == models.RetentionFailed && !run.Repeated {
			auditRun(ctx, trail, run)
		}
	}
	// An older replica is part of an upgrade; doubt counts and logs ErrClock.
	if err == nil || stopped || errors.Is(err, ErrOlderReplica) || errors.Is(err, ErrClock) {
		return
	}
	metrics.RecordRetentionFailure(ctx, wholePass)
	logger.Errorf("Retention failed, next attempt in %s at the latest: %v", s.every, err)
}

// auditRun adds a run to the audit trail, which records nothing in Community
// Edition. One that the trail refuses is in retention_runs.
func auditRun(ctx context.Context, trail func() audit.Service, run Run) {
	svc := trail()
	if svc == nil {
		return
	}
	dataset, id := string(run.Dataset), strconv.FormatUint(uint64(run.ID), 10)
	rec := &models.AuditRecord{
		RequestID:    "retention-run-" + id,
		Timestamp:    time.Now().UTC(),
		UserEmail:    "system",
		UserName:     "Retention",
		UserAgent:    "tyk-ai-studio-retention",
		Action:       "Retention removed records",
		Method:       "SYSTEM",
		URL:          "retention://runs/" + id,
		Route:        "retention/" + dataset,
		Status:       200,
		ResourceType: "retention",
		ResourceID:   id,
		ResourceName: dataset,
	}
	if run.Outcome == models.RetentionFailed {
		rec.Action, rec.Status, rec.Error = "Retention failed", 500, run.Error
	}
	if b, err := json.Marshal(map[string]any{
		"dataset": dataset, "method": run.Method, "cutoff": run.Cutoff, "rows_removed": run.RowsRemoved,
		"started_at": run.StartedAt, "duration_ms": run.DurationMS, "outcome": run.Outcome, "error": run.Error,
	}); err == nil {
		rec.Diff = models.RawJSON(b)
	}
	if err := svc.Record(ctx, rec); err != nil {
		logger.Warnf("Retention: the audit record of run %s was dropped: %v", id, err)
	}
}

// olderReplicas returns ErrOlderReplica while a live replica doesn't read the
// summaries of sealed days: records that are deleted would be missing from its
// reports. An error means that nothing may be deleted either.
//
// A replica without a policy_format is older. That column has nothing to do with
// the summaries. It only stands in for "reads sealed days", because no release has
// one without the other; the version doesn't tell, as it is the host's own where
// Studio is embedded. One from before v2.2.1 isn't in cluster_nodes, so it isn't
// noticed at all. When the way sealed days are read changes, this has to
// change too.
func (s *Service) olderReplicas(ctx context.Context) error {
	names, err := s.olderNames(ctx)
	if err != nil {
		return err
	}
	s.watch.mu.Lock()
	defer s.watch.mu.Unlock()
	changed := s.watch.older != names
	s.watch.older = names
	if names == "" {
		return nil
	}
	err = olderError(names)
	if changed {
		logger.Warnf("Retention: %v", err)
	}
	return err
}

func olderError(names string) error {
	return fmt.Errorf("%w. Upgrade or stop them: %s", ErrOlderReplica, names)
}

// olderNames lists the live replicas that olderReplicas looks for; "" for none.
func (s *Service) olderNames(ctx context.Context) (string, error) {
	nodes, err := cluster.LiveNodes(s.db.WithContext(ctx))
	if err != nil {
		return "", fmt.Errorf("looking for older replicas: %w", err)
	}
	var older []string
	for _, n := range nodes {
		if n.PolicyFormat == nil {
			older = append(older, fmt.Sprintf("%s (version %q)", n.NodeID, n.Version))
		}
	}
	return strings.Join(older, ", "), nil
}

// whileNoneIsOlder is leads, and false from when an older replica is found, or
// the search fails. The caller has just looked.
func (s *Service) whileNoneIsOlder(ctx context.Context, leads func() bool) func() bool {
	looked, ok := s.clock().uptime, true
	return func() bool {
		if !ok || !leads() {
			return false
		}
		if now := s.clock().uptime; now-looked >= askReplicas {
			looked = now
			err := s.olderReplicas(ctx)
			if err != nil && !errors.Is(err, ErrOlderReplica) && ctx.Err() == nil {
				logger.Warnf("Retention: the pass stops: %v", err)
			}
			ok = err == nil
		}
		return ok
	}
}
