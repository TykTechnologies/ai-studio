package services

import (
	"sync"
	"time"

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

// entitlementsEmitDelay coalesces the writes of one change into one event.
const entitlementsEmitDelay = 250 * time.Millisecond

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
// writes.
type entitlementsNotifier struct {
	mu      sync.Mutex
	emit    func()
	pending bool
}

func (n *entitlementsNotifier) changed() {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.pending || n.emit == nil {
		return
	}
	n.pending = true
	time.AfterFunc(entitlementsEmitDelay, func() {
		n.mu.Lock()
		n.pending = false
		emit := n.emit
		n.mu.Unlock()
		emit()
	})
}

// watchEntitlementChanges registers the callback on db, publishing through
// emitter. A later call (another Service on the same database) replaces
// the publisher.
func watchEntitlementChanges(db *gorm.DB, emitter *SystemEventEmitter) {
	if db == nil || emitter == nil {
		return
	}
	n := &entitlementsNotifier{emit: func() {
		emitter.EmitObjectEvent(TopicEntitlementsChanged, "entitlements", "changed", 0, 0, nil)
	}}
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
	register := func(err error) {
		if err != nil {
			logger.Warnf("Entitlement changes: cannot watch the entitlement tables; edges see changes within the token binding cache's max age: %v", err)
		}
	}
	if cb.Create().Get(entitlementsCallback) != nil {
		register(cb.Create().Replace(entitlementsCallback, fn))
		register(cb.Update().Replace(entitlementsCallback, onUpdate))
		register(cb.Delete().Replace(entitlementsCallback, fn))
		return
	}
	register(cb.Create().After("gorm:create").Register(entitlementsCallback, fn))
	register(cb.Update().Before("gorm:update").Register(entitlementsAdminCallback, adminFlagBeforeUpdate))
	register(cb.Update().After("gorm:update").Register(entitlementsCallback, onUpdate))
	register(cb.Delete().After("gorm:delete").Register(entitlementsCallback, fn))
}
