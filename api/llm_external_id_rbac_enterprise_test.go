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

// The LLM by-external-id routes enforce the llms permissions with the
// Enterprise evaluator: a Viewer may GET but not PUT or DELETE, a role
// without llms read gets nothing, an Editor gets through.
func TestRBAC_LLMExternalIDRoutesFollowTheLLMPermissions(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	const path = llmByExt + "llms/rbac-ent"
	body := func(model string) map[string]interface{} {
		return llmApplyBody("RBAC Ent LLM", map[string]interface{}{"active": false, "default_model": model})
	}

	w := f.do(http.MethodPut, path, body("gpt-4o"), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	noRead := models.NewUser()
	noRead.Email = "price-reader@tyk.io"
	noRead.Name = "Price reader"
	noRead.Password = "hash"
	noRead.EmailVerified = true
	require.NoError(t, noRead.Create(db))
	w = f.do(http.MethodPost, "/api/v1/rbac/roles", map[string]interface{}{"name": "price-reader", "permissions": []string{"model-prices:read"}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", noRead.ID, uintFromString(t, role.Data.ID))

	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, body("gpt-4o-mini"), f.viewer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s as viewer: %s", method, w.Body.String())
	}
	w = f.do(http.MethodGet, path, nil, f.viewer)
	assert.Equal(t, http.StatusOK, w.Code, "GET as viewer: %s", w.Body.String())
	for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
		w := f.do(method, path, body("gpt-4o-mini"), noRead)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s without llms: %s", method, w.Body.String())
	}

	w = f.do(http.MethodPut, path, body("gpt-4o-mini"), f.editor)
	assert.Equal(t, http.StatusOK, w.Code, "PUT as editor: %s", w.Body.String())
	w = f.do(http.MethodDelete, path, nil, f.editor)
	assert.Equal(t, http.StatusNoContent, w.Code, "DELETE as editor: %s", w.Body.String())
}
