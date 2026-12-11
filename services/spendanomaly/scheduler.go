package spendanomaly

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
)

// DefaultSchedulerInterval is the scheduler's tick.
const DefaultSchedulerInterval = time.Minute

// Scheduler runs the evaluator every minute on the leader: one run at a
// time, and a tick that arrives while a run is in flight is skipped, logged
// and counted (EC-30). It is not started in harness mode, where the
// evaluate endpoint drives the runs.
type Scheduler struct {
	ev       *Evaluator
	interval time.Duration
	now      Clock
	isLeader func() bool

	running atomic.Bool
	runs    sync.WaitGroup
	cancel  context.CancelFunc
	done    chan struct{}
}

// NewScheduler returns a scheduler for ev.
func NewScheduler(ev *Evaluator) *Scheduler {
	return &Scheduler{ev: ev, interval: DefaultSchedulerInterval, now: time.Now, isLeader: replicas.IsLeader}
}

// Start starts the background loop.
func (s *Scheduler) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		safe.Loop("spend anomaly scheduler", ctx.Done(), func() { s.loop(ctx) })
	}()
}

func (s *Scheduler) loop(ctx context.Context) {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}

// Tick starts a run in the background unless this replica is not the leader
// or a run is still in flight, which is skipped and counted. It reports
// whether a run started.
func (s *Scheduler) Tick(ctx context.Context) bool {
	if !s.isLeader() {
		return false
	}
	if !s.running.CompareAndSwap(false, true) {
		metrics.RecordSpendAnomalySkippedRun(ctx, "scheduled")
		logger.Log.Warn().Msg("Spend anomaly run still in flight; skipping this tick")
		return false
	}
	s.runs.Add(1)
	go func() {
		defer s.runs.Done()
		defer s.running.Store(false)
		_, ran, err := s.ev.TryRunAt(ctx, s.now())
		if err != nil && ctx.Err() == nil {
			logRunError(err)
		}
		if !ran {
			metrics.RecordSpendAnomalySkippedRun(ctx, "scheduled")
		}
	}()
	return true
}

// Wait waits for the run in flight.
func (s *Scheduler) Wait() { s.runs.Wait() }

// Stop stops the loop and waits for the run in flight.
func (s *Scheduler) Stop() {
	if s.cancel != nil {
		s.cancel()
		<-s.done
	}
	s.runs.Wait()
}
