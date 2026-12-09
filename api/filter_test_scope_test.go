package api

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// The filter Test endpoint's input is the caller's, so its script scope
// comes from the saved filter (E-M1): its Workspace, with the highest
// privacy score among the LLMs it guards as the floor. An unsaved script
// runs in the Default Workspace.
func TestFilterTestScope(t *testing.T) {
	api, db := setupTestAPI(t)
	def, err := models.EnsureDefaultWorkspace(db)
	require.NoError(t, err)
	ws := &models.Workspace{Name: "team-a"}
	require.NoError(t, db.Create(ws).Error)

	f := &models.Filter{Name: "f", Kind: models.FilterKindScript, Script: []byte("x"), WorkspaceID: ws.ID}
	require.NoError(t, db.Create(f).Error)
	for i, score := range []int{40, 70} {
		l := &models.LLM{Name: []string{"low", "high"}[i], Vendor: models.OPENAI, PrivacyScore: score}
		require.NoError(t, db.Create(l).Error)
		require.NoError(t, db.Model(l).Association("Filters").Append(f))
	}

	s, err := api.filterTestScope(f.ID)
	require.NoError(t, err)
	require.Equal(t, f.ID, s.FilterID)
	require.Equal(t, ws.ID, s.WorkspaceID)
	require.Equal(t, def.ID, s.DefaultWorkspaceID)
	require.Equal(t, 70, s.MinPrivacyScore)
	require.Zero(t, s.RequestLLMID)

	unsaved, err := api.filterTestScope(0)
	require.NoError(t, err)
	require.Equal(t, def.ID, unsaved.WorkspaceID)
	require.Zero(t, unsaved.MinPrivacyScore)

	lone := &models.Filter{Name: "lone", Kind: models.FilterKindScript, Script: []byte("x")}
	require.NoError(t, db.Create(lone).Error)
	s, err = api.filterTestScope(lone.ID)
	require.NoError(t, err)
	require.Equal(t, def.ID, s.WorkspaceID, "a filter with no workspace is in the Default one")
	require.Zero(t, s.MinPrivacyScore)
}
