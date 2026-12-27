package api

import (
	"context"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deletesConnections struct {
	tykmcp.Service
	left   []tykmcp.LeftoverPolicy
	err    error
	id     uint
	forced bool
}

func (d *deletesConnections) DeleteConnection(_ context.Context, _ tykmcp.Actor, id uint, force bool) ([]tykmcp.LeftoverPolicy, error) {
	d.id, d.forced = id, force
	return d.left, d.err
}

// Deleting a connection answers 204, or 200 with the policies that are still
// at Tyk.
func TestDeleteTykConnection_LeftoverPolicies(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	svc := &deletesConnections{Service: tykmcp.NewCommunityService()}
	api.service.TykMCP = svc

	w := apitest.PerformAuthRequest(api.router, "DELETE", "/api/v1/tyk-connections/7", nil, admin.APIKey)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	assert.Empty(t, w.Body.String())
	assert.Equal(t, uint(7), svc.id)
	assert.False(t, svc.forced)

	svc.left = []tykmcp.LeftoverPolicy{{ID: "p1", Name: "AI Studio limit", Reason: "the policy was changed at Tyk"}}
	w = apitest.PerformAuthRequest(api.router, "DELETE", "/api/v1/tyk-connections/7?force=true", nil, admin.APIKey)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"policies_left_at_tyk":[{"id":"p1","name":"AI Studio limit","reason":"the policy was changed at Tyk"}]}`, w.Body.String())
	assert.True(t, svc.forced)

	svc.err = tykmcp.ErrInUse
	w = apitest.PerformAuthRequest(api.router, "DELETE", "/api/v1/tyk-connections/7", nil, admin.APIKey)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "policies_left_at_tyk")
}
