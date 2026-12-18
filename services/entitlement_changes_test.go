package services

import (
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-84 znqr.25: every write that can change a user's entitlements
// publishes TopicEntitlementsChanged, whichever path makes it: group
// membership (either side), a group's catalogues, a catalogue's contents
// and routers, deletes. A burst of writes is one event; other writes
// publish nothing.
func TestEntitlementChangesPublish(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))

	mk := func(v any) { t.Helper(); require.NoError(t, db.Create(v).Error) }
	alice := &models.User{Email: "alice@example.test", Name: "Alice"}
	mk(alice)
	llm := &models.LLM{Name: "One", Vendor: models.OPENAI}
	mk(llm)
	ds := &models.Datasource{Name: "Docs"}
	mk(ds)
	tool := &models.Tool{Name: "Search"}
	mk(tool)
	mr := &models.ModelRouter{Name: "Router", Slug: "router"}
	mk(mr)
	cat := &models.Catalogue{Name: "Main"}
	mk(cat)
	dcat := &models.DataCatalogue{Name: "Data"}
	mk(dcat)
	tcat := &models.ToolCatalogue{Name: "Tools", Tools: []models.Tool{*tool}}
	mk(tcat)
	group := &models.Group{Name: "Engineering"}
	mk(group)

	bus := eventbridge.NewBus()
	var events atomic.Int32
	bus.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { events.Add(1) })
	watchEntitlementChanges(db, NewSystemEventEmitter(bus, "test"))

	// publishes runs write and waits for exactly one event.
	publishes := func(what string, write func() error) {
		t.Helper()
		before := events.Load()
		require.NoError(t, write(), what)
		require.Eventually(t, func() bool { return events.Load() == before+1 }, 2*time.Second, 10*time.Millisecond, "%s publishes", what)
		time.Sleep(2 * entitlementsEmitDelay)
		assert.Equal(t, before+1, events.Load(), "%s is one event", what)
	}
	silent := func(what string, write func() error) {
		t.Helper()
		before := events.Load()
		require.NoError(t, write(), what)
		time.Sleep(3 * entitlementsEmitDelay)
		assert.Equal(t, before, events.Load(), "%s publishes nothing", what)
	}

	publishes("user joins a group", func() error { return group.AddUser(db, alice) })
	publishes("user leaves a group", func() error { return group.RemoveUser(db, alice) })
	publishes("user's groups replaced (SSO sync)", func() error {
		return alice.UpdateGroupMemberships(db, strconv.FormatUint(uint64(group.ID), 10))
	})
	publishes("catalogue joins a group", func() error { return group.AddCatalogue(db, cat) })
	publishes("data catalogue joins a group", func() error { return group.AddDataCatalogue(db, dcat) })
	publishes("tool catalogue joins a group", func() error { return group.AddToolCatalogue(db, tcat) })
	publishes("tool catalogue leaves a group", func() error { return group.RemoveToolCatalogue(db, tcat) })
	publishes("model joins a catalogue", func() error { return cat.AddLLM(db, llm) })
	publishes("model leaves a catalogue", func() error { return cat.RemoveLLM(db, llm) })
	publishes("router joins a catalogue", func() error {
		return db.Model(cat).Association("ModelRouters").Replace([]models.ModelRouter{*mr})
	})
	publishes("datasource joins a data catalogue", func() error { return dcat.AddDatasource(db, ds) })
	publishes("tool leaves a tool catalogue", func() error { return tcat.RemoveTool(db, tool) })
	publishes("catalogue deleted", func() error { return db.Delete(cat).Error })
	publishes("group deleted", func() error { return db.Delete(group).Error })
	publishes("a group saved with members and catalogues", func() error {
		return db.Create(&models.Group{Name: "Ops", Users: []models.User{*alice}, DataCatalogues: []models.DataCatalogue{*dcat}}).Error
	})

	// An admin is unrestricted, so the flag is watched, however it is
	// written; and the role bindings that decide it in Enterprise.
	role := &models.Role{Slug: "custom-admin", Name: "Custom admin"}
	mk(role)
	binding := &models.RoleBinding{SubjectType: "user", SubjectID: alice.ID, RoleID: role.ID, ScopeType: "global"}
	publishes("a role bound", func() error { return db.Create(binding).Error })
	publishes("a role binding removed", func() error { return db.Delete(binding).Error })
	publishes("is_admin set by a targeted update (RBAC's sync)", func() error {
		return db.Model(&models.User{}).Where("id = ?", alice.ID).Update("is_admin", true).Error
	})
	publishes("is_admin cleared by UpdateColumn", func() error {
		return db.Model(&models.User{ID: alice.ID}).UpdateColumn("is_admin", false).Error
	})
	stored := func() *models.User {
		u := &models.User{}
		require.NoError(t, db.First(u, alice.ID).Error)
		return u
	}
	publishes("a whole-user save that makes the user an admin", func() error {
		u := stored()
		u.IsAdmin = true
		return db.Save(u).Error
	})
	silent("a whole-user save that stamps a login", func() error {
		u := stored()
		u.StampLogin(models.LoginMethodPassword)
		return db.Save(u).Error
	})
	silent("a targeted login stamp", func() error {
		return db.Model(&models.User{}).Where("id = ?", alice.ID).Update("last_login_method", models.LoginMethodSSO).Error
	})
	publishes("a whole-user save that demotes the admin", func() error {
		u := stored()
		u.IsAdmin = false
		return db.Save(u).Error
	})

	// A user saved with its Groups loaded has GORM upsert the memberships
	// again (ON CONFLICT DO NOTHING), which publishes: a push that finds
	// nothing changed sends nothing.
	silent("a user renamed", func() error { return db.Model(&models.User{ID: alice.ID}).Update("name", "Alice A").Error })
	silent("an LLM renamed", func() error { return db.Model(llm).Update("name", "Uno").Error })
}

