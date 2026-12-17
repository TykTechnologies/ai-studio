package services

import (
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pendingTokenClientApp is an App as auto-provisioning leaves it when
// approval is required (TAS-51): inactive, flagged, its key inactive, its
// binding pending.
func pendingTokenClientApp(t *testing.T, svc *Service) *models.App {
	t.Helper()
	owner := createTestAppUser(t, svc, "system@test.com", "System")
	app, err := svc.CreateApp("Auto: Support [client-1]", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	inactive := false
	_, _, err = svc.SetAppGovernanceState(app.ID, &inactive, map[string]string{TokenClientPendingApprovalFlag: TokenClientPendingApprovalValue}, "pending", tokenClientFlagSetter)
	require.NoError(t, err)
	require.NoError(t, svc.DB.Create(&models.TokenIssuer{ID: 1, Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true}).Error)
	require.NoError(t, svc.DB.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: 1, TenantID: "t", ClientID: "client-1",
		ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true}).Error)
	return app
}

func tokenBindingStatus(t *testing.T, db *gorm.DB, appID uint) string {
	t.Helper()
	b, err := models.GetAppTokenBinding(db, appID)
	require.NoError(t, err)
	return b.ApprovalStatus
}

// assertApproved: the App is active, unflagged, its key active and its
// binding approved.
func assertApproved(t *testing.T, svc *Service, appID uint) {
	t.Helper()
	app, err := svc.GetAppByID(appID)
	require.NoError(t, err)
	assert.True(t, app.IsActive, "the App is active")
	assert.True(t, app.Credential.Active, "its key is active")
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	assert.NotContains(t, flags, TokenClientPendingApprovalFlag, "the pending flag is cleared")
	assert.Equal(t, models.TokenBindingApproved, tokenBindingStatus(t, svc.DB, appID))
}

// Approving activates the App and its key and approves the binding; it
// applies only to an App awaiting approval.
func TestApproveTokenBinding(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.NoError(t, err)
	assertApproved(t, svc, app.ID)

	_, err = svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, ErrTokenBindingNotPending)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), ErrTokenBindingNotPending, "an approved App is not rejected")
	_, err = svc.GetAppByID(app.ID)
	assert.NoError(t, err)

	_, err = svc.ApproveTokenBinding(app.ID+100, 0)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// Rejecting deletes the App and its binding.
func TestRejectTokenBinding(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	require.NoError(t, svc.RejectTokenBinding(app.ID, 0))
	_, err := svc.GetAppByID(app.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
	_, err = models.GetAppTokenBinding(db, app.ID)
	assert.ErrorIs(t, err, gorm.ErrRecordNotFound)
}

// Approve and reject act on the App's token client only: a pending binding
// of another kind is neither approved nor a reason to reject the App
// (znqr.68, from the .90 review).
func TestTokenBindingApproval_TokenClientOnly(t *testing.T) {
	svc, db := setupAppTest(t)
	owner := createTestAppUser(t, svc, "agents@test.com", "Agents")
	app, err := svc.CreateApp("agent", "", owner.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)
	other := &models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/agent",
		ApprovalStatus: models.TokenBindingPending}
	require.NoError(t, db.Create(other).Error)

	_, err = svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, ErrTokenBindingNotPending)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), ErrTokenBindingNotPending)
	require.NoError(t, db.First(other, other.ID).Error)
	assert.Equal(t, models.TokenBindingPending, other.ApprovalStatus, "not approved by the token client's approval")
	_, err = svc.GetAppByID(app.ID)
	assert.NoError(t, err, "not deleted")

	// With a pending token client too, approval moves only that one.
	pending := pendingTokenClientApp(t, svc)
	spiffe := &models.AppTokenBinding{AppID: pending.ID, Kind: models.AppBindingSPIFFE, ClientID: "spiffe://example.org/pending",
		ApprovalStatus: models.TokenBindingPending}
	require.NoError(t, db.Create(spiffe).Error)
	_, err = svc.ApproveTokenBinding(pending.ID, 0)
	require.NoError(t, err)
	assertApproved(t, svc, pending.ID)
	require.NoError(t, db.First(spiffe, spiffe.ID).Error)
	assert.Equal(t, models.TokenBindingPending, spiffe.ApprovalStatus)
}

