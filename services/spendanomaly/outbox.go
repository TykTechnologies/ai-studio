package spendanomaly

import (
	"context"
	"errors"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/eventoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// outboxClaim is how long a claimed event is reserved for the replica
// publishing it.
const outboxClaim = eventoutbox.Claim

// BusPublisher publishes outbox events on the event bus. PubSubBus delivers
// to subscribers asynchronously, so it reports no delivery errors.
type BusPublisher struct {
	Bus eventbridge.Bus
}

// Publish implements Publisher.
func (p BusPublisher) Publish(_ context.Context, ev eventbridge.Event) error {
	if p.Bus == nil {
		return errors.New("spend anomaly publisher: no event bus")
	}
	p.Bus.Publish(ev)
	return nil
}

// Outbox publishes the events the lifecycle wrote to spend_anomaly_outbox,
// on the leader. Each event is claimed (claimed_until), published with its
// event_id as the bus event ID, then marked published. A crash between
// publishing and marking publishes the same event_id again once the claim
// runs out, so delivery is at least once and consumers deduplicate on the
// ID (EC-27). Events are published in the order they were written; a
// failure stops the pass and the event is retried on the next one.
type Outbox struct {
	db     *gorm.DB
	pub    Publisher
	nodeID string
	now    Clock
	// isLeader gates every pass (replicas.IsLeader).
	isLeader func() bool
	// setBacklog records the backlog after each pass
	// (metrics.SetSpendAnomalyOutboxBacklog).
	setBacklog func(context.Context, int64)
	// wake nudges a pass after the lifecycle committed events.
	wake <-chan struct{}

	loop      eventoutbox.Loop
	lastPrune time.Time
}

// NewOutbox returns the outbox publisher. wake is Store.Written.
func NewOutbox(db *gorm.DB, pub Publisher, nodeID string, wake <-chan struct{}) *Outbox {
	return &Outbox{
		db:         db,
		pub:        pub,
		nodeID:     nodeID,
		now:        time.Now,
		isLeader:   replicas.IsLeader,
		setBacklog: metrics.SetSpendAnomalyOutboxBacklog,
		wake:       wake,
	}
}

// queue is the outbox table. Without a RetryAfter, a failure stops the pass.
func (o *Outbox) queue() eventoutbox.Queue {
	return eventoutbox.Queue{DB: o.db, Model: &models.SpendAnomalyOutbox{}, Kind: "spend anomaly", Node: o.nodeID, Now: o.now}
}

// Start runs the publisher in the background until Stop.
func (o *Outbox) Start() { o.loop.Start("spend anomaly outbox", o.wake, o.pass) }

// Stop stops the publisher and waits for it.
func (o *Outbox) Stop() { o.loop.Stop() }

// pass publishes what is pending, records the backlog left and prunes, on
// the leader only. Any other replica records a backlog of 0, so a replica
// that lost the lease does not keep exporting its last count.
func (o *Outbox) pass(ctx context.Context) {
	if !o.isLeader() {
		o.setBacklog(ctx, 0)
		return
	}
	o.queue().Pass(ctx, &o.lastPrune, o.pub.Publish, func() {
		if n, err := o.Backlog(ctx); err == nil {
			o.setBacklog(ctx, n)
		} else if ctx.Err() == nil {
			logger.Log.Warn().Err(err).Msg("Spend anomaly outbox: counting the backlog failed")
		}
	})
}

// PublishPending publishes the pending events, oldest first, and returns how
// many it published. It stops at the first failure, which it returns.
func (o *Outbox) PublishPending(ctx context.Context) (int, error) {
	return o.queue().Publish(ctx, o.pub.Publish)
}

// Prune deletes events published more than 14 days ago.
func (o *Outbox) Prune(ctx context.Context) (int64, error) { return o.queue().Prune(ctx) }

// Backlog is the number of events not yet published (the outbox backlog
// metric).
func (o *Outbox) Backlog(ctx context.Context) (int64, error) { return o.queue().Backlog(ctx) }
