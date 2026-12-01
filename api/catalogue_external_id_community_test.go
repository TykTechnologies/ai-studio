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

// Community Edition: the catalogue routes by external_id exist with the
// Enterprise build's permissions and answer 402, as the other catalogue
// routes do.
func TestCatalogueByExternalIDCommunity(t *testing.T) {
	api, _ := setupTestAPI(t)
	for _, resource := range []string{"catalogues", "data-catalogues", "tool-catalogues"} {
		path := "/api/v1/" + resource + "/by-external-id/*external_id"
		for method, want := range map[string]authz.Permission{
			http.MethodPut: authz.Write(resource), http.MethodGet: authz.Read(resource), http.MethodDelete: authz.Delete(resource),
		} {
			e, ok := api.routePerms[routeKey(method, path)]
			require.True(t, ok, "%s %s", method, path)
			assert.Equal(t, want, e.perm, "%s %s", method, path)
			w := performRequest(api.router, method, "/api/v1/"+resource+"/by-external-id/x", map[string]any{"data": map[string]any{"attributes": map[string]any{"name": "x"}}})
			assert.Equal(t, http.StatusPaymentRequired, w.Code, "%s %s", method, resource)
		}
	}
}