// Activating an App awaiting approval (the Apps UI) approves it.
func TestSetAppActiveApprovesAPendingTokenClient(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)

	_, err := svc.SetAppActive(app.ID, true, 0)
	require.NoError(t, err)
	assertApproved(t, svc, app.ID)
}

// An approval that cannot activate the App leaves it pending, so it stays
// in the approvals list, never approved but inactive.
func TestApproveTokenBinding_FailedActivationStaysPending(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	boom := errors.New("refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_app_updates", func(tx *gorm.DB) {
		if tx.Statement.Table == "apps" {
			_ = tx.AddError(boom)
		}
	}))

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.ErrorIs(t, err, boom)
	require.NoError(t, db.Callback().Update().Remove("test:refuse_app_updates"))

	assertStillPending(t, svc, app.ID)
}

// assertStillPending: the App is inactive, flagged, its key inactive and its
// binding pending.
func assertStillPending(t *testing.T, svc *Service, appID uint) {
	t.Helper()
	assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, svc.DB, appID))
	app, err := svc.GetAppByID(appID)
	require.NoError(t, err)
	assert.False(t, app.IsActive, "the App is inactive")
	assert.False(t, app.Credential.Active, "its key is inactive")
	flags, _ := app.Metadata[AppGovernanceFlagsKey].(map[string]interface{})
	assert.Contains(t, flags, TokenClientPendingApprovalFlag, "the pending flag is kept")
}

// An approval that fails at the last step, the key, after the App was
// activated and its flag cleared, undoes those: the App is inactive and
// flagged again, its binding pending.
func TestApproveTokenBinding_FailedKeyActivationStaysPending(t *testing.T) {
	svc, db := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	require.False(t, app.Credential.Active, "the provisioned key starts inactive")
	boom := errors.New("refused")
	require.NoError(t, db.Callback().Update().Before("gorm:update").Register("test:refuse_credential_updates", func(tx *gorm.DB) {
		if tx.Statement.Table == "credentials" {
			_ = tx.AddError(boom)
		}
	}))

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	require.ErrorIs(t, err, boom)
	require.NoError(t, db.Callback().Update().Remove("test:refuse_credential_updates"))

	assertStillPending(t, svc, app.ID)
	_, err = svc.ApproveTokenBinding(app.ID, 0)
	require.NoError(t, err, "it can be approved once the failure is gone")
	assertApproved(t, svc, app.ID)
}

// ceProjects is a projects service without pending agent members, as in
// Community Edition.
type ceProjects struct{ projects.Service }

// A project's agent App whose projects service cannot say whether it
// awaits approval is refused, not approved or deleted as a plain App
// (znqr.15 review n2: fail closed).
func TestTokenBindingApproval_ProjectAgentWithoutProjectsFailsClosed(t *testing.T) {
	svc, _ := setupAppTest(t)
	app := pendingTokenClientApp(t, svc)
	require.NoError(t, svc.DB.Model(&models.App{}).Where("id = ?", app.ID).
		UpdateColumns(map[string]interface{}{"managed_by_project": true, "kind": models.AppKindAgent}).Error)
	svc.Projects = ceProjects{}

	_, err := svc.ApproveTokenBinding(app.ID, 0)
	assert.ErrorIs(t, err, projects.ErrEnterpriseFeature)
	assert.ErrorIs(t, svc.RejectTokenBinding(app.ID, 0), projects.ErrEnterpriseFeature)

	b, err := models.GetAppTokenBinding(svc.DB, app.ID)
	require.NoError(t, err)
	assert.Equal(t, models.TokenBindingPending, b.ApprovalStatus, "not approved")
	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err, "not deleted")
	assert.False(t, got.IsActive)
	assert.False(t, got.Credential.Active)
}
