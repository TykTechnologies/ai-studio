//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
)

// An administrator with a role gets the dates that records were removed before, and
// nothing else.
func TestRBAC_RetentionNeedsFullAdmin(t *testing.T) {
	f := setupRBACFixture(t)
	retentionTables(f.api.service.DB)
	for _, path := range []string{"/retention-settings", "/retention-settings/preview?dataset=proxy_logs&days=50", "/retention-runs"} {
		assert.Equal(t, http.StatusForbidden, f.do("GET", "/api/v1"+path, nil, f.editor).Code, path)
		assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1"+path, nil, f.owner).Code, path)
	}
	body := map[string]any{"retention_days": 90, "updated_at": nil, "confirm": true}
	assert.Equal(t, http.StatusForbidden, f.do("PUT", "/api/v1/retention-settings/proxy_logs", body, f.editor).Code)
	assert.Equal(t, http.StatusOK, f.do("PUT", "/api/v1/retention-settings/proxy_logs", body, f.owner).Code)
	assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1/retention-removed", nil, f.editor).Code)
	assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1/retention-removed", nil, f.viewer).Code)
}
