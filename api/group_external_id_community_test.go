//go:build !enterprise
// +build !enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// Community Edition: the group routes by external_id exist with the
// Enterprise build's permissions and answer 402, as the other group
// management routes do.
func TestGroupByExternalIDCommunity(t *testing.T) {
	api, _ := setupTestAPI(t)
	path := "/api/v1/groups/by-external-id/*external_id"
	for method, want := range map[string]authz.Permission{
		http.MethodPut: authz.Write("groups"), http.MethodGet: authz.Read("groups"), http.MethodDelete: authz.Delete("groups"),
	} {
		e, ok := api.routePerms[routeKey(method, path)]
		require.True(t, ok, "%s %s", method, path)
		assert.Equal(t, want, e.perm, "%s %s", method, path)
		w := performRequest(api.router, method, "/api/v1/groups/by-external-id/x", map[string]any{"data": map[string]any{"attributes": map[string]any{"name": "x"}}})
		assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s", method)
	}
}
