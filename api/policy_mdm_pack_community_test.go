//go:build !enterprise

package api

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
)

func TestPolicyMDMPack_NeedsEnterprise(t *testing.T) {
	f := setupLifecycleAPI(t)
	w := apitest.PerformAuthRequest(f.router, "POST", "/api/v1/policy-packs/eng/versions/1/mdm-pack",
		map[string]any{"agent_type": "claude_code", "platform": "macos"}, f.admin.APIKey)
	require.Equal(t, http.StatusPaymentRequired, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "MDM packs are an Enterprise Edition feature")
}
