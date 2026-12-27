//go:build enterprise

package cluster

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
)

// An installation without agents serves a person's Entra ID token that has no
// agent claims (TAS-120): the control plane's first message tells a real edge
// that there are none, and a restarted edge still knows it while the control
// plane is away. Until then such a token gets a 503.
func TestE2E_PersonTokenWithoutAgents(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	requireSyncHandler(t)
	for name, namespace := range map[string]string{"default namespace": "", "named namespace": "team-a"} {
		t.Run(name, func(t *testing.T) {
			forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
				coresvc.SetEdgeCredentialHasher(encryptionKey)
				t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
				idp := newRevocationIDP(t)
				project := &models.Project{Name: "fleet", BudgetCode: "BC-fleet", Status: models.ProjectStatusActive}
				a := startReplica(t, sdb, "node-a")
				a.server.SetProjects(personalAccess{project})
				studio := newRevocationStudio(t, a.db, idp)
				studio.issuer.Adapter = tokenauth.AdapterEntra
				require.NoError(t, a.db.Save(studio.issuer).Error)
				require.NoError(t, a.db.Create(project).Error)
				studio.person(t, project, "alice", 31)
				token := idp.sign(t, "coding-tool", "pairwise-alice", map[string]any{"oid": "alice", "scp": "access"})

				opts := syncEdgeOptions{lastKnownGood: true, tokens: true, namespace: namespace}
				if namespace != "" {
					var err error
					opts.clientToken, _, err = models.NewEdgeToken(a.db, namespace, "edge-1", studio.admin.ID)
					require.NoError(t, err)
				}
				fwd := newForwarder(t, a.addr)
				path := filepath.Join(t.TempDir(), "edge.db")
				served := func(e *syncEdge, when string) {
					t.Helper()
					require.False(t, services.InstalledAgents().Untold(), "%s: the edge knows that there are no agents", when)
					// The credential list may still be on its way.
					require.Eventually(t, func() bool {
						_, err := e.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
						return err == nil
					}, 20*time.Second, 25*time.Millisecond, when)
				}
				first := runSyncEdge(t, path, "edge-1", opts, fwd)
				served(first, "started")
				first.close()

				fwd.fail()
				second := runSyncEdge(t, path, "edge-1", opts, fwd)
				require.False(t, second.client.ControlLink().Connected)
				served(second, "restarted without the control plane")
			})
		})
	}
}
