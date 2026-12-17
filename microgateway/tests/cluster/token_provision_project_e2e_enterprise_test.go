//go:build enterprise

package cluster

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	tas "github.com/TykTechnologies/midsommar/v2/services/tokenauth"

	// Agent members, for mappings that name a project.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/projects"
)

// Auto-provisioning into a project (TAS-51, znqr.15) end to end: a client
// matching a mapping that names a project becomes a pending agent member
// and a real edge refuses its tokens (pending_approval) until an approver
// accepts it; then it is served. A rejected one stays refused.
func TestE2E_TokenAutoProvisioningIntoAProject(t *testing.T) {
	t.Setenv(netguard.EnvAllowInternal, "true") // the IdP is on 127.0.0.1
	require.True(t, tokenauth.Available(), "the enterprise token validator is registered")
	forEachStudioDB(t, func(t *testing.T, sdb studioDB) {
		coresvc.SetEdgeCredentialHasher(encryptionKey)
		t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
		idp := newRevocationIDP(t)
		a := startReplica(t, sdb, "node-a")
		studio := newRevocationStudio(t, a.db, idp)

		svc := coresvc.NewService(a.db)
		svc.SetEventBus(a.server.GetEventBus())
		provisioner := tas.NewService(tas.DepsFor(svc))
		require.NotNil(t, provisioner)
		a.server.SetTokenClientProvisioner(provisioner)

		system := &models.User{Email: "token-clients@example.test", Name: "Token clients"}
		require.NoError(t, a.db.Create(system).Error)
		llm := &models.LLM{Name: "e2e-llm", Vendor: models.OPENAI, PrivacyScore: 50, Active: true}
		require.NoError(t, a.db.Create(llm).Error)
		template, err := svc.CreateApp("Fleet template", "", studio.admin.ID, nil, []uint{llm.ID}, nil, nil, nil, nil)
		require.NoError(t, err)
		budget, alloc := 100.0, 10.0
		p := &models.Project{Name: "fleet", BudgetCode: "BC-fleet", Status: models.ProjectStatusActive,
			MonthlyBudget: &budget, DefaultMemberAllocation: &alloc}
		require.NoError(t, a.db.Create(p).Error)
		require.NoError(t, a.db.Create(&models.ProjectAsset{ProjectID: p.ID, AssetType: models.ProjectAssetLLM, AssetID: fmt.Sprint(llm.ID)}).Error)
		// The mapping requires no approval: a project mapping waits anyway.
		require.NoError(t, a.db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "fleet", TemplateAppID: template.ID, ProjectID: &p.ID}).Error)
		st := models.DefaultTokenAuthSettings()
		st.AutoProvisionEnabled, st.SystemUserID, st.ProvisionTimeoutSeconds = true, &system.ID, 5
		require.NoError(t, models.SaveTokenAuthSettings(a.db, &st))

		fwd := newForwarder(t, a.addr)
		edge := startTokenEdge(t, "edge-1", filepath.Join(t.TempDir(), "edge-1.db"), fwd)
		edge.auth.SetTokenClientResolver(edge.client)
		waitOwner(t, a.db, "edge-1", "node-a")
		authenticate := func(token string) (*services.TokenAuthentication, error) {
			return edge.auth.Authenticate(context.Background(), token, services.EndpointTokenAuthSetting{})
		}
		memberStatus := func(appID uint) string {
			var m models.ProjectMember
			require.NoError(t, a.db.Where("project_id = ? AND app_id = ?", p.ID, appID).First(&m).Error)
			return m.Status
		}

		// Pending: refused, on every token, until approved; then served.
		_, err = authenticate(idp.tokenWith(t, "fleet-bot", "fleet"))
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
		var b models.AppTokenBinding
		require.NoError(t, a.db.Where("client_id = ?", "fleet-bot").First(&b).Error)
		assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus)
		assert.Equal(t, models.ProjectMemberPending, memberStatus(b.AppID))
		_, err = authenticate(idp.tokenWith(t, "fleet-bot", "fleet"))
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err), "still refused on the next token")

		start := time.Now()
		_, err = svc.ApproveTokenBinding(b.AppID, studio.admin.ID)
		require.NoError(t, err)
		assert.Equal(t, models.ProjectMemberActive, memberStatus(b.AppID))
		require.Eventually(t, func() bool {
			auth, err := authenticate(idp.tokenWith(t, "fleet-bot", "fleet"))
			return err == nil && auth.AppID == b.AppID
		}, 5*time.Second, 20*time.Millisecond, "served after approval")
		t.Logf("approved agent member served %s after the approval", time.Since(start).Round(time.Millisecond))

		// Rejected: the App is revoked, the binding kept rejected, and the
		// client stays refused with no new App.
		_, err = authenticate(idp.tokenWith(t, "rogue-bot", "fleet"))
		require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
		b = models.AppTokenBinding{}
		require.NoError(t, a.db.Where("client_id = ?", "rogue-bot").First(&b).Error)
		require.NoError(t, svc.RejectTokenBinding(b.AppID, studio.admin.ID))
		var apps int64
		require.NoError(t, a.db.Model(&models.App{}).Count(&apps).Error)
		for i := 0; i < 2; i++ {
			_, err = authenticate(idp.tokenWith(t, "rogue-bot", "fleet"))
			assert.Error(t, err, "a rejected agent stays refused")
		}
		var after int64
		require.NoError(t, a.db.Model(&models.App{}).Count(&after).Error)
		assert.Equal(t, apps, after, "no new App for a rejected client")
	})
}
