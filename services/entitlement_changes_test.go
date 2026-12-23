package services

import (
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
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
	studiodb.CloseAfter(t, db)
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
	// The notifier's clock is the test's: a write takes no time on it,
	// however slowly its SQL runs, so what is counted is the events of one
	// change, not how the debounce falls on a loaded machine.
	clk := useFakeEmitClock(t, db)

	// publishes runs write and checks it is exactly one event.
	publishes := func(what string, write func() error) {
		t.Helper()
		before := events.Load()
		require.NoError(t, write(), what)
		clk.drain()
		assert.Equal(t, before+1, events.Load(), "%s is one event", what)
	}
	silent := func(what string, write func() error) {
		t.Helper()
		before := events.Load()
		require.NoError(t, write(), what)
		clk.drain()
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
	studiodb.CloseAfter(t, db)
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
	// The deletes' event, through either bus, is published before the
	// counts are taken: a trailing debounce under load would otherwise
	// land after them.
	(&Service{DB: db}).FlushEntitlementEvents()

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
	studiodb.CloseAfter(t, db)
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

// fakeEmitClock is an entitlementsNotifier clock that moves only when the
// test says.
type fakeEmitClock struct {
	mu     sync.Mutex
	t      time.Time
	timers []fakeEmitTimer
}

type fakeEmitTimer struct {
	at time.Time
	f  func()
}

func (c *fakeEmitClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeEmitClock) after(d time.Duration, f func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = append(c.timers, fakeEmitTimer{at: c.t.Add(d), f: f})
}

// advance moves the clock by d, firing the timers due on the way, in
// order.
func (c *fakeEmitClock) advance(d time.Duration) {
	c.mu.Lock()
	end := c.t.Add(d)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		next := -1
		for i, tm := range c.timers {
			if !tm.at.After(end) && (next < 0 || tm.at.Before(c.timers[next].at)) {
				next = i
			}
		}
		if next < 0 {
			c.t = end
			c.mu.Unlock()
			return
		}
		tm := c.timers[next]
		c.timers = append(c.timers[:next], c.timers[next+1:]...)
		c.t = tm.at
		c.mu.Unlock()
		tm.f()
	}
}

// drain runs the clock until no timer is left.
func (c *fakeEmitClock) drain() { c.advance(time.Hour) }

// useFakeEmitClock gives db's entitlement notifier a fake clock.
func useFakeEmitClock(t *testing.T, db *gorm.DB) *fakeEmitClock {
	t.Helper()
	n, err := entitlementsNotifierFor(db)
	require.NoError(t, err)
	c := &fakeEmitClock{t: time.Unix(0, 0)}
	n.mu.Lock()
	n.now, n.after = c.now, c.after
	n.mu.Unlock()
	return c
}

// The debounce trails: writes closer together than entitlementsEmitDelay
// are one event, however long the burst runs (a change whose statements
// run slowly), up to entitlementsEmitMaxWait after its first write; then
// it publishes and the writes after start a new burst.
func TestEntitlementsNotifierDebounce(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	studiodb.CloseAfter(t, db)
	bus := eventbridge.NewBus()
	var events atomic.Int32
	bus.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { events.Add(1) })
	watchEntitlementChanges(db, NewSystemEventEmitter(bus, "test"))
	clk := useFakeEmitClock(t, db)
	n, err := entitlementsNotifierFor(db)
	require.NoError(t, err)

	n.changed()
	clk.advance(entitlementsEmitDelay - time.Millisecond)
	assert.Zero(t, events.Load(), "not before the delay")
	clk.advance(time.Millisecond)
	assert.EqualValues(t, 1, events.Load(), "a quiet delay after the write")

	// Writes 200 ms apart, as one slow change: no event while they come.
	gap := entitlementsEmitDelay - 50*time.Millisecond
	n.changed()
	clk.advance(gap)
	n.changed()
	clk.advance(gap)
	n.changed()
	clk.advance(gap)
	assert.EqualValues(t, 1, events.Load(), "a burst still being written is not published")
	clk.drain()
	assert.EqualValues(t, 2, events.Load(), "the slow change is one event")

	// A stream of writes is published at the max wait, then again after it.
	for elapsed := time.Duration(0); elapsed < entitlementsEmitMaxWait+gap; elapsed += gap {
		n.changed()
		clk.advance(gap)
	}
	assert.EqualValues(t, 3, events.Load(), "the stream is published at the max wait")
	clk.drain()
	assert.EqualValues(t, 4, events.Load(), "and its later writes once quiet")
	clk.drain()
	assert.EqualValues(t, 4, events.Load(), "nothing more")
}

