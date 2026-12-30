package eventbridge

import (
	"context"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/simonfxr/pubsub"
)

// GRPCStream is the interface for sending/receiving event frames over gRPC.
// This abstraction allows the bridge to work with different stream implementations.
type GRPCStream interface {
	// SendEvent sends an event frame to the remote end
	SendEvent(frame *EventFrame) error
	// RecvEvent receives an event frame from the remote end (blocking)
	RecvEvent() (*EventFrame, error)
}

// Bridge connects a local event bus to a gRPC stream, forwarding events
// based on their direction while preventing feedback loops.
//
// The bridge runs two goroutines:
// - localToRemote: subscribes to local bus and forwards events over gRPC
// - remoteToLocal: reads from gRPC and republishes into local bus
//
// Feedback loops are prevented by:
// 1. Remote events are always marked as DirLocal when republished
// 2. Outbound loop only forwards events matching the node's role:
//   - Control node only forwards DirDown events
//   - Edge nodes only forward DirUp events
type Bridge struct {
	nodeID    string
	isControl bool
	bus       Bus
	stream    GRPCStream
	topics    []string // Topics to export (empty = all)

	mu      sync.RWMutex
	running bool
	cancel  context.CancelFunc
	sub     *pubsub.Subscription
	wg      sync.WaitGroup // Tracks remoteToLocal goroutine for clean shutdown
	// done is closed when both loops of the last Start have returned
	// (localToRemote returns after remoteToLocal); see Wait.
	done chan struct{}

	// droppedSystem counts the system.* events an edge sent that this
	// control node dropped (see remoteToLocal).
	droppedSystem atomic.Uint64
}

// BridgeConfig configures the bridge behavior.
type BridgeConfig struct {
	// NodeID is the identifier for this node ("control" or "edge-xxx")
	NodeID string
	// IsControl indicates if this is the control node (true) or an edge (false)
	IsControl bool
	// Topics is an optional list of topics to export. If empty, all topics are exported.
	Topics []string
}

// NewBridge creates a new bridge instance.
// The bridge is not started until Start() is called.
func NewBridge(config BridgeConfig, bus Bus, stream GRPCStream) *Bridge {
	return &Bridge{
		nodeID:    config.NodeID,
		isControl: config.IsControl,
		bus:       bus,
		stream:    stream,
		topics:    config.Topics,
	}
}

// Start begins the bridge loops. This method is non-blocking.
// Call Stop() to halt the bridge.
func (b *Bridge) Start(ctx context.Context) {
	b.mu.Lock()
	if b.running {
		b.mu.Unlock()
		return
	}
	b.running = true

	ctx, cancel := context.WithCancel(ctx)
	b.cancel = cancel
	b.wg.Add(1) // Track remoteToLocal goroutine
	done := make(chan struct{})
	b.done = done
	b.mu.Unlock()

	go func() {
		defer close(done)
		b.localToRemote(ctx)
	}()
	go b.remoteToLocal(ctx)

	log.Debug().
		Str("node_id", b.nodeID).
		Bool("is_control", b.isControl).
		Msg("Event bridge started")
}

// Stop halts the bridge loops.
func (b *Bridge) Stop() {
	b.mu.Lock()
	defer b.mu.Unlock()

	if b.cancel != nil {
		b.cancel()
	}
	b.running = false

	log.Debug().
		Str("node_id", b.nodeID).
		Msg("Event bridge stopped")
}

// Wait blocks until the loops of the last Start have returned, or timeout
// passes; it reports whether they returned. Call it after Stop and after
// closing the stream (remoteToLocal may be waiting to receive), so that
// nothing of the bridge runs, or logs, once its owner has stopped.
func (b *Bridge) Wait(timeout time.Duration) bool {
	b.mu.RLock()
	done := b.done
	b.mu.RUnlock()
	if done == nil {
		return true
	}
	select {
	case <-done:
		return true
	default:
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
		return true
	case <-t.C:
		return false
	}
}

