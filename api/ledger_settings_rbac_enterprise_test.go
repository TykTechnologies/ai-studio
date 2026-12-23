//go:build enterprise
// +build enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// The ledger's settings are for full administrators, to read as well.
func TestRBAC_LedgerSettingsNeedFullAdmin(t *testing.T) {
	f := setupRBACFixture(t)
	body := gin.H{"enabled": true, "retention_days": 1}
	assert.Equal(t, http.StatusForbidden, f.do("GET", "/api/v1/ledger-settings", nil, f.editor).Code)
	assert.Equal(t, http.StatusForbidden, f.do("PUT", "/api/v1/ledger-settings", body, f.editor).Code)
	assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1/ledger-settings", nil, f.owner).Code)
	assert.Equal(t, http.StatusOK, f.do("PUT", "/api/v1/ledger-settings", body, f.owner).Code)
}
