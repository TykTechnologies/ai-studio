package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/team_budget"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fullTeamBudget is a team budget with no room.
type fullTeamBudget struct{ team_budget.Service }

func (fullTeamBudget) ValidateAllocation(*models.App, *float64, *uint) error {
	return fmt.Errorf("%w: requested 5.00", team_budget.ErrAllocationExceedsPool)
}

// Moving a member App to a team without room is a 400 on the App route, with
// and without plugin resources in the body (two update paths).
func TestUpdateApp_MemberAppTeamWithoutRoom(t *testing.T) {
	api, db := setupTestAPI(t)
	api.service.TeamBudget = fullTeamBudget{api.service.TeamBudget}
	user := &models.User{Email: "move@example.test", Name: "Move", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	g := &models.Group{Name: "Full"}
	require.NoError(t, db.Create(g).Error)
	plugin := &models.Plugin{Name: "res", Command: "/usr/bin/res", HookType: models.HookTypeResourceProvider,
		HookTypes: []string{models.HookTypeResourceProvider}, IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	require.NoError(t, api.service.RegisterPluginResourceTypes(plugin.ID, []models.PluginResourceType{{Slug: "things", Name: "Things"}}))
	budget := 5.0
	app := &models.App{Name: "Coding: Move", UserID: user.ID, MonthlyBudget: &budget, ManagedByProject: true}
	require.NoError(t, db.Create(app).Error)

	for name, extra := range map[string]map[string]any{
		"App only":              {},
		"with plugin resources": {"plugin_resources": []map[string]any{{"plugin_id": plugin.ID, "resource_type_slug": "things", "instance_ids": []string{}}}},
	} {
		t.Run(name, func(t *testing.T) {
			attrs := map[string]any{"team_id": g.ID}
			for k, v := range extra {
				attrs[k] = v
			}
			w := performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/apps/%d", app.ID),
				map[string]any{"data": map[string]any{"type": "app", "attributes": attrs}})
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), team_budget.ErrAllocationExceedsPool.Error())
			var stored models.App
			require.NoError(t, db.First(&stored, app.ID).Error)
			assert.Nil(t, stored.TeamID)
		})
	}
}
