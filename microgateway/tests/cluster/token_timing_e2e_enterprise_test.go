//go:build enterprise

package cluster

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	tas "github.com/TykTechnologies/midsommar/v2/services/tokenauth"
)

// TAS-51 [12/14]: the timings of criterion 6 the per-event tests above do
// not take, on two real edges validating real JWTs, with the change made
// through the other replica on Postgres: an issuer disabled through the
// token auth service (the issuer API) is refused on both edges within the
// revocation bound, and served again as fast once re-enabled; a client
// provisioned through one edge reaches the other edge's binding table
// within the push, and an approval made through the other replica is
// served by both edges as fast.

// acceptsWithin waits until every edge accepts the token, d from start.
func acceptsWithin(t *testing.T, start time.Time, d time.Duration, token, what string, edges ...*tokenEdge) {
	t.Helper()
	for _, e := range edges {
		require.Eventually(t, func() bool { return e.accepts(token) }, time.Until(start.Add(d)), 20*time.Millisecond, "%s: edge %s still refuses the token", what, e.id)
	}
	t.Logf("%s: accepted on %d edge(s) %s after the change", what, len(edges), time.Since(start).Round(time.Millisecond))
}

func TestE2E_TokenIssuerDisable(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		studio := newRevocationStudio(t, a.db, idp)
		studio.bind(t, "issuer-client")
		issuers := tas.NewService(tas.DepsFor(studioWriter(writer)))
		require.NotNil(t, issuers, "the Enterprise token auth service is registered")

		fwd := newForwarder(t, a.addr)
		one := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		two := startTokenEdge(t, "edge-2", filepath.Join(t.TempDir(), "edge-2.db"), fwd)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		token := idp.token(t, "issuer-client")
		acceptsWithin(t, time.Now(), 5*time.Second, token, sdb.name+": before any change", one, two)

		setEnabled := func(on bool) {
			iss, err := issuers.GetIssuer(studio.issuer.ID)
			require.NoError(t, err)
			iss.Enabled = on
			require.NoError(t, issuers.UpdateIssuer(iss, studio.admin.ID))
		}
		start := time.Now()
		setEnabled(false)
		refusesWithin(t, start, 2*time.Second, token, sdb.name+": issuer disabled through "+writer.id, one, two)

		start = time.Now()
		setEnabled(true)
		acceptsWithin(t, start, 2*time.Second, token, sdb.name+": issuer re-enabled through "+writer.id, one, two)

		// An issuer an App is bound to cannot be deleted (409 in the API):
		// its clients are revoked by removing their bindings first, which
		// TestE2E_TokenRevocation times.
		var inUse *tas.InUseError
		require.ErrorAs(t, issuers.DeleteIssuer(studio.issuer.ID, studio.admin.ID), &inUse)
		assert.True(t, one.accepts(token), "a refused delete changes nothing")
	})
}

func TestE2E_TokenProvisioningTwoEdges(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		writer := a
		if sdb.postgres {
			writer = startReplica(t, sdb, "node-b")
			relayed(t, a)
			relayed(t, writer)
		}
		studio := newRevocationStudio(t, a.db, idp)

		svc := coresvc.NewService(a.db)
		svc.SetEventBus(a.server.GetEventBus())
		provisioner := tas.NewService(tas.DepsFor(svc))
		require.NotNil(t, provisioner)
		a.server.SetTokenClientProvisioner(provisioner)
		system := &models.User{Email: "token-clients@example.test", Name: "Token clients"}
		require.NoError(t, a.db.Create(system).Error)
		llm := &models.LLM{Name: "timing-llm", Vendor: models.OPENAI, PrivacyScore: 50, Active: true}
		require.NoError(t, a.db.Create(llm).Error)
		template, err := svc.CreateApp("Support", "", studio.admin.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
		require.NoError(t, err)
		require.NoError(t, a.db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "support", TemplateAppID: template.ID}).Error)
		gated := true
		require.NoError(t, a.db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "admin", TemplateAppID: template.ID, RequireApproval: &gated}).Error)
		st := models.DefaultTokenAuthSettings()
		st.AutoProvisionEnabled, st.SystemUserID, st.ProvisionTimeoutSeconds = true, &system.ID, 5
		require.NoError(t, models.SaveTokenAuthSettings(a.db, &st))

		fwd := newForwarder(t, a.addr)
		one := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		two := startTokenEdge(t, "edge-2", filepath.Join(t.TempDir(), "edge-2.db"), fwd)
		one.auth.SetTokenClientResolver(one.client)
		two.auth.SetTokenClientResolver(two.client)
		waitOwner(t, a.db, "edge-1", "node-a")
		waitOwner(t, a.db, "edge-2", "node-a")
		inTable := func(e *tokenEdge, client string, appID uint) bool {
			var row database.TokenBinding
			err := e.db.Where("issuer_id = ? AND tenant_id = ? AND client_id = ?", studio.issuer.ID, "t", client).First(&row).Error
			return err == nil && uint(row.AppID) == appID
		}

		// No approval: served by the edge it first reached, and in both
		// edges' tables within the push.
		start := time.Now()
		auth, err := one.auth.Authenticate(context.Background(), idp.tokenWith(t, "fresh-client", "support"), services.EndpointTokenAuthSetting{})
		require.NoError(t, err, "served on its first request")
		t.Logf("%s: first request of a new client served in %s", sdb.name, time.Since(start).Round(time.Millisecond))
		for _, e := range []*tokenEdge{one, two} {
			require.Eventually(t, func() bool { return inTable(e, "fresh-client", auth.AppID) }, 3*time.Second, 20*time.Millisecond, "edge %s", e.id)
		}
		t.Logf("%s: provisioned binding in both edges' tables %s after the first request", sdb.name, time.Since(start).Round(time.Millisecond))
		assert.True(t, two.accepts(idp.tokenWith(t, "fresh-client", "support")), "the other edge serves it from its table")

		// Approval: pending on both edges; approved through the other
		// replica; served by both within the push.
		gatedToken := idp.tokenWith(t, "gated-client", "admin")
		_, err = one.auth.Authenticate(context.Background(), gatedToken, services.EndpointTokenAuthSetting{})
		require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
		_, err = two.auth.Authenticate(context.Background(), gatedToken, services.EndpointTokenAuthSetting{})
		require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err), "the other edge asks the hub and holds the answer")
		var b models.AppTokenBinding
		require.NoError(t, a.db.Where("client_id = ?", "gated-client").First(&b).Error)
		start = time.Now()
		_, err = studioWriter(writer).ApproveTokenBinding(b.AppID, studio.admin.ID)
		require.NoError(t, err)
		acceptsWithin(t, start, 3*time.Second, gatedToken, sdb.name+": approved through "+writer.id, one, two)
	})
}
