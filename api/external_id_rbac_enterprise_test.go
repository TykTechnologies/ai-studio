//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The by-external-id routes enforce the type's permissions with the
// Enterprise evaluator: PUT and DELETE need model-prices write and delete
// (a Viewer is refused), GET needs model-prices read (a role without it is
// refused); an Editor gets through.
func TestRBAC_ExternalIDRoutesFollowTheTypePermissions(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	const path = priceByExt + "prices/rbac-ent"

	w := f.do(http.MethodPut, path, priceBody("gpt-rbac-ent", 0.001, nil), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// A user whose only role reads LLMs.
	noRead := models.NewUser()
	noRead.Email = "llm-reader@tyk.io"
	noRead.Name = "LLM reader"
	noRead.Password = "hash"
	noRead.EmailVerified = true
	require.NoError(t, noRead.Create(db))
	w = f.do(http.MethodPost, "/api/v1/rbac/roles", map[string]interface{}{"name": "llm-reader", "permissions": []string{"llms:read"}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", noRead.ID, uintFromString(t, role.Data.ID))

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, priceBody("gpt-rbac-ent", 0.002, nil), f.viewer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s as viewer: %s", method, w.Body.String())
	}
	w = f.do(http.MethodGet, path, nil, f.viewer)
	assert.Equal(t, http.StatusOK, w.Code, "GET as viewer: %s", w.Body.String())

	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, priceBody("gpt-rbac-ent", 0.002, nil), noRead)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s without model-prices: %s", method, w.Body.String())
	}

	w = f.do(http.MethodPut, path, priceBody("gpt-rbac-ent", 0.002, nil), f.editor)
	assert.Equal(t, http.StatusOK, w.Code, "PUT as editor: %s", w.Body.String())
	w = f.do(http.MethodDelete, path, nil, f.editor)
	assert.Equal(t, http.StatusNoContent, w.Code, "DELETE as editor: %s", w.Body.String())
}