// FlushEntitlementEvents publishes the open burst's event at once; its
// timer then publishes nothing more, and a flush with nothing open
// publishes nothing.
func TestFlushEntitlementEvents(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	studiodb.CloseAfter(t, db)
	require.NoError(t, models.InitModels(db))
	bus := eventbridge.NewBus()
	var events atomic.Int32
	bus.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { events.Add(1) })
	s := &Service{DB: db, SystemEvents: NewSystemEventEmitter(bus, "test")}
	watchEntitlementChanges(db, s.SystemEvents)
	clk := useFakeEmitClock(t, db)

	require.NoError(t, db.Create(&models.Group{Name: "Engineering"}).Error)
	assert.Zero(t, events.Load(), "debounced")
	s.FlushEntitlementEvents()
	assert.EqualValues(t, 1, events.Load(), "published by the flush")
	clk.drain()
	assert.EqualValues(t, 1, events.Load(), "the flushed burst's timer publishes nothing")
	s.FlushEntitlementEvents()
	assert.EqualValues(t, 1, events.Load(), "nothing open: nothing published")

	require.NoError(t, db.Create(&models.Group{Name: "Sales"}).Error)
	clk.drain()
	assert.EqualValues(t, 2, events.Load(), "the next burst is published as usual")
	(&Service{}).FlushEntitlementEvents() // no database: nothing to do
}

// openEntitlementsDB returns a migrated database that is closed when the test
// ends.
func openEntitlementsDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { sqlDB.Close() })
	require.NoError(t, models.InitModels(db))
	return db
}

// entitlementsPublisher returns a Service that publishes db's entitlement
// changes, and the count of the events it has published.
func entitlementsPublisher(db *gorm.DB) (*Service, *atomic.Int32) {
	events := new(atomic.Int32)
	bus := eventbridge.NewBus()
	bus.Subscribe(TopicEntitlementsChanged, func(eventbridge.Event) { events.Add(1) })
	s := &Service{DB: db, SystemEvents: NewSystemEventEmitter(bus, "test")}
	watchEntitlementChanges(db, s.SystemEvents)
	return s, events
}

// Two Studios in one process: when one stops and its database handle is
// collected, the other's entitlement changes are still published.
func TestEntitlementEvents_AnotherStudioStops(t *testing.T) {
	db := openEntitlementsDB(t)
	running, events := entitlementsPublisher(db)

	stopped := func() weak.Pointer[gorm.Config] {
		otherDB := openEntitlementsDB(t)
		other, _ := entitlementsPublisher(otherDB)
		other.StopEntitlementEvents()
		return weak.Make(otherDB.Config)
	}()
	require.Eventually(t, func() bool {
		runtime.GC()
		entitlementNotifiersMu.Lock()
		defer entitlementNotifiersMu.Unlock()
		_, kept := entitlementNotifiers[stopped]
		return !kept
	}, 10*time.Second, 10*time.Millisecond, "the stopped Studio's database handle and notifier are released")

	require.NoError(t, db.Create(&models.Group{Name: "Engineering"}).Error)
	running.FlushEntitlementEvents()
	assert.Equal(t, int32(1), events.Load())
}

// Two Services on one database handle: when the first stops, the second still
// publishes each change, once.
func TestEntitlementEvents_FirstServiceOnTheHandleStops(t *testing.T) {
	db := openEntitlementsDB(t)
	first, firstEvents := entitlementsPublisher(db)
	second, events := entitlementsPublisher(db)
	first.StopEntitlementEvents()
	runtime.GC()

	require.NoError(t, db.Create(&models.Group{Name: "Engineering"}).Error)
	second.FlushEntitlementEvents()
	assert.Equal(t, int32(1), events.Load())
	assert.Zero(t, firstEvents.Load())
}