// IsRunning returns whether the bridge is currently running.
func (b *Bridge) IsRunning() bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.running
}

// localToRemote subscribes to the local bus and forwards events to the remote end.
// Events are filtered based on:
// - Direction: DirLocal events are never forwarded
// - Role: Control only forwards DirDown, edges only forward DirUp
// - Topics: If configured, only matching topics are forwarded
func (b *Bridge) localToRemote(ctx context.Context) {
	log.Debug().
		Str("node_id", b.nodeID).
		Bool("is_control", b.isControl).
		Msg("Bridge localToRemote goroutine started - subscribing to bus")

	sub := b.bus.SubscribeAll(func(ev Event) {
		log.Debug().
			Str("node_id", b.nodeID).
			Bool("is_control", b.isControl).
			Str("topic", ev.Topic).
			Str("event_id", ev.ID).
			Str("dir", ev.Dir.String()).
			Str("origin", ev.Origin).
			Msg("Bridge received event from local bus")

		// Direction filtering: never forward local events
		if ev.Dir == DirLocal {
			log.Debug().
				Str("node_id", b.nodeID).
				Str("event_id", ev.ID).
				Msg("Bridge skipping event - direction is local")
			return
		}

		// Role-based filtering
		if b.isControl && ev.Dir != DirDown {
			log.Debug().
				Str("node_id", b.nodeID).
				Str("event_id", ev.ID).
				Str("dir", ev.Dir.String()).
				Msg("Bridge skipping event - control node only forwards DirDown")
			return
		}
		if !b.isControl && ev.Dir != DirUp {
			log.Debug().
				Str("node_id", b.nodeID).
				Str("event_id", ev.ID).
				Str("dir", ev.Dir.String()).
				Msg("Bridge skipping event - edge node only forwards DirUp")
			return
		}

		// Topic filtering (if configured)
		if len(b.topics) > 0 && !b.topicMatches(ev.Topic) {
			log.Debug().
				Str("node_id", b.nodeID).
				Str("event_id", ev.ID).
				Str("topic", ev.Topic).
				Msg("Bridge skipping event - topic does not match filter")
			return
		}

		frame := ev.ToEventFrame()

		log.Debug().
			Str("node_id", b.nodeID).
			Str("topic", ev.Topic).
			Str("event_id", ev.ID).
			Str("dir", ev.Dir.String()).
			Msg("Bridge forwarding event to remote via stream")

		if err := b.stream.SendEvent(frame); err != nil {
			log.Error().
				Err(err).
				Str("node_id", b.nodeID).
				Str("topic", ev.Topic).
				Str("event_id", ev.ID).
				Msg("Bridge failed to send event to remote")
		} else {
			log.Debug().
				Str("node_id", b.nodeID).
				Str("topic", ev.Topic).
				Str("event_id", ev.ID).
				Str("dir", ev.Dir.String()).
				Msg("Bridge event successfully forwarded to remote")
		}
	})

	b.mu.Lock()
	b.sub = sub
	b.mu.Unlock()

	<-ctx.Done()

	// Wait for remoteToLocal to finish before unsubscribing
	// This prevents a race between Publish and Unsubscribe
	b.wg.Wait()

	b.bus.Unsubscribe(sub)
}

