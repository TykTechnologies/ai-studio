package grpc

import (
	"sync"
	"sync/atomic"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
)

// configRecomputeWindow bounds the checksum recomputes a burst of
// configuration changes causes. A project asset change updates every
// member App, one system.app.updated event each, and each recompute builds
// every namespace's snapshot. The first change of a burst recomputes at
// once, as before; the rest of the window's changes wait for one recompute
// at its end. The snapshot is read from the database, so the last
// recompute covers every change before it.
var configRecomputeWindow = 500 * time.Millisecond

// configChangeCoalescer holds a burst's state (configChanged).
type configChangeCoalescer struct {
	mu        sync.Mutex
	quietFrom time.Time // changes before then join the window's recompute
	pending   *configChange
	timer     *time.Timer
	// recomputes counts onConfigurationChanged runs when they start, and
	// finished when they end (tests).
	recomputes, finished atomic.Int64
}

type configChange struct {
	topic string
	event eventbridge.Event
}

// configChanged runs onConfigurationChanged for a change seen on the bus,
// coalescing bursts (configRecomputeWindow).
func (s *ControlServer) configChanged(topic string, event eventbridge.Event) {
	c := &s.configCoalesce
	now := time.Now()
	c.mu.Lock()
	if now.Before(c.quietFrom) {
		c.pending = &configChange{topic: topic, event: event}
		if c.timer == nil {
			select {
			case <-s.stopping:
			default:
				c.timer = time.AfterFunc(c.quietFrom.Sub(now), s.flushConfigChange)
			}
		}
		c.mu.Unlock()
		return
	}
	c.quietFrom = now.Add(configRecomputeWindow)
	c.mu.Unlock()
	s.onConfigurationChanged(topic, event)
}

// flushConfigChange runs the recompute a window held back, and opens a
// new window for the changes during it.
func (s *ControlServer) flushConfigChange() {
	c := &s.configCoalesce
	c.mu.Lock()
	p := c.pending
	c.pending, c.timer = nil, nil
	if p != nil {
		c.quietFrom = time.Now().Add(configRecomputeWindow)
	}
	c.mu.Unlock()
	if p == nil {
		return
	}
	select {
	case <-s.stopping:
		return
	default:
	}
	s.onConfigurationChanged(p.topic, p.event)
}

// stopConfigChanges cancels a held-back recompute (Stop).
func (s *ControlServer) stopConfigChanges() {
	c := &s.configCoalesce
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.timer != nil {
		c.timer.Stop()
		c.timer = nil
	}
	c.pending = nil
}
