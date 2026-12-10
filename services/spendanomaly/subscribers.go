package spendanomaly

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// Subscriber handles a spend anomaly event on the outbox publisher, before
// the event goes on the bus. The bus delivers asynchronously and drops a
// failure, so the subscribers that must not lose an event (notifications,
// audit) run here instead: an error keeps the outbox row, and the event is
// handled again on the next pass. A handler must therefore be idempotent on
// the event_id (EC-27). Relayed copies never reach it: the outbox runs on
// the replica that wrote the event.
type Subscriber interface {
	Handle(ctx context.Context, ev EventV1) error
}

// SubscribedPublisher runs Subscribers on each event, in order, then
// publishes it with Next. The first error stops the chain.
type SubscribedPublisher struct {
	Subscribers []Subscriber
	Next        Publisher
}

// Publish implements Publisher.
func (p SubscribedPublisher) Publish(ctx context.Context, e eventbridge.Event) error {
	if len(p.Subscribers) > 0 {
		var ev EventV1
		if err := json.Unmarshal(e.Payload, &ev); err != nil {
			return fmt.Errorf("decode spend anomaly event %s: %w", e.ID, err)
		}
		for _, s := range p.Subscribers {
			if err := s.Handle(ctx, ev); err != nil {
				return err
			}
		}
	}
	return p.Next.Publish(ctx, e)
}
