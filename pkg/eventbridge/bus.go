package eventbridge

import (
	"encoding/json"
	"runtime/debug"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
	"github.com/simonfxr/pubsub"
)

// Bus is the interface for the local event bus.
// It provides publish/subscribe functionality for Event objects.
type Bus interface {
	// Subscribe registers a callback for events on a specific topic.
	// Returns a subscription that can be used to unsubscribe.
	Subscribe(topic string, fn func(Event)) *pubsub.Subscription

	// SubscribeAll registers a callback for all events regardless of topic.
	// Returns a subscription that can be used to unsubscribe.
	SubscribeAll(fn func(Event)) *pubsub.Subscription

	// Unsubscribe removes a subscription.
	Unsubscribe(sub *pubsub.Subscription)

	// Publish sends an event to all subscribers of the event's topic.
	Publish(event Event)
}

// PubSubBus is the Bus of this process. It is safe for concurrent use, also
// from its subscribers.
//
// It keeps its own subscribers. simonfxr/pubsub makes the handles and never
// gets an event: its Publish reads a subscription's state without
// synchronization while its Unsubscribe writes it.
type PubSubBus struct {
	handles       *pubsub.Bus
	wildcardTopic string

	mu sync.RWMutex
	// subs is by topic, the newest first. A slice is replaced, never changed:
	// Publish goes through it without the lock.
	subs map[string][]subscriber
}

type subscriber struct {
	handle *pubsub.Subscription
	fn     func(Event)
}

// NewBus creates a new PubSubBus instance.
func NewBus() *PubSubBus {
	return &PubSubBus{
		handles:       pubsub.NewBus(),
		wildcardTopic: "__eventbridge_wildcard__",
		subs:          map[string][]subscriber{},
	}
}

// Subscribe registers a callback for events on a specific topic.
func (b *PubSubBus) Subscribe(topic string, fn func(Event)) *pubsub.Subscription {
	fn = guarded(fn)
	b.mu.Lock()
	defer b.mu.Unlock()
	sub := subscriber{b.handles.Subscribe(topic, fn), fn}
	b.subs[topic] = append([]subscriber{sub}, b.subs[topic]...)
	return sub.handle
}

// guarded recovers a panic in a subscriber. Subscribers run on the
// publisher's goroutine (an API request, an edge stream, the cluster log
// reader): one subscriber's panic must neither end that goroutine (or the
// process) nor keep the event from the subscribers after it.
//
// The package recovers by itself rather than through pkg/safe: plugins and
// the microgateway import it, and pkg/safe brings Studio's logger and
// metrics (gorm, OpenTelemetry, Prometheus) into their module graphs.
func guarded(fn func(Event)) func(Event) {
	return func(ev Event) {
		defer func() {
			if r := recover(); r != nil {
				log.Error().Str("topic", ev.Topic).Str("event_id", ev.ID).Interface("panic", r).
					Str("stack", string(debug.Stack())).
					Msg("An event bus subscriber panicked; it missed this event")
			}
		}()
		fn(ev)
	}
}

// SubscribeAll registers a callback for all events.
// This is implemented by subscribing to a special wildcard topic that
// receives all published events.
func (b *PubSubBus) SubscribeAll(fn func(Event)) *pubsub.Subscription {
	return b.Subscribe(b.wildcardTopic, fn)
}

// Unsubscribe removes a subscription. An event that is being published can
// still reach it if its turn had come.
func (b *PubSubBus) Unsubscribe(sub *pubsub.Subscription) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.handles.Unsubscribe(sub) {
		return
	}
	for topic, subs := range b.subs {
		i := slices.IndexFunc(subs, func(s subscriber) bool { return s.handle == sub })
		if i < 0 {
			continue
		}
		if len(subs) == 1 {
			delete(b.subs, topic)
		} else {
			b.subs[topic] = slices.Concat(subs[:i], subs[i+1:])
		}
		return
	}
}

// Publish sends an event to all subscribers of the event's topic
// and to all wildcard subscribers, on the caller's goroutine.
func (b *PubSubBus) Publish(event Event) {
	b.publish(event.Topic, event)
	b.publish(b.wildcardTopic, event)
}

func (b *PubSubBus) publish(topic string, event Event) {
	b.mu.RLock()
	subs := b.subs[topic]
	b.mu.RUnlock()
	for _, s := range subs {
		if s.handle.Subscribed() {
			s.fn(event)
		}
	}
}

// PublishLocal is a helper to publish local-only events that won't be forwarded.
func PublishLocal(bus Bus, nodeID, topic string, payload interface{}) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	bus.Publish(Event{
		ID:      uuid.NewString(),
		Topic:   topic,
		Origin:  nodeID,
		Dir:     DirLocal,
		Payload: data,
	})
	return nil
}

// PublishUp is a helper to publish events from edge to control.
func PublishUp(bus Bus, nodeID, topic string, payload interface{}) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	bus.Publish(Event{
		ID:      uuid.NewString(),
		Topic:   topic,
		Origin:  nodeID,
		Dir:     DirUp,
		Payload: data,
	})
	return nil
}

// PublishDown is a helper to publish events from control to edges.
func PublishDown(bus Bus, nodeID, topic string, payload interface{}) error {
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	bus.Publish(Event{
		ID:      uuid.NewString(),
		Topic:   topic,
		Origin:  nodeID,
		Dir:     DirDown,
		Payload: data,
	})
	return nil
}

// NewEvent creates a new event with a generated UUID.
func NewEvent(topic, origin string, dir Direction, payload interface{}) (Event, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return Event{}, err
	}

	return Event{
		ID:      uuid.NewString(),
		Topic:   topic,
		Origin:  origin,
		Dir:     dir,
		Payload: data,
	}, nil
}

// NewEventRaw creates a new event with pre-marshaled JSON payload.
func NewEventRaw(topic, origin string, dir Direction, payload json.RawMessage) Event {
	return Event{
		ID:      uuid.NewString(),
		Topic:   topic,
		Origin:  origin,
		Dir:     dir,
		Payload: payload,
	}
}
