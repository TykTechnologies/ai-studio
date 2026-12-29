package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

func TestTeamPolicyAPI(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	team := models.Group{Name: "Platform"}
	team.ExternalID = "platform"
	require.NoError(t, db.Create(&team).Error)
	call := func(key, method, path string, body any, want int, out any) string {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, key)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &struct{ Data any }{out}))
		}
		return w.Body.String()
	}
	admin := f.admin.APIKey
	call(admin, "POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}, http.StatusCreated, nil)
	call(admin, "POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusCreated, nil)
	in := map[string]any{"agent_type": models.AgentTypeCodex, "group_id": team.ID, "pack_id": "eng"}

	if config.IsEnterprise() {
		var a models.AgentPolicyAssignment
		call(admin, "PUT", "/policy-team-assignments", in, http.StatusOK, &a)
		assert.Equal(t, team.ID, *a.GroupID)
		assert.Equal(t, 1, a.Priority)
		assert.Equal(t, "1", a.PackVersion)
		call(admin, "PUT", "/policy-team-assignments", map[string]any{"agent_type": "codex", "group_id": 999, "pack_id": "eng"}, http.StatusBadRequest, nil)
	} else {
		assert.Contains(t, call(admin, "PUT", "/policy-team-assignments", in, http.StatusPaymentRequired, nil), "Enterprise Edition")
		// As after a downgrade.
		require.NoError(t, db.Create(&models.AgentPolicyGroupAssignment{AgentType: models.AgentTypeCodex, GroupID: team.ID, PackID: "eng", Priority: 1}).Error)
	}

	var rows []models.AgentPolicyAssignment
	call(admin, "GET", "/policy-team-assignments?pack_id=eng", nil, http.StatusOK, &rows)
	require.Len(t, rows, 1)
	assert.Equal(t, "1", rows[0].PackVersion)
	call(admin, "GET", "/policy-team-assignments?pack_id=other", nil, http.StatusOK, &rows)
	assert.Empty(t, rows)
	call(admin, "GET", "/policy-assignments", nil, http.StatusOK, &rows)
	assert.Empty(t, rows, "the ids of the two lists are not the same")

	call(admin, "DELETE", "/policy-packs/eng", nil, http.StatusConflict, nil)
	if config.IsEnterprise() { // Community has no team management
		for _, path := range []string{fmt.Sprintf("/groups/%d", team.ID), "/groups/by-external-id/platform"} {
			assert.Contains(t, call(admin, "DELETE", path, nil, http.StatusConflict, nil), services.ErrGroupHasPolicy.Error())
		}
	}

	call(admin, "GET", "/policy-team-assignments", nil, http.StatusOK, &rows)
	require.Len(t, rows, 1)
	path := fmt.Sprintf("/policy-team-assignments/%d", rows[0].ID)
	call(admin, "DELETE", "/policy-team-assignments/x", nil, http.StatusNotFound, nil)
	call(admin, "DELETE", path, nil, http.StatusNoContent, nil)
	call(admin, "DELETE", path, nil, http.StatusNotFound, nil)
}
