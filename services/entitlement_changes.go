package services

import (
	"fmt"
	"runtime"
	"sync"
	"time"
	"weak"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// Entitlement changes (TAS-84 znqr.25). The token user links carry each
// user's entitlements to the edges, so a change to them must reach the
// edges as fast as a revocation: a user leaving a group, a catalogue
// leaving a group, or a model leaving a catalogue takes access away. The
// writers are many (the group and catalogue services, user updates, SSO
// group sync, default catalogues), so a GORM callback watches the tables
// the entitlements are read from instead: any create, update or delete on
// one, or a write of a user's is_admin flag (an admin is unrestricted),
// publishes TopicEntitlementsChanged, and no writer can forget to. A
// burst of writes (a group saved with its members and catalogues) is one
// event.
//
// The callback runs when the statement does, which inside a transaction is
// before the commit; the subscriber (the control server) reads again a
// little later for that reason.

// TopicEntitlementsChanged: a group's members or catalogues, or a
// catalogue's contents, changed. Edges get the namespace's token user
// links, and the entitlements on them, again. Relayed to every replica
// (system.*). Payload object: nil; object_id is 0.
const TopicEntitlementsChanged = "system.entitlements.changed"

// entitlementsEmitDelay coalesces the writes of one change into one event:
// it is published once no write has come for this long (a trailing
// debounce, so a change whose statements run slowly, as under load, is
// still one event), and at the latest entitlementsEmitMaxWait after the
// first write of the burst, so a stream of writes cannot hold it back.
const (
	entitlementsEmitDelay   = 250 * time.Millisecond
	entitlementsEmitMaxWait = time.Second
)

const entitlementsCallback = "studio:entitlements_changed"

// entitlementsAdminCallback decides, before an update of users runs,
// whether it writes is_admin.
const entitlementsAdminCallback = "studio:entitlements_admin_flag"

// adminWrittenKey marks, on a statement, an update that writes is_admin.
const adminWrittenKey = "studio:entitlements_admin_written"

// adminFlagBeforeUpdate marks an update of users that writes is_admin:
//
//   - a targeted update naming the column (Update("is_admin", v),
//     Updates(map)), as RBAC's SyncAdminFlag and the evaluator's fix-up
//     write it, only when it differs;
//   - a struct update that sets or selects it;
//   - a whole-user save (Save, as sign-in and the user API do), which
//     writes every column, only when the flag differs from the stored one:
//     one indexed read per user save, so a sign-in publishes nothing.
//
// GORM drops the SET clause once the update has run, so this decides
// before it.
func adminFlagBeforeUpdate(tx *gorm.DB) {
	if tx.Error != nil || tx.Statement.Table != "users" {
		return
	}
	mark := func() { tx.Statement.Settings.Store(adminWrittenKey, true) }
	selected := func(name string) bool {
		for _, c := range tx.Statement.Selects {
			if c == name || c == "*" {
				return true
			}
		}
		return false
	}
	switch d := tx.Statement.Dest.(type) {
	case map[string]interface{}:
		_, a := d["is_admin"]
		_, b := d["IsAdmin"]
		if a || b {
			mark()
		}
	case *models.User:
		if d == nil {
			return
		}
		if !selected("*") {
			if d.IsAdmin || selected("is_admin") || selected("IsAdmin") {
				mark()
			}
			return
		}
		if d.ID == 0 {
			return
		}
		var stored []bool
		if err := tx.Session(&gorm.Session{NewDB: true}).Table("users").Where("id = ?", d.ID).Pluck("is_admin", &stored).Error; err != nil {
			mark() // unknown: a push that finds nothing changed sends nothing
			return
		}
		if len(stored) == 1 && stored[0] != d.IsAdmin {
			mark()
		}
	}
}

// adminFlagWritten reports whether the update was marked by
// adminFlagBeforeUpdate.
func adminFlagWritten(tx *gorm.DB) bool {
	_, ok := tx.Statement.Settings.Load(adminWrittenKey)
	return ok
}

// entitlementTables are the tables delegationEntitlements reads: the
// users' groups, and each join from a group to a catalogue and from the
// catalogue to its resources, with the group and catalogue tables (a soft
// delete entitles to nothing).
//
// Role bindings are watched too: in Enterprise they decide users.is_admin,
// and an admin is unrestricted (delegationEntitlements). The flag itself
// is watched by adminFlagWritten.
func entitlementTables() map[string]bool {
	t := map[string]bool{"user_groups": true, "groups": true, "role_bindings": true}
	for _, j := range entitlementJoins {
		t[j.groupJoin], t[j.catalogues], t[j.itemJoin] = true, true, true
	}
	return t
}

// entitlementsNotifier publishes TopicEntitlementsChanged once per burst of
// writes, through the emitter of the last Service on the database.
type entitlementsNotifier struct {
	mu      sync.Mutex
	emitter *SystemEventEmitter
	// pending: a burst is open, from its first write (first) to its last
	// so far (last); one timer is scheduled for it. burst numbers the
	// bursts, so a timer of one already flushed does nothing.
	pending     bool
	first, last time.Time
	burst       uint64
	// emitting is held while an event is published, so detaching the
	// emitter waits for one in flight (the bus may be torn down next).
	emitting sync.Mutex
	// now and after are the clock: time.Now and time.AfterFunc, or a
	// test's.
	now   func() time.Time
	after func(time.Duration, func())
}

func (n *entitlementsNotifier) clock() (func() time.Time, func(time.Duration, func())) {
	if n.now != nil && n.after != nil {
		return n.now, n.after
	}
	return time.Now, func(d time.Duration, f func()) { time.AfterFunc(d, f) }
}

func (n *entitlementsNotifier) changed() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.emitter == nil {
		return
	}
	now, after := n.clock()
	n.last = now()
	if n.pending {
		return // the scheduled timer sees the later write (fire)
	}
	n.pending, n.first = true, n.last
	n.burst++
	burst := n.burst
	after(entitlementsEmitDelay, func() { n.fire(burst) })
}

