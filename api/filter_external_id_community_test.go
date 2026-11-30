//go:build !enterprise
// +build !enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Community Edition writes no filters: PUT and DELETE by external_id are
// refused like POST, PATCH and DELETE /filters.
func TestFilterExternalID_CommunityRefused(t *testing.T) {
	api, _ := setupTestAPI(t)
	body := map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{
		"name": "CE Filter", "description": "d", "script": []byte("x"),
	}}}
	w := performRequest(api.router, http.MethodPut, "/api/v1/filters/by-external-id/filters/ce", body)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = performRequest(api.router, http.MethodPost, "/api/v1/filters", body)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
}
