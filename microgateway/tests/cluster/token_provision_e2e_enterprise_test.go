//go:build enterprise

package cluster

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	tas "github.com/TykTechnologies/midsommar/v2/services/tokenauth"

	// Studio's token auth service (auto-provisioning) and the Enterprise
	// services the App service needs.
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/budget"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/group_access"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/licensing"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/marketplace_management"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/sso"
	_ "github.com/TykTechnologies/ai-studio-enterprise/v2/features/tokenauth/studio"
)

// tokenWith is a valid RS256 token for client of tenant t carrying
// permissions.
func (p *revocationIDP) tokenWith(t *testing.T, client string, permissions ...string) string {
	t.Helper()
	b64 := base64.RawURLEncoding.EncodeToString
	h, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": "k1"})
	c, _ := json.Marshal(map[string]any{"iss": revocationIssuer, "aud": "api://gw", "tid": "t", "azp": client, "sub": "svc",
		"permissions": permissions, "exp": time.Now().Add(time.Hour).Unix(), "iat": time.Now().Unix()})
	input := b64(h) + "." + b64(c)
	d := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, d[:])
	require.NoError(t, err)
	return "Bearer " + input + "." + b64(sig)
}

// Auto-provisioning (TAS-51) end to end, with a real edge validating real
// JWTs: a new client with an ungated permission is served on its first
// request; one with a gated permission is refused (pending_approval) until
// an approver accepts its App, then served within the binding push; a
// rejected one's App is deleted.
func TestE2E_TokenAutoProvisioning(t *testing.T) {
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

		// The admin receives notifications.
		require.NoError(t, a.db.Model(studio.admin).Update("notifications_enabled", true).Error)
		system := &models.User{Email: "token-clients@example.test", Name: "Token clients"}
		require.NoError(t, a.db.Create(system).Error)
		llm := &models.LLM{Name: "e2e-llm", Vendor: models.OPENAI, PrivacyScore: 50, Active: true}
		require.NoError(t, a.db.Create(llm).Error)
		budget := 25.0
		template, err := svc.CreateApp("Support", "", studio.admin.ID, nil, []uint{llm.ID}, nil, &budget, nil, nil)
		require.NoError(t, err)
		require.NoError(t, a.db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "support", TemplateAppID: template.ID}).Error)
		gated := true
		require.NoError(t, a.db.Create(&models.TokenAuthTemplateMapping{PermissionTag: "admin", TemplateAppID: template.ID, RequireApproval: &gated}).Error)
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

		// No approval: served on the first request, as the provisioned App.
		auth, err := authenticate(idp.tokenWith(t, "new-client", "support"))
		require.NoError(t, err, "a new client with an ungated permission is served at once")
		var app models.App
		require.NoError(t, a.db.Preload("LLMs").First(&app, auth.AppID).Error)
		assert.Equal(t, system.ID, app.UserID)
		assert.True(t, app.IsActive)
		require.Len(t, app.LLMs, 1)
		assert.Equal(t, llm.ID, app.LLMs[0].ID)
		var held database.App
		require.NoError(t, edge.db.First(&held, auth.AppID).Error, "the edge holds the App")
		require.Eventually(t, func() bool {
			var row database.TokenBinding
			err := edge.db.Where("issuer_id = ? AND tenant_id = ? AND client_id = ?", studio.issuer.ID, "t", "new-client").First(&row).Error
			return err == nil && uint(row.AppID) == auth.AppID
		}, 3*time.Second, 20*time.Millisecond, "the binding reaches the edge's table")

		// Approval required: refused until approved, then served.
		_, err = authenticate(idp.tokenWith(t, "gated-client", "admin"))
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
		var b models.AppTokenBinding
		require.NoError(t, a.db.Where("client_id = ?", "gated-client").First(&b).Error)
		assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus)
		var pending models.App
		require.NoError(t, a.db.First(&pending, b.AppID).Error)
		assert.False(t, pending.IsActive, "never active while pending")
		var notices int64
		require.NoError(t, a.db.Model(&models.Notification{}).Where("notification_id LIKE ?", "token_client_pending_app_%").Count(&notices).Error)
		assert.EqualValues(t, 1, notices, "the admins are told once")
		_, err = authenticate(idp.tokenWith(t, "gated-client", "support"))
		assert.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err), "a narrower token does not approve it")

		start := time.Now()
		_, err = svc.ApproveTokenBinding(b.AppID, studio.admin.ID)
		require.NoError(t, err)
		require.Eventually(t, func() bool {
			auth, err := authenticate(idp.tokenWith(t, "gated-client", "admin"))
			return err == nil && auth.AppID == b.AppID
		}, 3*time.Second, 20*time.Millisecond, "served after approval")
		t.Logf("approved client served %s after the approval", time.Since(start).Round(time.Millisecond))

		// Rejected: the App is deleted and the client stays refused.
		_, err = authenticate(idp.tokenWith(t, "rejected-client", "admin"))
		require.Equal(t, tokenauth.ReasonPendingApproval, tokenauth.ReasonOf(err))
		b = models.AppTokenBinding{}
		require.NoError(t, a.db.Where("client_id = ?", "rejected-client").First(&b).Error)
		require.NoError(t, svc.RejectTokenBinding(b.AppID, studio.admin.ID))
		assert.Error(t, a.db.First(&models.App{}, b.AppID).Error)
		_, err = authenticate(idp.tokenWith(t, "rejected-client", "admin"))
		assert.Error(t, err)

		// No mapping matches: refused, nothing created. Every token here has
		// the verified user subject "svc", which has no user on the edge;
		// the cases above still take the TAS-51 path (served, pending,
		// rejected), because the hub is asked first and R12 applies only
		// when it does not provision the client either. Here it does not,
		// so the refusal is subject_not_provisioned (contract R12, znqr.27),
		// not unknown_client.
		var before, after int64
		require.NoError(t, a.db.Model(&models.App{}).Count(&before).Error)
		_, err = authenticate(idp.tokenWith(t, "stranger", "nothing"))
		var idErr *authidentity.Error
		require.ErrorAs(t, err, &idErr)
		assert.Equal(t, authidentity.ErrSubjectNotProvisioned, idErr.Code)
		require.NoError(t, a.db.Model(&models.App{}).Count(&after).Error)
		assert.Equal(t, before, after)
	})
}
