package spendanomaly

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/metrics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// outboxPoll is how often the publisher looks for events when it is not
	// nudged.
	outboxPoll = 5 * time.Second
	// outboxClaim is how long a claimed event is reserved for the replica
	// publishing it; a claim that runs out (a crash) is taken again.
	outboxClaim = 30 * time.Second
	// outboxRetention is how long published events are kept.
	outboxRetention = 14 * 24 * time.Hour
	// outboxPruneEvery is how often published events are pruned.
	outboxPruneEvery = time.Hour
	// outboxBatch bounds the events one pass publishes.
	outboxBatch = 100
)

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

	cancel      context.CancelFunc
	done        chan struct{}
	stopLeading func()
	lastPrune   time.Time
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

// Start runs the publisher in the background until Stop.
func (o *Outbox) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel = cancel
	o.done = make(chan struct{})
	becameLeader := make(chan struct{}, 1)
	o.stopLeading = replicas.OnLeading(func() {
		select {
		case becameLeader <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(o.done)
		safe.Loop("spend anomaly outbox", ctx.Done(), func() { o.run(ctx, becameLeader) })
	}()
}

// Stop stops the publisher and waits for it.
func (o *Outbox) Stop() {
	if o.stopLeading != nil {
		o.stopLeading()
	}
	if o.cancel == nil {
		return
	}
	o.cancel()
	select {
	case <-o.done:
	case <-time.After(5 * time.Second):
		logger.Log.Warn().Msg("Spend anomaly outbox stop timed out")
	}
}

func (o *Outbox) run(ctx context.Context, becameLeader <-chan struct{}) {
	ticker := time.NewTicker(outboxPoll)
	defer ticker.Stop()
	for {
		o.pass(ctx)
		select {
		case <-ctx.Done():
			return
		case <-o.wake:
		case <-becameLeader:
		case <-ticker.C:
		}
	}
}

// pass publishes what is pending, records the backlog left and prunes, on
// the leader only. Any other replica records a backlog of 0, so a replica
// that lost the lease does not keep exporting its last count.
func (o *Outbox) pass(ctx context.Context) {
	if !o.isLeader() {
		o.setBacklog(ctx, 0)
		return
	}
	if _, err := o.PublishPending(ctx); err != nil && ctx.Err() == nil {
		logger.Log.Warn().Err(err).Msg("Spend anomaly outbox: publishing stopped; retrying on the next pass")
	}
	if n, err := o.Backlog(ctx); err != nil {
		if ctx.Err() == nil {
			logger.Log.Warn().Err(err).Msg("Spend anomaly outbox: counting the backlog failed")
		}
	} else {
		o.setBacklog(ctx, n)
	}
	if now := o.now(); now.Sub(o.lastPrune) >= outboxPruneEvery {
		if _, err := o.Prune(ctx); err != nil && ctx.Err() == nil {
			logger.Log.Warn().Err(err).Msg("Spend anomaly outbox: pruning failed")
		} else {
			o.lastPrune = now
		}
	}
}

// PublishPending publishes the pending events, oldest first, and returns how
// many it published. It stops at the first failure, which it returns.
func (o *Outbox) PublishPending(ctx context.Context) (int, error) {
	db := o.db.WithContext(ctx)
	var published int
	for {
		now := o.now().UTC()
		var rows []models.SpendAnomalyOutbox
		if err := db.Where("published_at IS NULL AND (claimed_until IS NULL OR claimed_until < ?)", now).
			Order("created_at, event_id").Limit(outboxBatch).Find(&rows).Error; err != nil {
			return published, fmt.Errorf("load pending spend anomaly events: %w", err)
		}
		for _, row := range rows {
			ok, err := o.publish(ctx, row)
			if err != nil {
				return published, err
			}
			if ok {
				published++
			}
		}
		if len(rows) < outboxBatch {
			return published, nil
		}
	}
}

// publish claims, publishes and marks one event. It returns false when
// another replica holds the claim.
func (o *Outbox) publish(ctx context.Context, row models.SpendAnomalyOutbox) (bool, error) {
	db := o.db.WithContext(ctx)
	now := o.now().UTC()
	until := now.Add(outboxClaim)
	res := db.Model(&models.SpendAnomalyOutbox{}).
		Where("event_id = ? AND published_at IS NULL AND (claimed_until IS NULL OR claimed_until < ?)", row.EventID, now).
		Updates(map[string]any{"claimed_by": o.nodeID, "claimed_until": until, "attempts": gorm.Expr("attempts + 1")})
	if res.Error != nil {
		return false, fmt.Errorf("claim spend anomaly event %s: %w", row.EventID, res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}

	err := o.pub.Publish(ctx, eventbridge.Event{
		ID:      row.EventID,
		Topic:   row.Topic,
		Origin:  o.nodeID,
		Dir:     eventbridge.DirLocal,
		Payload: json.RawMessage(row.Payload),
	})
	if err != nil {
		// Release the claim so the next pass retries at once.
		if uerr := db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ?", row.EventID).
			Updates(map[string]any{"claimed_until": nil, "last_error": err.Error()}).Error; uerr != nil {
			logger.Log.Warn().Err(uerr).Str("event_id", row.EventID).Msg("Spend anomaly outbox: could not record a publish error")
		}
		return false, fmt.Errorf("publish spend anomaly event %s: %w", row.EventID, err)
	}

	// If this fails the claim runs out and the event is published again
	// with the same event_id, which consumers deduplicate.
	if err := db.Model(&models.SpendAnomalyOutbox{}).Where("event_id = ?", row.EventID).
		Updates(map[string]any{"published_at": o.now().UTC(), "claimed_until": nil, "last_error": ""}).Error; err != nil {
		return true, fmt.Errorf("mark spend anomaly event %s published: %w", row.EventID, err)
	}
	return true, nil
}

// Prune deletes events published more than 14 days ago.
func (o *Outbox) Prune(ctx context.Context) (int64, error) {
	res := o.db.WithContext(ctx).Where("published_at < ?", o.now().UTC().Add(-outboxRetention)).
		Delete(&models.SpendAnomalyOutbox{})
	if res.Error != nil {
		return 0, fmt.Errorf("prune spend anomaly events: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// Backlog is the number of events not yet published (the outbox backlog
// metric).
func (o *Outbox) Backlog(ctx context.Context) (int64, error) {
	var n int64
	if err := o.db.WithContext(ctx).Model(&models.SpendAnomalyOutbox{}).Where("published_at IS NULL").Count(&n).Error; err != nil {
		return 0, fmt.Errorf("count pending spend anomaly events: %w", err)
	}
	return n, nil
}
