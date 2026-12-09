package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingBindings is the token auth service's binding calls, recorded.
type recordingBindings struct {
	tokenauth.Service
	set, deleted []uint
}

func (r *recordingBindings) SetBinding(appID uint, in tokenauth.Binding, _ uint) (*models.AppTokenBinding, error) {
	r.set = append(r.set, appID)
	return &models.AppTokenBinding{AppID: appID, IssuerID: in.IssuerID, TenantID: in.TenantID, ClientID: in.ClientID,
		ApprovalStatus: models.TokenBindingApproved}, nil
}

func (r *recordingBindings) DeleteBinding(appID, _ uint) error {
	r.deleted = append(r.deleted, appID)
	return nil
}

// A token client may be bound to a member App, which then charges its
// project (DESIGN D16): the member App guard lets the binding routes
// through, while the App's other managed fields stay refused.
func TestTokenBinding_MemberAppAllowed(t *testing.T) {
	api, db := setupTestAPI(t)
	api.service.Projects = &pinProjects{}
	tb := &recordingBindings{}
	api.tokenAuth = tb
	def, err := api.service.DefaultWorkspaceID()
	require.NoError(t, err)

	user := &models.User{Email: "member-binding@example.com", Name: "Member", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	p := &models.Project{Name: "P", BudgetCode: "TB-1", WorkspaceID: def}
	require.NoError(t, db.Create(p).Error)
	member := &models.App{Name: "member", UserID: user.ID, ProjectID: &p.ID, ManagedByProject: true}
	require.NoError(t, db.Create(member).Error)
	path := fmt.Sprintf("/api/v1/apps/%d", member.ID)

	w := performRequest(api.router, "PUT", path+"/token-binding", map[string]any{"issuer_id": 1, "tenant_id": "t", "client_id": "c"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []uint{member.ID}, tb.set)
	w = performRequest(api.router, "DELETE", path+"/token-binding", nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Equal(t, []uint{member.ID}, tb.deleted)

	// Other changes to the member App are still its project's.
	body := map[string]any{"data": map[string]any{"type": "app", "attributes": map[string]any{"name": "renamed", "user_id": user.ID}}}
	w = performRequest(api.router, "PATCH", path, body)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "managed_by_project", decodePinApp(t, w).Errors[0].Code)
	w = performRequest(api.router, "DELETE", path, nil)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
}
