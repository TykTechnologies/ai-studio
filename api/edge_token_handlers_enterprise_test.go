//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Enterprise: tokens are minted per namespace and the list filters by it.
// Listing needs edges:read; creating and revoking need edges:execute.
func TestEdgeTokens_EnterpriseNamespacesAndRoles(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB

	a := createEdgeTokenAs(t, f.api, f.owner, map[string]any{"name": "a", "namespace": "tenant-a"})
	assert.Equal(t, "tenant-a", a.Data.Attributes.Namespace)
	createEdgeTokenAs(t, f.api, f.owner, map[string]any{"name": "b", "namespace": "tenant-b"})
	def := createEdgeTokenAs(t, f.api, f.owner, map[string]any{"name": "d", "namespace": "global"})
	assert.Equal(t, models.DefaultNamespace, def.Data.Attributes.Namespace)

	list := func(path string, as *models.User) EdgeTokenListResponse {
		t.Helper()
		w := f.do("GET", path, nil, as)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out EdgeTokenListResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		return out
	}
	assert.Len(t, list("/api/v1/edge-tokens", f.owner).Data, 3)
	only := list("/api/v1/edge-tokens?namespace=tenant-a", f.owner).Data
	require.Len(t, only, 1)
	assert.Equal(t, a.Data.ID, only[0].ID)

	role := func(slug string, perms ...string) *models.User {
		r := &models.Role{Name: slug, Slug: slug, Permissions: perms}
		require.NoError(t, db.Create(r).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = slug+"@tyk.io", slug, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: r.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		return u
	}
	reader := role("edge-reader", "edges:read")
	writer := role("edge-writer", "edges:read", "edges:write", "edges:delete")
	operator := role("edge-operator", "edges:read", "edges:execute")

	assert.Len(t, list("/api/v1/edge-tokens", reader).Data, 3)
	for _, u := range []*models.User{reader, writer} {
		w := f.do("POST", "/api/v1/edge-tokens", map[string]any{"name": "x"}, u)
		assert.Equal(t, http.StatusForbidden, w.Code, u.Email)
		w = f.do("DELETE", "/api/v1/edge-tokens/"+a.Data.ID, nil, u)
		assert.Equal(t, http.StatusForbidden, w.Code, u.Email)
	}
	_, err := models.LookupEdgeToken(db, a.Token)
	require.NoError(t, err)

	createEdgeTokenAs(t, f.api, operator, map[string]any{"name": "op", "namespace": "tenant-a"})
	w := f.do("DELETE", "/api/v1/edge-tokens/"+a.Data.ID, nil, operator)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	_, err = models.LookupEdgeToken(db, a.Token)
	assert.ErrorIs(t, err, models.ErrEdgeTokenInvalid)
}
