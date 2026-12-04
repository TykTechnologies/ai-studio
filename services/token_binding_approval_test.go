package services

import (
	"errors"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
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
	_, _, err = svc.SetAppGovernanceState(app.ID, &inactive, map[string]string{TokenClientPendingApprovalFlag: "awaiting approval"}, "pending", tokenClientFlagSetter)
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

	assert.Equal(t, models.TokenBindingPending, tokenBindingStatus(t, db, app.ID))
	got, err := svc.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.False(t, got.IsActive)
}
