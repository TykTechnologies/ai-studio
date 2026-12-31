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

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/services/eventoutbox"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	// handling is how long the handlers of an event have together, so that one
	// that hangs neither holds up the others nor outlives the claim.
	handling = 20 * time.Second
	// maxRetry is the longest wait after a failure. It starts at eventoutbox.Poll and
	// doubles.
	maxRetry = 10 * time.Minute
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

	loop      eventoutbox.Loop
	lastPrune time.Time
}

// New returns the publisher of the replica node.
func New(db *gorm.DB, node string, handlers ...Handler) *Outbox {
	return &Outbox{db: db, node: node, handlers: handlers, now: time.Now, isLeader: replicas.IsLeader}
}

func (o *Outbox) queue() eventoutbox.Queue {
	return eventoutbox.Queue{DB: o.db, Model: &models.GovernanceOutbox{}, Kind: "agent governance", Node: o.node, Now: o.now, RetryAfter: retryAfter}
}

// Start publishes in the background until Stop.
func (o *Outbox) Start() { o.loop.Start("agent governance outbox", nil, o.pass) }

// Stop waits for the publisher to stop.
func (o *Outbox) Stop() { o.loop.Stop() }

func (o *Outbox) pass(ctx context.Context) {
	if o.isLeader() {
		o.queue().Pass(ctx, &o.lastPrune, o.handle, nil)
	}
}

// PublishPending publishes the events that are due, oldest first, and returns how
// many it did, with the errors of the others.
func (o *Outbox) PublishPending(ctx context.Context) (published int, err error) {
	return o.queue().Publish(ctx, o.handle)
}

func (o *Outbox) handle(ctx context.Context, ev eventbridge.Event) error {
	ctx, cancel := context.WithTimeout(ctx, handling)
	defer cancel()
	for _, handle := range o.handlers {
		if err := handle(ctx, ev); err != nil {
			return err
		}
	}
	return nil
}

// retryAfter is the wait after a failure that came after some earlier ones.
func retryAfter(earlier int) time.Duration {
	return min(eventoutbox.Poll<<min(earlier, 10), maxRetry)
}

// Prune deletes events some time after they were published.
func (o *Outbox) Prune(ctx context.Context) (int64, error) { return o.queue().Prune(ctx) }
