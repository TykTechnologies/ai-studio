package grpc

import (
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// TAS-84 znqr.25: what takes a user's access away reaches the edges as a
// token user link delta within the push, well inside the 30 s revocation
// bound: a model leaving one of the user's catalogues, the user leaving
// the group, and an admin demoted (an admin is unrestricted). A change made in a transaction that commits after the first
// push is pushed again (entitlementsRechecks). Without group filtering
// (Community Edition) every user is unrestricted, so nothing changes.
func TestEntitlementChangesReachEdgesAsLinkDeltas(t *testing.T) {
	if !group_access.IsFilteringEnabled() {
		t.Skip("group filtering is an Enterprise feature; in CE every user is unrestricted")
	}
	db := setupTestDB(t)
	// reads counts the hub's reads of the users' links (one per push after
	// a change), registered before the server's goroutines use db.
	var reads atomic.Int32
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count_link_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_external_identities" {
			reads.Add(1)
		}
	}))
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	server.pushReadyGrace = 0
	require.NoError(t, db.Create(&models.EdgeInstance{EdgeID: "edge-1", Namespace: "default", Status: models.EdgeStatusRegistered}).Error)
	issuer := bindingIssuer(t, db)
	svc := services.NewService(db)
	svc.SetEventBus(server.eventBus)

	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	fast := &models.LLM{Name: "Fast", Vendor: models.OPENAI}
	big := &models.LLM{Name: "Big", Vendor: models.OPENAI}
	require.NoError(t, db.Create(fast).Error)
	require.NoError(t, db.Create(big).Error)
	cat := &models.Catalogue{Name: "Models", LLMs: []models.LLM{*fast, *big}}
	require.NoError(t, db.Create(cat).Error)
	group := &models.Group{Name: "Engineering", Users: []models.User{*alice}, Catalogues: []models.Catalogue{*cat}}
	require.NoError(t, db.Create(group).Error)

	stream, stop := connect(t, server, "edge-1", "default")
	defer stop()
	require.Eventually(t, func() bool { return len(tokenBindingMessages(stream)) >= 1 }, 5*time.Second, 10*time.Millisecond)
	// llms is alice's entitled LLMs in the last links sent, and whether
	// links were sent after the first n messages.
	llms := func(n int) ([]uint32, bool) {
		m := tokenBindingMessages(stream)
		for i := len(m) - 1; i >= n; i-- {
			if m[i].UserLinksSet {
				if len(m[i].UserLinks) != 1 {
					return nil, false // not alice's link alone: keep waiting
				}
				return m[i].UserLinks[0].GetEntitlements().GetLlmIds(), true
			}
		}
		return nil, false
	}
	first, ok := llms(0)
	require.True(t, ok)
	assert.ElementsMatch(t, []uint32{uint32(fast.ID), uint32(big.ID)}, first)

	// within waits for a delta, after the first n messages, carrying want.
	within := func(what string, d time.Duration, n int, want []uint32) {
		t.Helper()
		var got []uint32
		require.Eventually(t, func() bool {
			var ok bool
			got, ok = llms(n)
			return ok && sameIDs(want, got)
		}, d, 20*time.Millisecond, "%s reaches the edge: %v", what, got)
		m := tokenBindingMessages(stream)
		assert.False(t, m[len(m)-1].Full, "%s is a delta", what)
	}

	start := time.Now()
	n := len(tokenBindingMessages(stream))
	require.NoError(t, svc.RemoveLLMFromCatalogue(big.ID, cat.ID))
	within("a model leaving the catalogue", 5*time.Second, n, []uint32{uint32(fast.ID)})
	t.Logf("catalogue change on the edge after %s", time.Since(start).Round(time.Millisecond))

	// A change the first push cannot see yet (a transaction that commits
	// after it reads; here a raw write, which no callback sees) is pushed
	// by the second read entitlementsRecheck later.
	n = len(tokenBindingMessages(stream))
	before := reads.Load()
	require.NoError(t, eventbridge.PublishLocal(server.eventBus, "hub", services.TopicEntitlementsChanged, nil))
	require.Eventually(t, func() bool { return reads.Load() > before }, 5*time.Second, 10*time.Millisecond, "the first push read the links")
	<-server.pushTokenBindings() // and its sends ended
	assert.Len(t, tokenBindingMessages(stream), n, "the first push found nothing changed")
	require.NoError(t, db.Exec("INSERT INTO catalogue_llms (catalogue_id, llm_id) VALUES (?, ?)", cat.ID, big.ID).Error)
	within("a change committed after the first push", entitlementsRecheck+3*time.Second, n, []uint32{uint32(fast.ID), uint32(big.ID)})

	start = time.Now()
	n = len(tokenBindingMessages(stream))
	require.NoError(t, svc.RemoveUserFromGroup(alice.ID, group.ID))
	within("the user leaving the group", 5*time.Second, n, nil)
	t.Logf("membership change on the edge after %s", time.Since(start).Round(time.Millisecond))

	// An admin is unrestricted: made one and demoted again by a targeted
	// write of the flag, as Enterprise RBAC does when a role binding
	// changes (no user event), each reaches the edge within the push.
	unrestricted := func(what string, n int, want bool) {
		t.Helper()
		require.Eventually(t, func() bool {
			m := tokenBindingMessages(stream)
			for i := len(m) - 1; i >= n; i-- {
				if m[i].UserLinksSet {
					return len(m[i].UserLinks) == 1 && m[i].UserLinks[0].GetEntitlements().GetUnrestricted() == want
				}
			}
			return false
		}, 5*time.Second, 20*time.Millisecond, "%s reaches the edge", what)
	}
	n = len(tokenBindingMessages(stream))
	require.NoError(t, db.Model(&models.User{}).Where("id = ?", alice.ID).Update("is_admin", true).Error)
	unrestricted("the user made an admin", n, true)
	start = time.Now()
	n = len(tokenBindingMessages(stream))
	require.NoError(t, db.Model(&models.User{}).Where("id = ?", alice.ID).Update("is_admin", false).Error)
	unrestricted("the admin demoted", n, false)
	t.Logf("demotion on the edge after %s", time.Since(start).Round(time.Millisecond))
}