// Registered once, before the database is shared: a Service that gets its
// event bus while other goroutines write (Studio's background workers)
// only swaps the publisher, so -race sees no callback registration racing
// a statement, and the last bus publishes.
func TestEntitlementChangesRegisteredOnce(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	require.NoError(t, WatchEntitlementChanges(db))
	require.NoError(t, WatchEntitlementChanges(db), "a second call registers nothing")

	group := &models.Group{Name: "Engineering"}
	require.NoError(t, db.Create(group).Error)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				db.Where("id = ?", 0).Delete(&models.Group{})
			}
		}
	}()
	var first, last atomic.Int32
	busA, busB := eventbridge.NewBus(), eventbridge.NewBus()
	busA.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { first.Add(1) })
	busB.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { last.Add(1) })
	watchEntitlementChanges(db, NewSystemEventEmitter(busA, "a"))
	watchEntitlementChanges(db, NewSystemEventEmitter(busB, "b"))
	close(stop)
	<-done
	time.Sleep(2 * entitlementsEmitDelay) // the deletes' event, through either bus

	before := last.Load()
	firstBefore := first.Load()
	require.NoError(t, db.Model(group).Update("name", "Eng").Error)
	require.Eventually(t, func() bool { return last.Load() == before+1 }, 2*time.Second, 10*time.Millisecond)
	assert.Equal(t, firstBefore, first.Load(), "the replaced publisher publishes nothing")
}

// A stopped Service publishes nothing more, even an event already
// scheduled, so nothing reaches a bus that is being torn down.
func TestEntitlementEventsStop(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))
	bus := eventbridge.NewBus()
	var events atomic.Int32
	bus.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { events.Add(1) })
	s := &Service{DB: db, SystemEvents: NewSystemEventEmitter(bus, "test")}
	watchEntitlementChanges(db, s.SystemEvents)

	require.NoError(t, db.Create(&models.Group{Name: "Engineering"}).Error)
	s.StopEntitlementEvents()
	time.Sleep(3 * entitlementsEmitDelay)
	assert.Zero(t, events.Load(), "the scheduled event is not published")

	other := &Service{DB: db, SystemEvents: NewSystemEventEmitter(bus, "other")}
	watchEntitlementChanges(db, other.SystemEvents)
	s.StopEntitlementEvents() // not the publisher: changes nothing
	require.NoError(t, db.Create(&models.Group{Name: "Sales"}).Error)
	require.Eventually(t, func() bool { return events.Load() == 1 }, 2*time.Second, 10*time.Millisecond)
}
