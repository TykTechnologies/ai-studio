//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/governed_metadata"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tool by-external-id routes enforce the tools permissions with the
// Enterprise evaluator.
func TestRBAC_ToolExternalIDRoutesFollowTheToolPermissions(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	const path = toolByExt + "tools/rbac-ent"
	body := func(desc string) map[string]interface{} {
		return toolApplyBody("RBAC Ent Tool", map[string]interface{}{"active": false, "description": desc})
	}
	w := f.do(http.MethodPut, path, body("a"), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	noRead := models.NewUser()
	noRead.Email = "tool-price-reader@tyk.io"
	noRead.Name = "Price reader"
	noRead.Password = "hash"
	noRead.EmailVerified = true
	require.NoError(t, noRead.Create(db))
	w = f.do(http.MethodPost, "/api/v1/rbac/roles", map[string]interface{}{"name": "tool-price-reader", "permissions": []string{"model-prices:read"}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", noRead.ID, uintFromString(t, role.Data.ID))

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, body("b"), f.viewer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s as viewer: %s", method, w.Body.String())
	}
	w = f.do(http.MethodGet, path, nil, f.viewer)
	assert.Equal(t, http.StatusOK, w.Code, "GET as viewer: %s", w.Body.String())
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, body("b"), noRead)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s without tools: %s", method, w.Body.String())
	}
	w = f.do(http.MethodPut, path, body("b"), f.editor)
	assert.Equal(t, http.StatusOK, w.Code, "PUT as editor: %s", w.Body.String())
	w = f.do(http.MethodDelete, path, nil, f.editor)
	assert.Equal(t, http.StatusNoContent, w.Code, "DELETE as editor: %s", w.Body.String())
}

// Governed metadata on PUT /tools/by-external-id/... is written only when
// it changes.
func TestToolExternalID_GovernedMetadataOnlyOnChange(t *testing.T) {
	api, db := setupTestAPI(t)
	require.True(t, governed_metadata.IsEnterpriseAvailable())
	require.NoError(t, api.governedMetadata().CreateSchema(&models.MetadataSchema{Name: "Core", Slug: "core", AppliesTo: []string{"*"}, Active: true,
		Fields: []models.MetadataFieldDef{{Key: "support_contact", Label: "Support", Type: "email"}}}))
	body := func(contact string) map[string]interface{} {
		return toolApplyBody("Governed Tool", map[string]interface{}{
			"active": false, "governed_metadata": map[string]interface{}{"support_contact": contact},
		})
	}
	stored := func(id string) models.ObjectMetadata {
		t.Helper()
		var rec models.ObjectMetadata
		require.NoError(t, rec.GetByObject(db, models.GovernedObjectTypeTool, id))
		return rec
	}
	w := performRequest(api.router, http.MethodPut, toolByExt+"tools/governed", body("ops@example.com"))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	id := decodeTool(t, w).ID
	first := stored(id)
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/governed", body("ops@example.com"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, first.UpdatedAt, stored(id).UpdatedAt, "a no-op PUT does not write the record")
	w = performRequest(api.router, http.MethodPut, toolByExt+"tools/governed", body("oncall@example.com"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "oncall@example.com", stored(id).Values["support_contact"])
}
