// Package eventoutbox publishes events from an outbox table: a table that events are
// written to in the transaction that they are about. Spend anomalies
// (services/spendanomaly) and coding-agent governance
// (services/governanceoutbox) have one each, with the same columns.
//
// An event is claimed (claimed_until), published with its event_id as the bus
// event ID, then marked published. A crash between publishing and marking
// publishes the same event_id again once the claim runs out, so delivery is at
// least once and consumers deduplicate on the ID.
package eventoutbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// Poll is how often a Loop looks for events when nothing wakes it.
	Poll = 5 * time.Second
	// Claim is how long an event is reserved for the replica publishing it; a
	// claim that runs out (a crash) is taken again.
	Claim = 30 * time.Second
	// Retention is how long published events are kept.
	Retention = 14 * 24 * time.Hour
	// Batch bounds the events that are loaded at once.
	Batch = 100

	pruneEvery = time.Hour
)

// Queue is an outbox table as one replica sees it.
type Queue struct {
	DB *gorm.DB
	// Model is the table's model. Kind names its events in errors and logs.
	Model any
	Kind  string
	// Node is the replica.
	Node string
	Now  func() time.Time
	// RetryAfter is the wait after a failure that came after some earlier ones,
	// and the other events go on meanwhile. Without it a failure ends the pass
	// and the next one starts with that event, so events stay in order.
	RetryAfter func(earlier int) time.Duration
}

// row has the columns of an outbox table that publishing needs.
type row struct {
	EventID  string
	Topic    string
	Payload  string
	Attempts int
}

// Publish hands the pending events to handle, oldest first, and returns how many
// were published, with the errors of the others.
func (q Queue) Publish(ctx context.Context, handle func(context.Context, eventbridge.Event) error) (published int, err error) {
	var failed []error
	for {
		var rows []row
		if err := q.pending(ctx).Order("created_at, event_id").Limit(Batch).Find(&rows).Error; err != nil {
			return published, errors.Join(append(failed, fmt.Errorf("load pending %s events: %w", q.Kind, err))...)
		}
		for _, r := range rows {
			ok, err := q.publish(ctx, r, handle)
			if err != nil {
				failed = append(failed, err)
				if q.RetryAfter == nil || ctx.Err() != nil {
					return published, errors.Join(failed...)
				}
			} else if ok {
				published++
			}
		}
		// One that failed is not pending any more. When not even that could be
		// stored, the database is in trouble: the next pass goes on.
		if len(rows) < Batch || len(failed) >= Batch {
			return published, errors.Join(failed...)
		}
	}
}

// pending selects the events that nobody works on, and whose time to try again
// has come.
func (q Queue) pending(ctx context.Context) *gorm.DB {
	return q.DB.WithContext(ctx).Model(q.Model).Where("published_at IS NULL AND (claimed_until IS NULL OR claimed_until < ?)", q.Now().UTC())
}

// publish claims, publishes and marks one event. It returns false when another
// replica holds the claim.
func (q Queue) publish(ctx context.Context, r row, handle func(context.Context, eventbridge.Event) error) (bool, error) {
	res := q.pending(ctx).Where("event_id = ?", r.EventID).
		Updates(map[string]any{"claimed_by": q.Node, "claimed_until": q.Now().UTC().Add(Claim), "attempts": gorm.Expr("attempts + 1")})
	if res.Error != nil {
		return false, fmt.Errorf("claim %s event %s: %w", q.Kind, r.EventID, res.Error)
	}
	if res.RowsAffected == 0 {
		return false, nil
	}

	err := handle(ctx, eventbridge.Event{
		ID:      r.EventID,
		Topic:   r.Topic,
		Origin:  q.Node,
		Dir:     eventbridge.DirLocal,
		Payload: json.RawMessage(r.Payload),
	})
	event := q.DB.WithContext(ctx).Model(q.Model).Where("event_id = ?", r.EventID)
	if err != nil {
		var until any // released, so the next pass retries at once
		if q.RetryAfter != nil {
			until = q.Now().UTC().Add(q.RetryAfter(r.Attempts))
		}
		// Another replica may have the event by now, or this one had lost it to one
		// that has published it. Then its claim or mark stays.
		if uerr := event.Where("claimed_by = ? AND published_at IS NULL", q.Node).
			Updates(map[string]any{"claimed_until": until, "last_error": err.Error()}).Error; uerr != nil {
			logger.Log.Warn().Err(uerr).Str("event_id", r.EventID).Msgf("Outbox of %s events: could not record a publish error", q.Kind)
		}
		return false, fmt.Errorf("publish %s event %s: %w", q.Kind, r.EventID, err)
	}

	// Whoever has the claim by now: the event was delivered, and nobody has to
	// try it again. If this fails the claim runs out and the event is published
	// again with the same event_id, which consumers deduplicate.
	if err := event.Updates(map[string]any{"published_at": q.Now().UTC(), "claimed_until": nil, "last_error": ""}).Error; err != nil {
		return true, fmt.Errorf("mark %s event %s published: %w", q.Kind, r.EventID, err)
	}
	return true, nil
}

