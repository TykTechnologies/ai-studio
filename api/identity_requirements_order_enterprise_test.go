//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

// TAS-123: the identity requirements check runs after the permission
// checks, so a caller refused for its permissions gets 403 and never the
// 409 that names the Microgateways.
func TestIdentityRequirementsCheckedAfterPermissions(t *testing.T) {
	api, asAdmin := edgeGuardAPI(t)
	db := api.service.DB
	registerEdge(t, api, "edge-old", "", models.EdgeStatusConnected, false)

	role := &models.Role{Name: "Writer", Slug: "llm-ds-writer", Permissions: []string{
		"llms:read", "llms:write", "datasources:read", "datasources:write"}} // no publish
	require.NoError(t, db.Create(role).Error)
	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "writer@tyk.io", "Writer", "hash", true
	require.NoError(t, u.Create(db))
	require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)

	reqs := map[string]any{"min_assurance": "jwt"}
	for path, attrs := range map[string]map[string]any{
		"/api/v1/llms":        {"name": "Live LLM", "vendor": "openai", "api_endpoint": "https://api.openai.com", "privacy_score": 5},
		"/api/v1/datasources": {"name": "Live DS", "privacy_score": 5, "db_source_type": "pgvector"},
	} {
		attrs["active"], attrs["identity_requirements"] = true, reqs // creating it live is the publish action
		w := apitest.PerformAuthRequest(api.router, http.MethodPost, path, map[string]any{"data": map[string]any{"attributes": attrs}}, u.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, path+": "+w.Body.String())
		assert.NotContains(t, w.Body.String(), "edge-old", path)
	}

	// And on update: setting requirements while taking a datasource live
	// (the publish action) is 403 for the writer, before the edge check.
	w := asAdmin(http.MethodPost, "/api/v1/datasources", map[string]any{"data": map[string]any{"attributes": map[string]any{
		"name": "Draft DS", "privacy_score": 5, "db_source_type": "pgvector"}}})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var id struct {
		Data struct{ ID string } `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &id))
	w = apitest.PerformAuthRequest(api.router, http.MethodPatch, "/api/v1/datasources/"+id.Data.ID, map[string]any{"data": map[string]any{"attributes": map[string]any{
		"name": "Draft DS", "privacy_score": 5, "db_source_type": "pgvector", "active": true, "identity_requirements": reqs}}}, u.APIKey)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "edge-old")
}