// sameIDs reports whether a and b hold the same ids, in any order.
func sameIDs(a, b []uint32) bool {
	if len(a) != len(b) {
		return false
	}
	seen := map[uint32]int{}
	for _, id := range a {
		seen[id]++
	}
	for _, id := range b {
		if seen[id]--; seen[id] < 0 {
			return false
		}
	}
	return true
}

// A burst of TopicEntitlementsChanged leaves one recheck pending, timed from
// the last event, and Stop cancels it.
func TestEntitlementsRecheckCoalesced(t *testing.T) {
	s := &ControlServer{stopping: make(chan struct{})}
	s.entitlementsChanged()
	first := s.entitlementsRecheckTimer
	require.NotNil(t, first)
	s.entitlementsChanged()
	s.entitlementsChanged()
	assert.NotSame(t, first, s.entitlementsRecheckTimer, "timed from the last event")
	assert.False(t, first.Stop(), "the earlier recheck was cancelled")

	s.stopTokenBindingsPush()
	assert.Nil(t, s.entitlementsRecheckTimer, "Stop cancels the recheck")
	close(s.stopping)
	s.entitlementsChanged()
	assert.Nil(t, s.entitlementsRecheckTimer, "none after Stop")
}

// The users' links and entitlements do not depend on the namespace: they
// are read once for every namespace's table, and again after a change.
func TestUserLinkSourcesReadOncePerChange(t *testing.T) {
	db := setupTestDB(t)
	// Registered before the server's goroutines use db. Scan runs the row
	// callbacks.
	var reads atomic.Int32
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count_identity_reads", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_external_identities" {
			reads.Add(1)
		}
	}))
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	_, err := server.readTokenState("default")
	require.NoError(t, err)
	_, err = server.readTokenState("eu")
	require.NoError(t, err)
	assert.Equal(t, int32(1), reads.Load(), "one read for both namespaces")

	server.tokenBindingTables.invalidate()
	_, err = server.readTokenState("eu")
	require.NoError(t, err)
	assert.Equal(t, int32(2), reads.Load(), "read again after a change")
}