// fire publishes the burst's event once it has been quiet for
// entitlementsEmitDelay or open for entitlementsEmitMaxWait, and waits
// again otherwise. A burst already published (flush) is left alone.
func (n *entitlementsNotifier) fire(burst uint64) {
	n.emitting.Lock()
	defer n.emitting.Unlock()
	n.mu.Lock()
	if !n.pending || n.burst != burst {
		n.mu.Unlock()
		return
	}
	now, after := n.clock()
	t := now()
	due := n.last.Add(entitlementsEmitDelay)
	if deadline := n.first.Add(entitlementsEmitMaxWait); deadline.Before(due) {
		due = deadline
	}
	if t.Before(due) {
		after(due.Sub(t), func() { n.fire(burst) })
		n.mu.Unlock()
		return
	}
	n.pending = false
	emitter := n.emitter
	n.mu.Unlock()
	if emitter != nil {
		emitter.EmitObjectEvent(TopicEntitlementsChanged, "entitlements", "changed", 0, 0, nil)
	}
}

// flush publishes the open burst's event now, if there is one, and returns
// once it, or one being published, has been.
func (n *entitlementsNotifier) flush() {
	n.emitting.Lock()
	defer n.emitting.Unlock()
	n.mu.Lock()
	if !n.pending {
		n.mu.Unlock()
		return
	}
	n.pending = false
	emitter := n.emitter
	n.mu.Unlock()
	if emitter != nil {
		emitter.EmitObjectEvent(TopicEntitlementsChanged, "entitlements", "changed", 0, 0, nil)
	}
}

func (n *entitlementsNotifier) setEmitter(e *SystemEventEmitter) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.emitter = e
}

// detach stops publishing through e, if it is the publisher, once an
// event in flight has been published.
func (n *entitlementsNotifier) detach(e *SystemEventEmitter) {
	n.mu.Lock()
	if n.emitter == e {
		n.emitter = nil
	}
	n.mu.Unlock()
	n.emitting.Lock()
	n.emitting.Unlock() //nolint:staticcheck // waits for an emission in flight
}

// entitlementNotifiers holds the notifier of each database handle that is
// watched, by its *gorm.Config. Session, WithContext and Debug copy the
// Config, so a handle made with them is not found here: watch and look up the
// handle the Service was made with.
//
// The key is weak and the entry goes when the handle is collected. An entry
// is not removed when a Service stops (StopEntitlementEvents): the callbacks
// stay registered on the handle, so another Service on it needs the same
// notifier and must not register them again. Until that stop the notifier
// holds its publisher's bus, and with it whatever the subscribers refer to.
var (
	entitlementNotifiersMu sync.Mutex
	entitlementNotifiers   = map[weak.Pointer[gorm.Config]]*entitlementsNotifier{}
)

