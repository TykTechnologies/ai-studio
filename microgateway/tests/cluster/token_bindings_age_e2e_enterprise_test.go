//go:build enterprise

package cluster

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// An edge cut off from its control plane accepts a client's tokens for
// EDGE_CREDENTIAL_SYNC_MAX_AGE, on demand and with full credential sync, then
// answers a retryable 503, and accepts them again once it is back. While it
// is connected, heartbeats keep the binding table fresh (TAS-84 znqr.430).
func TestE2E_TokenBindingTableAge(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	requireSyncHandler(t)
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		t.Cleanup(services.ForgetAgents)
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)
		studio.bind(t, "app")
		token := idp.token(t, "app")

		const maxAge = 3 * time.Second
		fwd := newForwarder(t, a.addr)
		edges := []*agentEdge{
			startAgentEdge(t, "edge-1", fwd, false, maxAge, 300*time.Millisecond),
			startAgentEdge(t, "edge-2", fwd, true, maxAge, 300*time.Millisecond),
		}
		check := func(e *agentEdge) *string { return e.token(token) }
		within(t, time.Now(), sdb.name+": connected", nil, check, edges...)
		for end := time.Now().Add(maxAge + time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			for _, e := range edges {
				require.Nil(t, check(e), "edge %s: heartbeats confirm the table", e.id)
			}
		}

		fwd.fail()
		cut := time.Now()
		for _, e := range edges {
			require.Nil(t, check(e), "edge %s: just cut off", e.id)
		}
		for _, e := range edges {
			var last *string
			require.True(t, assertEventually(func() bool { last = check(e); return last != nil }, time.Until(cut.Add(maxAge+2*time.Second))),
				"edge %s accepts the token past the limit", e.id)
			require.True(t, strings.Contains(*last, coresvc.ErrCredentialCheckUnavailable.Error()), *last)
		}
		t.Logf("%s: cut off, the token is refused after %s (limit %s)", sdb.name, time.Since(cut).Round(time.Millisecond), maxAge)
		fwd.setUp()
		within(t, time.Now(), sdb.name+": back", nil, check, edges...)
	})
}
