package grpc

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
)

// TAS-84 znqr.25: what takes a user's access away reaches the edges as a
// token user link delta within the push, well inside the 30 s revocation
// bound: a model leaving one of the user's catalogues, the user leaving
// the group, and an admin demoted (an admin is unrestricted). A change made in a transaction that commits after the first
// push is pushed again (entitlementsRecheck). Without group filtering
// (Community Edition) every user is unrestricted, so nothing changes.
func TestEntitlementChangesReachEdgesAsLinkDeltas(t *testing.T) {
	if !group_access.IsFilteringEnabled() {
		t.Skip("group filtering is an Enterprise feature; in CE every user is unrestricted")
	}
	db := setupTestDB(t)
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
				require.Len(t, m[i].UserLinks, 1)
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
	require.NoError(t, eventbridge.PublishLocal(server.eventBus, "hub", services.TopicEntitlementsChanged, nil))
	time.Sleep(tokenBindingsDebounce + 500*time.Millisecond)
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
					return m[i].UserLinks[0].GetEntitlements().GetUnrestricted() == want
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
