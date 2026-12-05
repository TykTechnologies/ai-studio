//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Approving an App awaiting approval for its token client activates it, so
// it needs apps:publish, as activating an App does; rejecting deletes it,
// so it needs apps:delete. apps:write alone does neither. (TAS-51, Visor
// on #1286)
func TestRBAC_TokenBindingApprovalNeedsPublishAndDelete(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB

	withRole := func(email string, perms ...string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		w := f.do("POST", "/api/v1/rbac/roles", map[string]interface{}{"name": "role-" + email, "permissions": perms}, f.owner)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var resp struct{ Data RoleResponse }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		f.bind(t, "user", u.ID, uintFromString(t, resp.Data.ID))
		return u
	}
	writer := withRole("app-writer@tyk.io", "apps:read", "apps:write")
	publisher := withRole("app-publisher@tyk.io", "apps:read", "apps:publish")
	deleter := withRole("app-deleter@tyk.io", "apps:read", "apps:delete")

	issuer := &models.TokenIssuer{Name: "IdP", Slug: "idp-approvals", IssuerURL: "https://idp.example.com", Enabled: true}
	require.NoError(t, db.Create(issuer).Error)
	pending := func(name string) uint {
		app, err := f.api.service.CreateApp(name, "", f.owner.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		inactive := false
		_, _, err = f.api.service.SetAppGovernanceState(app.ID, &inactive, map[string]string{services.TokenClientPendingApprovalFlag: services.TokenClientPendingApprovalValue}, "pending", "test")
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.AppTokenBinding{AppID: app.ID, IssuerID: issuer.ID, TenantID: "t", ClientID: name,
			ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true}).Error)
		return app.ID
	}
	approve := func(id uint) string { return fmt.Sprintf("/api/v1/apps/%d/token-binding/approve", id) }
	reject := func(id uint) string { return fmt.Sprintf("/api/v1/apps/%d/token-binding/reject", id) }
	a, r := pending("approve-me"), pending("reject-me")

	w := f.do("POST", approve(a), nil, writer)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "apps:publish")
	w = f.do("POST", reject(r), nil, writer)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "apps:delete")
	assert.Equal(t, http.StatusForbidden, f.do("POST", reject(r), nil, publisher).Code, "publish does not delete")
	assert.Equal(t, http.StatusForbidden, f.do("POST", approve(a), nil, deleter).Code, "delete does not publish")

	w = f.do("POST", approve(a), nil, publisher)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got, err := f.api.service.GetAppByID(a)
	require.NoError(t, err)
	assert.True(t, got.IsActive)

	w = f.do("POST", reject(r), nil, deleter)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
}
