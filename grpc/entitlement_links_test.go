package grpc

import (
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
		return s.tokenBindingTables.gen
	}
	s.entitlementsChanged()
	assert.EqualValues(t, 1, reads(), "pushed at once")
	require.Eventually(t, func() bool { return reads() == 4 }, 2*time.Second, 5*time.Millisecond, "and at each recheck")
	time.Sleep(200 * time.Millisecond)
	assert.EqualValues(t, 4, reads(), "then no more")
	s.tokenBindingsPushMu.Lock()
	assert.Nil(t, s.entitlementsRecheckTimer)
	s.tokenBindingsPushMu.Unlock()
}
