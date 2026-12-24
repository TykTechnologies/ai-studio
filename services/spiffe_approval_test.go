package services

import (
	"context"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Only an enabled administrator approves a SPIFFE ID, and only one that is
// still pending.
func TestApproveSPIFFEBindings(t *testing.T) {
	svc, db := setupAppTest(t)
	user := createTestAppUser(t, svc, "user@test.com", "User")
	admin := createTestAppUser(t, svc, "admin@test.com", "Admin")
	disabled := createTestAppUser(t, svc, "disabled@test.com", "Disabled")
	setUser := func(u *models.User, column string, value bool) {
		require.NoError(t, db.Model(&models.User{}).Where("id = ?", u.ID).UpdateColumn(column, value).Error)
	}
	setUser(user, "is_admin", false)
	setUser(admin, "is_admin", true)
	setUser(disabled, "is_admin", true)
	setUser(disabled, "disabled", true)
	app, err := svc.CreateApp("agent", "", user.ID, nil, nil, nil, nil, nil, nil)
	require.NoError(t, err)

	add := func(kind, id string) uint {
		b := &models.AppTokenBinding{AppID: app.ID, Kind: kind, ClientID: id, ApprovalStatus: models.TokenBindingPending}
		require.NoError(t, db.Create(b).Error)
		return b.ID
	}
	set := func(id uint, status string) {
		require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("id = ?", id).Update("approval_status", status).Error)
	}
	status := func(id uint) string {
		var b models.AppTokenBinding
		require.NoError(t, db.First(&b, id).Error)
		return b.ApprovalStatus
	}
	approve := func(by uint, ids ...uint) error {
		return db.Transaction(func(tx *gorm.DB) error { return ApproveSPIFFEBindings(tx, ids, by) })
	}
	a, b := add(models.AppBindingSPIFFE, "spiffe://example.org/a"), add(models.AppBindingSPIFFE, "spiffe://example.org/b")

	for name, by := range map[string]uint{"nobody": 0, "a user": user.ID, "a disabled administrator": disabled.ID, "an unknown user": 999999} {
		assert.ErrorIs(t, approve(by, a, b), ErrSPIFFEApprovalNeedsAdmin, name)
		assert.Equal(t, models.TokenBindingPending, status(a), name)
	}
	assert.NoError(t, approve(0), "nothing to approve")

	// Rejected in between: a conflict, and neither is approved.
	set(b, models.TokenBindingRejected)
	assert.ErrorIs(t, approve(admin.ID, a, b), projects.ErrConflict)
	assert.Equal(t, models.TokenBindingPending, status(a))
	assert.Equal(t, models.TokenBindingRejected, status(b))

	// Deleted in between: the other one is approved.
	require.NoError(t, db.Delete(&models.AppTokenBinding{}, b).Error)
	require.NoError(t, approve(admin.ID, a, b))
	assert.Equal(t, models.TokenBindingApproved, status(a))

	// Another kind is not its business.
	client := add(models.AppBindingTokenClient, "client")
	require.NoError(t, approve(admin.ID, client))
	assert.Equal(t, models.TokenBindingPending, status(client))
}

func TestApproverInContext(t *testing.T) {
	assert.Zero(t, projects.Approver(context.Background()))
	assert.Equal(t, uint(7), projects.Approver(context.WithoutCancel(projects.WithApprover(context.Background(), 7))))
}