// entitlementsNotifierOf returns db's notifier, or nil when nobody watches it.
func entitlementsNotifierOf(db *gorm.DB) *entitlementsNotifier {
	entitlementNotifiersMu.Lock()
	defer entitlementNotifiersMu.Unlock()
	return entitlementNotifiers[weak.Make(db.Config)]
}

// WatchEntitlementChanges registers the callbacks that publish
// TopicEntitlementsChanged on db, once; they publish nothing until a
// Service on db has an event bus (SetEventBus).
//
// Call it before db is shared between goroutines: GORM's callback
// registration is not safe while statements run. studio.New calls it
// first; SetEventBus registers them itself on a database nobody did, which
// is only safe while nothing else uses it (tests).
func WatchEntitlementChanges(db *gorm.DB) error {
	_, err := entitlementsNotifierFor(db)
	return err
}

func entitlementsNotifierFor(db *gorm.DB) (*entitlementsNotifier, error) {
	if db == nil {
		return nil, nil
	}
	entitlementNotifiersMu.Lock()
	defer entitlementNotifiersMu.Unlock()
	key := weak.Make(db.Config)
	if n, ok := entitlementNotifiers[key]; ok {
		return n, nil
	}
	n := &entitlementsNotifier{}
	tables := entitlementTables()
	fn := func(tx *gorm.DB) {
		if tx.Error == nil && tables[tx.Statement.Table] {
			n.changed()
		}
	}
	onUpdate := func(tx *gorm.DB) {
		fn(tx)
		if tx.Error == nil && adminFlagWritten(tx) {
			n.changed()
		}
	}
	cb := db.Callback()
	for _, register := range []func() error{
		func() error { return cb.Create().After("gorm:create").Register(entitlementsCallback, fn) },
		func() error {
			return cb.Update().Before("gorm:update").Register(entitlementsAdminCallback, adminFlagBeforeUpdate)
		},
		func() error { return cb.Update().After("gorm:update").Register(entitlementsCallback, onUpdate) },
		func() error { return cb.Delete().After("gorm:delete").Register(entitlementsCallback, fn) },
	} {
		if err := register(); err != nil {
			return nil, fmt.Errorf("watch the entitlement tables: %w", err)
		}
	}
	entitlementNotifiers[key] = n
	runtime.AddCleanup(db.Config, func(key weak.Pointer[gorm.Config]) {
		entitlementNotifiersMu.Lock()
		defer entitlementNotifiersMu.Unlock()
		delete(entitlementNotifiers, key)
	}, key)
	return n, nil
}

// watchEntitlementChanges makes db's callbacks publish through emitter,
// registering them if nobody has. A later call (another Service on the
// same database) replaces the publisher.
func watchEntitlementChanges(db *gorm.DB, emitter *SystemEventEmitter) {
	if db == nil || emitter == nil {
		return
	}
	n, err := entitlementsNotifierFor(db)
	if err != nil {
		logger.Warnf("Entitlement changes: edges see them within the token binding cache's max age: %v", err)
		return
	}
	n.setEmitter(emitter)
}

// FlushEntitlementEvents publishes now the TopicEntitlementsChanged that
// the writes made so far are waiting on (the debounce), and returns once it
// has been published: on this Service's database, through whichever
// Service publishes for it. For tests that count events around writes,
// and for a shutdown that must publish an open burst before the bus goes.
func (s *Service) FlushEntitlementEvents() {
	if s.DB == nil {
		return
	}
	if n := entitlementsNotifierOf(s.DB); n != nil {
		n.flush()
	}
}

// StopEntitlementEvents stops this Service's publishing of
// TopicEntitlementsChanged, waiting for an event in flight: call it
// before the event bus is torn down.
func (s *Service) StopEntitlementEvents() {
	if s.DB == nil || s.SystemEvents == nil {
		return
	}
	if n := entitlementsNotifierOf(s.DB); n != nil {
		n.detach(s.SystemEvents)
	}
}