// The tables are read again at each of entitlementsRechecks after the last
// event of a burst (a transaction may commit after the first ones), and a
// new event starts them over.
func TestEntitlementsRechecksRunInTurn(t *testing.T) {
	prev := entitlementsRechecks
	entitlementsRechecks = []time.Duration{40 * time.Millisecond, 80 * time.Millisecond, 120 * time.Millisecond}
	t.Cleanup(func() { entitlementsRechecks = prev })
	s := &ControlServer{stopping: make(chan struct{})}
	t.Cleanup(s.stopTokenBindingsPush)
	reads := func() uint64 {
		s.tokenBindingTables.mu.Lock()
		defer s.tokenBindingTables.mu.Unlock()
		return s.tokenBindingTables.usersGen
	}
	tables := func() uint64 {
		s.tokenBindingTables.mu.Lock()
		defer s.tokenBindingTables.mu.Unlock()
		return s.tokenBindingTables.gen
	}
	s.entitlementsChanged()
	assert.EqualValues(t, 1, reads(), "pushed at once")
	require.Eventually(t, func() bool { return reads() == 4 }, 2*time.Second, 5*time.Millisecond, "and at each recheck")
	time.Sleep(200 * time.Millisecond)
	assert.EqualValues(t, 4, reads(), "then no more")
	assert.Zero(t, tables(), "only the token user links are read again, never the tables")
	s.tokenBindingsPushMu.Lock()
	assert.Nil(t, s.entitlementsRecheckTimer)
	s.tokenBindingsPushMu.Unlock()
}

// A burst of entitlement events reads the users' links and entitlements
// again once, however many edges read at the same time, and no namespace's
// table: the tables do not depend on entitlements.
func TestEntitlementBurstReadsUsersOnly(t *testing.T) {
	prev := entitlementsRechecks
	entitlementsRechecks = []time.Duration{time.Hour}
	t.Cleanup(func() { entitlementsRechecks = prev })
	db := setupTestDB(t)
	var users, tables atomic.Int32
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count_rebuilds", func(tx *gorm.DB) {
		switch tx.Statement.Table {
		case "user_external_identities":
			users.Add(1)
		case "app_token_bindings":
			tables.Add(1)
		}
	}))
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	read := func() {
		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func(ns string) {
				defer wg.Done()
				_, err := server.readTokenState(ns)
				assert.NoError(t, err)
			}([]string{"default", "eu"}[i%2])
		}
		wg.Wait()
	}
	read()
	u0, t0 := users.Load(), tables.Load()
	require.Positive(t, u0)
	require.Positive(t, t0)

	for i := 0; i < 20; i++ {
		server.entitlementsChanged()
	}
	read()
	assert.Equal(t, u0+1, users.Load(), "one read of the users for the burst and every reader")
	assert.Equal(t, t0, tables.Load(), "no table read again")

	// What each recheck does.
	server.userLinksChanged()
	read()
	assert.Equal(t, u0+2, users.Load(), "one read per recheck")
	assert.Equal(t, t0, tables.Load(), "no table read again")

	server.tokenBindingsChanged()
	read()
	assert.Greater(t, tables.Load(), t0, "a binding change reads the tables")
}

// The links' entitlements are narrowed to the resources a namespace
// serves, so a resource created, moved to another namespace or deleted
// reaches the links at its event, not at the cache's max age; the tables
// are not read again.
func TestResourceChangesRereadTheLinks(t *testing.T) {
	db := setupTestDB(t)
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	issuer := bindingIssuer(t, db)
	alice := linkUser(t, db, issuer, "alice@example.test", "00u-alice")
	publish := func(topic string) {
		t.Helper()
		ev, err := eventbridge.NewEvent(topic, "control", eventbridge.DirLocal, map[string]any{})
		require.NoError(t, err)
		server.eventBus.Publish(ev)
	}

	t.Run("every resource's events drop the links, and only them", func(t *testing.T) {
		// Spelled out, not userLinksTopics: a topic left out of the list
		// fails here.
		for _, topic := range []string{
			"system.group.created", "system.group.updated", "system.group.deleted",
			"system.llm.created", "system.llm.updated", "system.llm.deleted",
			"system.tool.created", "system.tool.updated", "system.tool.deleted",
			"system.datasource.created", "system.datasource.updated", "system.datasource.deleted",
			"system.model_router.created", "system.model_router.updated", "system.model_router.deleted",
			"system.semantic_router.created", "system.semantic_router.updated", "system.semantic_router.deleted",
		} {
			_, err := server.readTokenState("x")
			require.NoError(t, err)
			publish(topic)
			require.Eventually(t, func() bool {
				c := &server.tokenBindingTables
				c.mu.Lock()
				defer c.mu.Unlock()
				_, links := c.links["x"]
				_, table := c.tables["x"]
				return !links && table
			}, 5*time.Second, 10*time.Millisecond, "%s drops the links and keeps the table", topic)
		}
	})

	t.Run("a resource moved away or deleted", func(t *testing.T) {
		if !group_access.IsFilteringEnabled() {
			t.Skip("group filtering is an Enterprise feature; in CE every user is unrestricted")
		}
		llm := &models.LLM{Name: "InX", Vendor: models.OPENAI, Namespace: "x"}
		require.NoError(t, db.Create(llm).Error)
		cat := &models.Catalogue{Name: "All", LLMs: []models.LLM{*llm}}
		require.NoError(t, db.Create(cat).Error)
		require.NoError(t, db.Create(&models.Group{Name: "Eng", Users: []models.User{*alice}, Catalogues: []models.Catalogue{*cat}}).Error)
		server.userLinksChanged()
		llms := func() []uint32 {
			t.Helper()
			e, err := server.readTokenState("x")
			require.NoError(t, err)
			require.Len(t, e.links, 1)
			return e.links[0].GetEntitlements().GetLlmIds()
		}
		require.Equal(t, []uint32{uint32(llm.ID)}, llms())

		require.NoError(t, db.Model(llm).Update("namespace", "y").Error)
		assert.Equal(t, []uint32{uint32(llm.ID)}, llms(), "no event yet: the cached links")
		publish(topicLLMUpdated)
		require.Eventually(t, func() bool { return len(llms()) == 0 }, 5*time.Second, 10*time.Millisecond, "moved away: not sent to x")

		require.NoError(t, db.Model(llm).Update("namespace", "x").Error)
		publish(topicLLMUpdated)
		require.Eventually(t, func() bool { return len(llms()) == 1 }, 5*time.Second, 10*time.Millisecond, "moved back")
		require.NoError(t, db.Delete(llm).Error)
		publish(topicLLMDeleted)
		require.Eventually(t, func() bool { return len(llms()) == 0 }, 5*time.Second, 10*time.Millisecond, "deleted")
	})
}

