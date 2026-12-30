package studio

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/replicas"
	"github.com/TykTechnologies/midsommar/v2/pkg/safe"
)

// signalTopic is the cluster log topic replica signals (pkg/replicas)
// travel on; the payload is the signal's name.
const signalTopic = "replica.signal"

// replicaBackend connects pkg/replicas to this Studio's cluster membership.
type replicaBackend struct {
	c       *clusterParts
	signals *signalSender
}

// IsLeader: holding the leader lease. A replica without one (a headless
// control plane) never leads; pkg/replicas would take no backend at all to
// mean the only replica, which leads.
func (b replicaBackend) IsLeader() bool {
	return b.c.leadership != nil && b.c.leadership.IsLeader()
}

// Signal queues the signal; it never waits for the database (it is called
// from API requests).
func (b replicaBackend) Signal(_ context.Context, name string) error {
	b.signals.send(name)
	return nil
}

// signalSender writes replica signals to the cluster log in the background.
// Signals of the same name waiting to be written are sent once: a signal
// means "re-read your state", so one is as good as several.
type signalSender struct {
	log     publisher
	mu      sync.Mutex
	pending map[string]bool
	wake    chan struct{}
	stop    chan struct{}
	done    chan struct{}
	once    sync.Once
}

// publisher is the part of the cluster log the sender uses.
type publisher interface {
	Publish(ctx context.Context, topic string, payload []byte) error
}

func newSignalSender(log publisher) *signalSender {
	ss := &signalSender{log: log, pending: map[string]bool{}, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
	go ss.run()
	return ss
}

func (ss *signalSender) send(name string) {
	ss.mu.Lock()
	ss.pending[name] = true
	ss.mu.Unlock()
	select {
	case ss.wake <- struct{}{}:
	default:
	}
}

func (ss *signalSender) run() {
	defer close(ss.done)
	safe.Loop("replica signal sender", ss.stop, ss.loop)
}

func (ss *signalSender) loop() {
	for {
		select {
		case <-ss.wake:
			ss.flush()
		case <-ss.stop:
			ss.flush()
			return
		}
	}
}

func (ss *signalSender) flush() {
	ss.mu.Lock()
	names := make([]string, 0, len(ss.pending))
	for n := range ss.pending {
		names = append(names, n)
	}
	ss.pending = map[string]bool{}
	ss.mu.Unlock()
	for _, name := range names {
		var err error
		for attempt, backoff := 1, 100*time.Millisecond; attempt <= 5; attempt, backoff = attempt+1, backoff*2 {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			err = ss.log.Publish(ctx, signalTopic, []byte(name))
			cancel()
			if err == nil {
				break
			}
			select {
			case <-time.After(backoff):
			case <-ss.stop:
				// Shutting down: use the remaining attempts without waiting.
			}
		}
		if err != nil {
			logger.Errorf("Could not tell the other replicas that %q changed; they may serve stale data until their next refresh: %v", name, err)
		}
	}
}

// close writes what is pending and stops.
func (ss *signalSender) close() {
	ss.once.Do(func() {
		close(ss.stop)
		<-ss.done
	})
}

// connectReplicas makes pkg/replicas answer for this replica: leadership
// from the leader lease (never, without one), signals over the cluster
// event log.
func (c *clusterParts) connectReplicas() {
	c.unsubscribeSignals = c.clusterLog.Subscribe(signalTopic, func(ev cluster.Event) {
		replicas.Deliver(string(ev.Payload))
	})
	c.signals = newSignalSender(c.clusterLog)
	replicas.SetBackend(replicaBackend{c: c, signals: c.signals})
}

// coalescer runs fn in the background after a trigger, once for any number
// of triggers that arrive while it waits or runs. Changes relayed from
// other replicas arrive on the cluster log's reader goroutine, which must
// not block, and often in bursts (a bulk import).
type coalescer struct {
	name  string
	delay time.Duration
	fn    func() error

	mu      sync.Mutex
	pending bool
	running bool
	stopped bool
	wg      sync.WaitGroup
}

func newCoalescer(name string, delay time.Duration, fn func() error) *coalescer {
	return &coalescer{name: name, delay: delay, fn: fn}
}

func (c *coalescer) trigger() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return
	}
	c.pending = true
	if c.running {
		return
	}
	c.running = true
	c.wg.Add(1)
	go c.loop()
}

func (c *coalescer) loop() {
	defer c.wg.Done()
	for {
		time.Sleep(c.delay)
		c.mu.Lock()
		if !c.pending || c.stopped {
			c.running = false
			c.mu.Unlock()
			return
		}
		c.pending = false
		c.mu.Unlock()
		// A panic counts as a failed run: the coalescer keeps running
		// (a goroutine that died here would leave it "running" for good).
		var err error
		if safe.Call(c.name, func() { err = c.fn() }) {
			err = errors.New("panicked")
		}
		if err != nil {
			logger.Errorf("Applying a change from another replica (%s) failed; this replica may serve the old configuration until the next change: %v", c.name, err)
		}
	}
}

// stop waits for a run in progress and drops pending triggers.
func (c *coalescer) stop() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.wg.Wait()
}

// relayedChanges keeps this replica's in-memory state in step with the
// database when other replicas (or code paths that do not refresh it
// themselves) change it.
type relayedChanges struct {
	reloadGateway *coalescer
	clearBudgets  *coalescer
	// plugins applies other replicas' plugin changes, one at a time in
	// event order (starting a plugin takes seconds).
	plugins     chan pluginChange
	pluginsDone chan struct{}
	pluginsMu   sync.Mutex // guards sends against the close in stop
	closed      bool
	unsubscribe func()
}

