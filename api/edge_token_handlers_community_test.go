//go:build !enterprise
// +build !enterprise

package api

import (
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Community Edition serves the default namespace only: a token for another
// namespace is refused, not minted for default, and the list shows default
// only.
func TestEdgeTokens_CommunityDefaultNamespaceOnly(t *testing.T) {
	a, admin, _ := setupAuthzAPI(t)
	db := a.service.DB

	w := apitest.PerformAuthRequest(a.router, "POST", "/api/v1/edge-tokens", map[string]any{"name": "t", "namespace": "tenant-a"}, admin.APIKey)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Enterprise Edition")

	for _, ns := range []string{"", "default", "global"} {
		created := createEdgeTokenAs(t, a, admin, map[string]any{"name": "t", "namespace": ns})
		assert.Equal(t, models.DefaultNamespace, created.Data.Attributes.Namespace, ns)
	}

	// A row for another namespace (left by an Enterprise install) is not shown.
	_, _, err := models.NewEdgeToken(db, "tenant-a", "ent", admin.ID)
	require.NoError(t, err)
	w = apitest.PerformAuthRequest(a.router, "GET", "/api/v1/edge-tokens", nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code)
	assert.NotContains(t, w.Body.String(), "tenant-a")
	w = apitest.PerformAuthRequest(a.router, "GET", "/api/v1/edge-tokens?namespace=tenant-a", nil, admin.APIKey)
	assert.Equal(t, http.StatusBadRequest, w.Code)
}
