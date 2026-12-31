// Package governanceoutbox publishes the events of coding-agent governance
// (pkg/agentgovernance): integrity alerts and bypass findings. An event is
// written in the transaction that changes its subject (Add), and published by the
// leading replica (Outbox).
package governanceoutbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	poll = 5 * time.Second
	// claim is how long an event is reserved for the replica that publishes it.
	// After a crash, another one takes it then.
	claim = 30 * time.Second
	// handling is how long the handlers of an event have together, so that one
	// that hangs neither holds up the others nor outlives the claim.
	handling = 20 * time.Second
	// maxRetry is the longest wait after a failure. It starts at poll and doubles.
	maxRetry   = 10 * time.Minute
	batch      = 100
	retention  = 14 * 24 * time.Hour // of published events
	pruneEvery = time.Hour
)

// Add writes an event about a subject (an IntegrityAlert or BypassFinding) in tx.
// payload makes it, with its id. It has ids, names and flags, and never content, a
// path or an email address.
func Add(tx *gorm.DB, topic string, subjectID uint, now time.Time, payload func(eventID string) any) error {
	if !eventbridge.IsAgentGovernanceTopic(topic) {
		return fmt.Errorf("%q is no topic of coding-agent governance", topic)
	}
	id, err := uuid.NewV7() // in the order of writes, for events of one instant
	if err != nil {
		return fmt.Errorf("event id for %s: %w", topic, err)
	}
	body, err := json.Marshal(payload(id.String()))
	if err != nil {
		return fmt.Errorf("encode %s: %w", topic, err)
	}
	row := models.GovernanceOutbox{EventID: id.String(), Topic: topic, SubjectID: subjectID, Payload: string(body), CreatedAt: now.UTC()}
	if err := tx.Create(&row).Error; err != nil {
		return fmt.Errorf("write %s to the outbox: %w", topic, err)
	}
	return nil
}

// Handler does something with an event. It can get one again, after a failure or
// a crash, and has to know it by its id. It has to stop when ctx ends. Its error is
// stored and logged: it may name a person by id only, never by email address or
// name.
type Handler func(context.Context, eventbridge.Event) error

// ToBus publishes on the event bus. It has to be the last handler: the bus
// delivers to its subscribers later, and does not report what they fail at.
func ToBus(bus eventbridge.Bus) Handler {
	return func(_ context.Context, ev eventbridge.Event) error {
		if bus == nil {
			return errors.New("no event bus")
		}
		bus.Publish(ev)
		return nil
	}
}

// Outbox gives each event to its handlers, in their order, on the leading
// replica. An event counts as published once all of them took it. Else it is tried
// again later, from the first handler on, and the other events go on: none depends
// on another one.
type Outbox struct {
	db       *gorm.DB
	node     string
	handlers []Handler
	now      func() time.Time
	isLeader func() bool

	cancel      context.CancelFunc
	done        chan struct{}
	stopLeading func()
	lastPrune   time.Time
}

// New returns the publisher of the replica node.
func New(db *gorm.DB, node string, handlers ...Handler) *Outbox {
	return &Outbox{db: db, node: node, handlers: handlers, now: time.Now, isLeader: replicas.IsLeader}
}

// Start publishes in the background until Stop.
func (o *Outbox) Start() {
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel, o.done = cancel, make(chan struct{})
	leading := make(chan struct{}, 1)
	o.stopLeading = replicas.OnLeading(func() {
		select {
		case leading <- struct{}{}:
		default:
		}
	})
	go func() {
		defer close(o.done)
		safe.Loop("agent governance outbox", ctx.Done(), func() {
			ticker := time.NewTicker(poll)
			defer ticker.Stop()
			for {
				o.pass(ctx)
				select {
				case <-ctx.Done():
					return
				case <-leading:
				case <-ticker.C:
				}
			}
		})
	}()
}

// Stop waits for the publisher to stop.
func (o *Outbox) Stop() {
	if o.cancel == nil {
		return
	}
	o.stopLeading()
	o.cancel()
	select {
	case <-o.done:
	case <-time.After(5 * time.Second):
		logger.Warnf("Agent governance outbox: stopping timed out")
	}
}

