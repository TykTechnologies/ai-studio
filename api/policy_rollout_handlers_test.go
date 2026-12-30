package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

func TestPolicyRolloutAPI(t *testing.T) {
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
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}
	admin := f.admin.APIKey
	call(admin, "POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}, http.StatusCreated, nil)
	call(admin, "POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusCreated, nil)

	const rollouts = "/policy-packs/eng/rollouts"
	staged := map[string]any{"policy": json.RawMessage(`{"schema_version":1,"headers":{"hints":true}}`), "group_ids": []uint{team.ID}}
	var one struct{ Data PolicyRolloutResponse }
	start := func() string {
		t.Helper()
		if config.IsEnterprise() {
			call(admin, "POST", rollouts, staged, http.StatusCreated, &one)
		} else {
			assert.Contains(t, call(admin, "POST", rollouts, staged, http.StatusPaymentRequired, nil), "Enterprise Edition")
			// As after a downgrade.
			r, err := services.NewPolicyPackService(db).StartRollout("eng", staged["policy"].(json.RawMessage), []uint{team.ID}, f.admin.ID)
			require.NoError(t, err)
			one.Data.PolicyRollout = *r
		}
		return fmt.Sprintf("%s/%d", rollouts, one.Data.ID)
	}

	path := start()
	assert.Equal(t, "2", one.Data.Version)
	var list struct{ Data []PolicyRolloutResponse }
	call(admin, "GET", rollouts, nil, http.StatusOK, &list)
	require.Len(t, list.Data, 1)
	assert.Equal(t, models.PolicyRolloutActive, list.Data[0].State)
	assert.Equal(t, f.admin.Name, list.Data[0].CreatedByName)

	// Nothing else is published meanwhile, and the answer says what is in the
	// way.
	var conflict PolicyRolloutConflictResponse
	msg := call(admin, "POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusConflict, &conflict)
	require.NotNil(t, conflict.Rollout)
	assert.Equal(t, one.Data.ID, conflict.Rollout.ID)
	assert.Equal(t, f.admin.Name, conflict.Rollout.CreatedByName)
	assert.Contains(t, msg, "Version 2 of this policy pack is being rolled out, started by "+f.admin.Name)
	if config.IsEnterprise() {
		call(admin, "POST", rollouts, staged, http.StatusConflict, &conflict)
		assert.Equal(t, one.Data.ID, conflict.Rollout.ID)

		// Only who may see users sees who started it.
		for name, perms := range map[string][]string{
			"publisher": {"policy-packs:publish"}, "reads-users": {"policy-packs:publish", "users:read"},
		} {
			role := &models.Role{Name: name, Slug: name, Permissions: perms}
			require.NoError(t, db.Create(role).Error)
			u := models.NewUser()
			u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
			require.NoError(t, u.Create(db))
			require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
			conflict = PolicyRolloutConflictResponse{}
			msg := call(u.APIKey, "POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusConflict, &conflict)
			require.NotNil(t, conflict.Rollout, msg)
			assert.Contains(t, msg, "Version 2")
			assert.Equal(t, name == "reads-users", strings.Contains(msg, f.admin.Name), msg)
		}
		for _, path := range []string{fmt.Sprintf("/groups/%d", team.ID), "/groups/by-external-id/platform"} {
			assert.Contains(t, call(admin, "DELETE", path, nil, http.StatusConflict, nil), services.ErrGroupInRollout.Error())
		}
	}

	call(admin, "POST", path+"/cancel", nil, http.StatusOK, &one)
	assert.Equal(t, models.PolicyRolloutCancelled, one.Data.State)
	assert.Equal(t, f.admin.Name, one.Data.EndedByName)
	call(admin, "POST", path+"/cancel", nil, http.StatusConflict, nil)
	call(admin, "POST", path+"/complete", map[string]any{}, http.StatusConflict, nil)
	for _, id := range []string{"999", "x"} {
		call(admin, "POST", rollouts+"/"+id+"/cancel", nil, http.StatusNotFound, nil)
	}

	var pack struct{ Data models.PolicyPack }
	call(admin, "POST", start()+"/complete", map[string]any{}, http.StatusOK, &one)
	assert.Equal(t, models.PolicyRolloutCompleted, one.Data.State)
	call(admin, "GET", "/policy-packs/eng", nil, http.StatusOK, &pack)
	assert.Equal(t, "3", pack.Data.CurrentVersion)

	// A rollback ends the rollout, and says so.
	start()
	var back struct{ Data PolicyPackVersionResponse }
	call(admin, "POST", "/policy-packs/eng/rollback", map[string]any{"version": "1"}, http.StatusOK, &back)
	require.NotNil(t, back.Data.EndedRollout)
	assert.Equal(t, one.Data.ID, back.Data.EndedRollout.ID)
	assert.Equal(t, models.PolicyRolloutCancelled, back.Data.EndedRollout.State)
	call(admin, "POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusCreated, nil)
}

// The audit trail gets the rollout before and after, and nothing of a refused
// request.
func TestPolicyRollout_ReportsTheChange(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	team := models.Group{Name: "Platform"}
	require.NoError(t, db.Create(&team).Error)
	packs := services.NewPolicyPackService(db)
	_, err := packs.Create("eng", "Engineering", "")
	require.NoError(t, err)
	_, err = packs.Publish("eng", []byte(`{"schema_version":1}`), 1)
	require.NoError(t, err)

	var change audit.Change
	var reported bool
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		change, reported = audit.ReportedChange(c)
	})
	r.POST("/policy-packs/:id/rollouts", f.api.startPolicyRollout)
	r.POST("/policy-packs/:id/rollouts/:rollout/complete", f.api.completePolicyRollout)
	r.POST("/policy-packs/:id/rollouts/:rollout/cancel", f.api.cancelPolicyRollout)
	call := func(path, body string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("POST", "/policy-packs/eng"+path, strings.NewReader(body)))
		require.Equal(t, want, w.Code, "%s: %s", path, w.Body.String())
		assert.Equal(t, want < 400, reported, path)
	}
	state := func(row any) string {
		if r, ok := row.(*models.PolicyRollout); ok {
			return r.State
		}
		require.Nil(t, row)
		return ""
	}
	start := func() uint {
		t.Helper()
		if !config.IsEnterprise() {
			call("/rollouts", fmt.Sprintf(`{"policy":{"schema_version":1},"group_ids":[%d]}`, team.ID), http.StatusPaymentRequired)
			r, err := packs.StartRollout("eng", []byte(`{"schema_version":1}`), []uint{team.ID}, 1)
			require.NoError(t, err)
			return r.ID
		}
		call("/rollouts", fmt.Sprintf(`{"policy":{"schema_version":1},"group_ids":[%d],"confirmed_agent_types":["codex"]}`, team.ID), http.StatusCreated)
		assert.Equal(t, []string{"", models.PolicyRolloutActive}, []string{state(change.Old), state(change.New)})
		assert.Equal(t, []string{"codex"}, change.Confirmed)
		assert.Equal(t, change.ID, fmt.Sprint(change.New.(*models.PolicyRollout).ID))
		return change.New.(*models.PolicyRollout).ID
	}
	for end, want := range map[string]string{"complete": models.PolicyRolloutCompleted, "cancel": models.PolicyRolloutCancelled} {
		id := start()
		call(fmt.Sprintf("/rollouts/%d/%s", id, end), "{}", http.StatusOK)
		assert.Equal(t, []string{models.PolicyRolloutActive, want}, []string{state(change.Old), state(change.New)})
		assert.Equal(t, fmt.Sprint(id), change.ID)
		call(fmt.Sprintf("/rollouts/%d/%s", id, end), "{}", http.StatusConflict)
	}
}