// pluginChange is one plugin changed on another replica, or, with
// reconcileSince set, every plugin to be checked against the database.
type pluginChange struct {
	topic string
	id    uint
	// reconcileSince: this replica missed cluster events from then on.
	reconcileSince time.Time
}

// gapMargin is added to the time a replica was away from the cluster event
// log when it looks for what changed meanwhile: rows are stamped by the
// replica that wrote them, whose clock is not this one's.
const gapMargin = 5 * time.Minute

// afterGap rebuilds what this replica holds in memory from the database, as
// a restart would: it could not read the cluster event log for away, longer
// than events are kept, so it cannot assume it saw every change. It runs on
// the log's reader goroutine and only triggers background work.
func (rc *relayedChanges) afterGap(away time.Duration) {
	rc.reloadGateway.trigger()
	rc.clearBudgets.trigger()
	// Everything a signal from another replica would have refreshed
	// (budget caches, branding assets, governed metadata, the budget
	// sync's re-sum after a price recalculation).
	replicas.DeliverAll()
	rc.pluginsMu.Lock()
	defer rc.pluginsMu.Unlock()
	if rc.closed {
		return
	}
	select {
	case rc.plugins <- pluginChange{reconcileSince: time.Now().Add(-away - gapMargin)}:
	default:
		logger.Errorf("Too many plugin changes waiting; plugins are not reloaded after this replica missed cluster events, and keep their current state here until they change again or it restarts")
	}
}

func (s *Studio) watchRelayedChanges(bus eventbridge.Bus) {
	service := s.service
	rc := &relayedChanges{
		// The embedded gateway serves LLMs (with their filters and
		// plugins) and datasources from memory.
		reloadGateway: newCoalescer("embedded gateway reload", 200*time.Millisecond, func() error {
			if s.proxy == nil {
				return nil
			}
			return s.proxy.Reload()
		}),
		// Budget checks cache spend per App and team.
		clearBudgets: newCoalescer("budget cache", 50*time.Millisecond, func() error {
			service.ClearBudgetBehaviours()
			if service.Budget != nil {
				service.Budget.ClearCache()
			}
			if service.TeamBudget != nil {
				service.TeamBudget.ClearCache()
			}
			return nil
		}),
	}
	rc.plugins = make(chan pluginChange, 1024)
	rc.pluginsDone = make(chan struct{})
	go func() {
		defer close(rc.pluginsDone)
		for ch := range rc.plugins {
			// One plugin's failure must not stop the others' changes.
			safe.Call("plugin change from another replica", func() {
				if !ch.reconcileSince.IsZero() {
					service.ReconcilePluginsAfterGap(ch.reconcileSince)
					return
				}
				service.ApplyPluginChangeFromReplica(ch.topic, ch.id)
			})
		}
	}()
	sub := bus.SubscribeAll(func(ev eventbridge.Event) {
		if ev.RelayedFrom != "" && strings.HasPrefix(ev.Topic, "system.plugin.") {
			var p struct {
				ObjectID uint `json:"object_id"`
			}
			if err := json.Unmarshal(ev.Payload, &p); err == nil && p.ObjectID != 0 {
				rc.pluginsMu.Lock()
				if !rc.closed {
					select {
					case rc.plugins <- pluginChange{topic: ev.Topic, id: p.ObjectID}:
					default:
						logger.Errorf("Too many plugin changes from other replicas waiting; plugin %d keeps its current state here until it changes again or this replica restarts", p.ObjectID)
					}
				}
				rc.pluginsMu.Unlock()
			}
		}
		switch {
		// Local or relayed: not every write path here reloads the gateway
		// itself (deleting an LLM, any datasource, embedder or filter change).
		case reloadsGateway(ev.Topic):
			rc.reloadGateway.trigger()
		case ev.RelayedFrom != "" && strings.HasPrefix(ev.Topic, "system.app."):
			rc.clearBudgets.trigger()
		}
	})
	removeSignal := replicas.OnSignal(replicas.SignalBudgets, rc.clearBudgets.trigger)
	removeRecalc := replicas.OnSignal(replicas.SignalSpendRecalculated, rc.clearBudgets.trigger)
	// Another replica stored or removed the logo or favicon.
	removeBranding := replicas.OnSignal(replicas.SignalBranding, service.InvalidateBrandingAssets)
	// Another replica changed the project settings or a project.
	removeProjects := replicas.OnSignal(replicas.SignalProjects, func() { service.ProjectsService().ClearCache() })
	// A replica cut off from the cluster event log for longer than events
	// are kept reloads all of the above from the database.
	if s.clusterLog != nil {
		s.clusterLog.OnGap(rc.afterGap)
	}
	rc.unsubscribe = func() {
		bus.Unsubscribe(sub)
		removeSignal()
		removeRecalc()
		removeBranding()
		removeProjects()
	}
	s.relayed = rc
}

// reloadsGateway reports whether a change on topic must reload the
// embedded gateway, which holds LLMs (with their filters and plugins) and
// datasources (with their embedders) in memory. An embedder edit (its key,
// endpoint or "Allow internal host" switch) changes the datasources that
// use it.
func reloadsGateway(topic string) bool {
	for _, prefix := range []string{"system.llm.", "system.datasource.", "system.embedder.", "system.filter.", "system.plugin."} {
		if strings.HasPrefix(topic, prefix) {
			return true
		}
	}
	return false
}

func (rc *relayedChanges) stop() {
	if rc == nil {
		return
	}
	rc.unsubscribe()
	rc.pluginsMu.Lock()
	rc.closed = true
	close(rc.plugins)
	rc.pluginsMu.Unlock()
	<-rc.pluginsDone
	rc.reloadGateway.stop()
	rc.clearBudgets.stop()
}