// Backlog is the number of events not yet published.
func (q Queue) Backlog(ctx context.Context) (int64, error) {
	var n int64
	if err := q.DB.WithContext(ctx).Model(q.Model).Where("published_at IS NULL").Count(&n).Error; err != nil {
		return 0, fmt.Errorf("count pending %s events: %w", q.Kind, err)
	}
	return n, nil
}

// Prune deletes events published longer ago than Retention.
func (q Queue) Prune(ctx context.Context) (int64, error) {
	res := q.DB.WithContext(ctx).Where("published_at < ?", q.Now().UTC().Add(-Retention)).Delete(q.Model)
	if res.Error != nil {
		return 0, fmt.Errorf("prune %s events: %w", q.Kind, res.Error)
	}
	return res.RowsAffected, nil
}

// Pass publishes what is pending, then calls published if there is one, and
// prunes when last is an hour ago. Only the leader calls it. Errors are logged.
func (q Queue) Pass(ctx context.Context, last *time.Time, handle func(context.Context, eventbridge.Event) error, published func()) {
	if _, err := q.Publish(ctx, handle); err != nil && ctx.Err() == nil {
		logger.Log.Warn().Err(err).Msgf("Outbox of %s events: publishing failed; retrying later", q.Kind)
	}
	if published != nil {
		published()
	}
	if now := q.Now(); now.Sub(*last) >= pruneEvery {
		if _, err := q.Prune(ctx); err == nil {
			*last = now
		} else if ctx.Err() == nil {
			logger.Log.Warn().Err(err).Msgf("Outbox of %s events: pruning failed", q.Kind)
		}
	}
}

// Loop calls a pass in the background. The zero value is a loop not started.
type Loop struct {
	name        string
	cancel      context.CancelFunc
	done        chan struct{}
	stopLeading func()
}

// Start calls pass now, every Poll, on wake (may be nil) and when this replica
// becomes the leader, until Stop.
func (l *Loop) Start(name string, wake <-chan struct{}, pass func(context.Context)) {
	ctx, cancel := context.WithCancel(context.Background())
	l.name, l.cancel, l.done = name, cancel, make(chan struct{})
	leading := make(chan struct{}, 1)
	l.stopLeading = replicas.OnLeading(func() {
		select {
		case leading <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(l.done)
		safe.Loop(name, ctx.Done(), func() {
			ticker := time.NewTicker(Poll)
			defer ticker.Stop()
			for {
				pass(ctx)
				select {
				case <-ctx.Done():
					return
				case <-wake:
				case <-leading:
				case <-ticker.C:
				}
			}
		})
	}()
}

// Stop ends the loop and waits for it.
func (l *Loop) Stop() {
	if l.cancel == nil {
		return
	}
	l.stopLeading()
	l.cancel()
	select {
	case <-l.done:
	case <-time.After(5 * time.Second):
		logger.Log.Warn().Msgf("Stopping the %s timed out", l.name)
	}
}
