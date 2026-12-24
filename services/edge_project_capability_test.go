package services

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Edges serving project Apps that refuse personal keys (TAS-79, DESIGN
// section 9): older edges (no projects_v1) in one list, and edges with
// projects_v1 but without personal_keys_v1 (no full credential sync) in the
// other, so the admin UI can warn about each (midsommar-clean-uise.143).
func TestProjectEdgesRefusingPersonalKeys(t *testing.T) {
	db := setupTestDBForCredentials(t)
	s := NewEdgeService(db)

	edge := func(id, ns, status, caps string) {
		e := &models.EdgeInstance{EdgeID: id, Namespace: ns, Status: status, Version: "v"}
		if caps != "" {
			e.Metadata = map[string]interface{}{models.EdgeMetadataCapabilities: caps}
		}
		require.NoError(t, db.Create(e).Error)
	}
	both := models.EdgeCapabilityProjects + "," + models.EdgeCapabilityPersonalKeys
	edge("eu-old", "eu", models.EdgeStatusConnected, "")
	edge("eu-ondemand", "eu", models.EdgeStatusConnected, models.EdgeCapabilityProjects)
	edge("eu-full", "eu", models.EdgeStatusConnected, both)
	edge("eu-gone", "eu", models.EdgeStatusDisconnected, models.EdgeCapabilityProjects)
	edge("us-ondemand", "us", models.EdgeStatusConnected, models.EdgeCapabilityProjects)

	ids := func(es []OlderProjectEdge) []string {
		out := []string{}
		for _, e := range es {
			out = append(out, e.EdgeID)
		}
		return out
	}

	// No App charged to a project: nothing to warn about.
	older, noPersonal, err := s.ProjectEdgesRefusingPersonalKeys(0)
	require.NoError(t, err)
	assert.Empty(t, older)
	assert.Empty(t, noPersonal)
	assert.NotNil(t, noPersonal, "an empty list, not null")

	project := &models.Project{Name: "P", BudgetCode: "P-1"}
	require.NoError(t, db.Create(project).Error)
	require.NoError(t, db.Create(&models.App{Name: "member", Namespace: "eu", ProjectID: &project.ID}).Error)

	older, noPersonal, err = s.ProjectEdgesRefusingPersonalKeys(project.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-old"}, ids(older))
	assert.Equal(t, []string{"eu-ondemand"}, ids(noPersonal), "projects_v1 without personal_keys_v1; disconnected and other namespaces left out")

	o, err := s.OlderProjectEdges(project.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-old"}, ids(o), "OlderProjectEdges is unchanged")

	edge("eu-types", "eu", models.EdgeStatusConnected, both+","+models.EdgeCapabilityExpectedAgentTypes)
	noTypes, err := s.ProjectEdgesWithoutAgentTypes(project.ID)
	require.NoError(t, err)
	assert.Equal(t, []string{"eu-full", "eu-old", "eu-ondemand"}, ids(noTypes))
	noTypes, err = s.ProjectEdgesWithoutAgentTypes(project.ID + 1)
	require.NoError(t, err)
	assert.Empty(t, noTypes)
	assert.NotNil(t, noTypes, "an empty list, not null")
}