// remoteToLocal receives events from the remote end and republishes them locally.
// All received events are marked as DirLocal to prevent re-forwarding.
func (b *Bridge) remoteToLocal(ctx context.Context) {
	defer b.wg.Done() // Signal completion for clean shutdown
	// A panic ends this direction of the bridge, not the process.
	defer func() {
		if r := recover(); r != nil {
			log.Error().Str("node_id", b.nodeID).Interface("panic", r).Str("stack", string(debug.Stack())).
				Msg("Event bridge receive panicked; events from the peer stop until the stream is re-established")
		}
	}()

	log.Debug().
		Str("node_id", b.nodeID).
		Bool("is_control", b.isControl).
		Msg("Bridge remoteToLocal goroutine started - waiting for events from remote")

	for {
		select {
		case <-ctx.Done():
			log.Debug().
				Str("node_id", b.nodeID).
				Msg("Bridge remoteToLocal stopping - context done")
			return
		default:
			frame, err := b.stream.RecvEvent()
			if err != nil {
				// Check if context was cancelled
				select {
				case <-ctx.Done():
					log.Debug().
						Str("node_id", b.nodeID).
						Msg("Bridge remoteToLocal stopping - context cancelled during recv")
					return
				default:
				}

				log.Debug().
					Err(err).
					Str("node_id", b.nodeID).
					Msg("Bridge failed to receive event from remote, bridge stopping")
				return
			}

			if frame == nil {
				continue
			}

			log.Debug().
				Str("node_id", b.nodeID).
				Str("topic", frame.Topic).
				Str("event_id", frame.ID).
				Str("origin", frame.Origin).
				Int32("dir", frame.Dir).
				Msg("Bridge received event frame from remote")

			// Convert to local event - CRITICAL: mark as DirLocal to prevent loops
			ev := frame.ToEvent()
			// On a control node the peer is an edge.
			ev.FromEdge = b.isControl

			// Object change events (system.*) come from Studio, never from an
			// edge: on the bus they would reload the gateway, clear caches
			// and reach webhooks and plugins as if Studio had changed an
			// object. Logged on the first and every 100th.
			if b.isControl && strings.HasPrefix(ev.Topic, "system.") {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped an object change event (system.*) sent by an edge; only Studio publishes those")
				}
				continue
			}
			// Guardrail alerts and outcome events are raised by Studio only,
			// after checking the compliance event against its own
			// configuration (services.PublishGuardrailEvents); an edge's own
			// guardrail verdicts reach Studio as compliance events on the
			// analytics pulse.
			// credential.changed and oauth.tokens.revoked are Studio's,
			// from its own credential and token writes: one an edge sends
			// is not relayed to other edges.
			if b.isControl && IsCredentialTopic(ev.Topic) {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped a credential event sent by an edge; only Studio raises it")
				}
				continue
			}
			if b.isControl && IsCostAnomalyTopic(ev.Topic) {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped a spend anomaly event (cost.anomaly.*) sent by an edge; only Studio raises those")
				}
				continue
			}
			if b.isControl && IsAgentGovernanceTopic(ev.Topic) {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped an agent governance event (agent.governance.*) sent by an edge; only Studio raises those")
				}
				continue
			}
			if b.isControl && IsBudgetTopic(ev.Topic) {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped a budget event (budget.sync, budget.identity.*, budget.project.*, budget.team.*) sent by an edge; only Studio sends those")
				}
				continue
			}
			if b.isControl && IsGuardrailTopic(ev.Topic) {
				if n := b.droppedSystem.Add(1); n == 1 || n%100 == 0 {
					log.Warn().
						Str("node_id", b.nodeID).
						Str("topic", ev.Topic).
						Str("origin", ev.Origin).
						Uint64("dropped", n).
						Msg("Dropped a guardrail alert or outcome event (guardrail.alert.*, guardrail.outcome.*) sent by an edge; only Studio raises those")
				}
				continue
			}

			log.Debug().
				Str("node_id", b.nodeID).
				Str("topic", ev.Topic).
				Str("event_id", ev.ID).
				Str("origin", ev.Origin).
				Str("dir", ev.Dir.String()).
				Msg("Bridge publishing remote event to local bus")

			b.bus.Publish(ev)

			log.Debug().
				Str("node_id", b.nodeID).
				Str("topic", ev.Topic).
				Str("event_id", ev.ID).
				Str("origin", ev.Origin).
				Msg("Bridge event received from remote and published locally")
		}
	}
}

// topicMatches checks if a topic matches the configured topic filter.
func (b *Bridge) topicMatches(topic string) bool {
	for _, t := range b.topics {
		if t == topic || t == "*" {
			return true
		}
	}
	return false
}