// A reader that found the cache empty and reaches the singleflight only
// after another reader's flight for the same key has ended must use what
// that flight cached, not read again (midsommar-clean-936b): one read per
// change however readers interleave. The hook parks the first reader
// between its cache check and the flight while a second reader runs the
// flight to the end.
func TestTokenStateFlightsReadOncePerChange(t *testing.T) {
	db := setupTestDB(t)
	var users, links atomic.Int32
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:count_users_flight", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_external_identities" {
			users.Add(1)
		}
	}))
	require.NoError(t, db.Callback().Query().After("gorm:query").Register("test:count_links_flight", func(tx *gorm.DB) {
		if strings.Contains(tx.Statement.SQL.String(), "managed_by_project") {
			links.Add(1)
		}
	}))
	server := tokenAuthServer(t, db)
	t.Cleanup(server.Stop)
	linkUser(t, db, bindingIssuer(t, db), "alice@example.test", "00u-alice")

	// park makes the first flight whose key starts with prefix wait,
	// after its cache check, until release is closed.
	park := func(prefix string) (parked, release chan struct{}) {
		parked, release = make(chan struct{}), make(chan struct{})
		var once sync.Once
		server.tokenBindingTables.beforeFlight = func(key string) {
			if !strings.HasPrefix(key, prefix) {
				return
			}
			first := false
			once.Do(func() { first = true })
			if first {
				close(parked)
				<-release
			}
		}
		return parked, release
	}
	// race reads ns as A, parked at prefix, while B reads other to the end.
	race := func(t *testing.T, prefix, ns, other string) {
		t.Helper()
		parked, release := park(prefix)
		t.Cleanup(func() { server.tokenBindingTables.beforeFlight = nil })
		done := make(chan error, 1)
		go func() {
			_, err := server.readTokenState(ns)
			done <- err
		}()
		<-parked
		_, err := server.readTokenState(other)
		require.NoError(t, err)
		close(release)
		require.NoError(t, <-done)
	}
	for _, ns := range []string{"default", "eu"} {
		_, err := server.readTokenState(ns)
		require.NoError(t, err)
	}

	t.Run("the users, read by two namespaces' readers", func(t *testing.T) {
		server.tokenBindingTables.invalidateUsers()
		before := users.Load()
		race(t, "users/", "default", "eu")
		assert.Equal(t, before+1, users.Load(), "one read of the users for the change")
	})

	t.Run("a namespace's links, read by two of its readers", func(t *testing.T) {
		server.tokenBindingTables.invalidateUsers()
		before := links.Load()
		race(t, "links/", "eu", "eu")
		assert.Equal(t, before+1, links.Load(), "one read of the namespace's links for the change")
	})
}