func (o *Outbox) pass(ctx context.Context) {
	if !o.isLeader() {
		return
	}
	if _, err := o.PublishPending(ctx); err != nil && ctx.Err() == nil {
		logger.Warnf("Agent governance outbox: some events are tried again later: %v", err)
	}
	if now := o.now(); now.Sub(o.lastPrune) >= pruneEvery {
		if _, err := o.Prune(ctx); err == nil {
			o.lastPrune = now
		} else if ctx.Err() == nil {
			logger.Warnf("Agent governance outbox: %v", err)
		}
	}
}

// PublishPending publishes the events that are due, oldest first, and returns how
// many it did, with the errors of the others.
func (o *Outbox) PublishPending(ctx context.Context) (published int, err error) {
	var failed []error
	for {
		var due []models.GovernanceOutbox
		if err := o.due(o.db.WithContext(ctx)).Order("created_at, event_id").Limit(batch).Find(&due).Error; err != nil {
			return published, errors.Join(append(failed, fmt.Errorf("load events: %w", err))...)
		}
		for i := range due {
			ok, err := o.publish(ctx, &due[i])
			if ctx.Err() != nil {
				return published, ctx.Err()
			}
			if err != nil {
				failed = append(failed, fmt.Errorf("event %s: %w", due[i].EventID, err))
			} else if ok {
				published++
			}
		}
		// One that failed is not due any more. When not even that could be stored,
		// the database is in trouble: the next pass goes on.
		if len(due) < batch || len(failed) >= batch {
			return published, errors.Join(failed...)
		}
	}
}

// due selects the events that nobody works on, and whose time to try again has
// come.
func (o *Outbox) due(db *gorm.DB) *gorm.DB {
	return db.Where("published_at IS NULL AND (claimed_until IS NULL OR claimed_until < ?)", o.now().UTC())
}

// publish reports false when another replica was faster.
func (o *Outbox) publish(ctx context.Context, row *models.GovernanceOutbox) (bool, error) {
	db := o.db.WithContext(ctx)
	res := o.due(db.Model(&models.GovernanceOutbox{})).Where("event_id = ?", row.EventID).
		Updates(map[string]any{"claimed_by": o.node, "claimed_until": o.now().UTC().Add(claim), "attempts": gorm.Expr("attempts + 1")})
	if res.Error != nil || res.RowsAffected == 0 {
		return false, res.Error
	}
	ev := eventbridge.Event{ID: row.EventID, Topic: row.Topic, Origin: o.node, Dir: eventbridge.DirLocal, Payload: json.RawMessage(row.Payload)}
	handled, cancel := context.WithTimeout(ctx, handling)
	defer cancel()
	for _, handle := range o.handlers {
		if err := handle(handled, ev); err != nil {
			// Another replica may have the event by now, or this one had lost it to
			// one that has published it.
			return false, errors.Join(err, o.set(db.Where("claimed_by = ? AND published_at IS NULL", o.node), row, map[string]any{"claimed_until": o.now().UTC().Add(retryAfter(row.Attempts)), "last_error": err.Error()}))
		}
	}
	// Whoever has the claim by now: every handler has had the event, and nobody has
	// to try it again.
	return true, o.set(db, row, map[string]any{"published_at": o.now().UTC(), "claimed_until": nil, "last_error": ""})
}

func (o *Outbox) set(db *gorm.DB, row *models.GovernanceOutbox, values map[string]any) error {
	return db.Model(&models.GovernanceOutbox{}).Where("event_id = ?", row.EventID).Updates(values).Error
}

// retryAfter is the wait after a failure that came after some earlier ones.
func retryAfter(earlier int) time.Duration {
	return min(poll<<min(earlier, 10), maxRetry)
}

// Prune deletes events some time after they were published.
func (o *Outbox) Prune(ctx context.Context) (int64, error) {
	res := o.db.WithContext(ctx).Where("published_at < ?", o.now().UTC().Add(-retention)).Delete(&models.GovernanceOutbox{})
	if res.Error != nil {
		return 0, fmt.Errorf("prune events: %w", res.Error)
	}
	return res.RowsAffected, nil
}
