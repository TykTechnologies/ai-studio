package projects_test

import (
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePluginAssetID(t *testing.T) {
	pid, slug, inst, err := projects.ParsePluginAssetID("12:vectors:ns:a:b")
	require.NoError(t, err)
	assert.Equal(t, uint(12), pid)
	assert.Equal(t, "vectors", slug)
	assert.Equal(t, "ns:a:b", inst, "the instance id may contain colons")
	assert.Equal(t, "12:vectors:ns:a:b", projects.PluginAssetID(pid, slug, inst))
	for _, bad := range []string{"", "12", "12:vectors", "12::x", "x:vectors:i", "0:vectors:i", "12:vectors:"} {
		_, _, _, err := projects.ParsePluginAssetID(bad)
		assert.ErrorIs(t, err, projects.ErrValidation, bad)
	}
}

func TestNormalizeAssets(t *testing.T) {
	got, err := projects.NormalizeAssets([]projects.Asset{
		{Type: models.ProjectAssetTool, ID: "3"},
		{Type: models.ProjectAssetLLM, ID: "10", Name: "ignored"},
		{Type: models.ProjectAssetLLM, ID: " 9 "},
		{Type: models.ProjectAssetLLM, ID: "010"},
		{Type: models.ProjectAssetPluginResource, ID: "1:s:b"},
		{Type: models.ProjectAssetPluginResource, ID: "1:s:a"},
	})
	require.NoError(t, err)
	assert.Equal(t, []projects.Asset{
		{Type: models.ProjectAssetLLM, ID: "9"},
		{Type: models.ProjectAssetLLM, ID: "10"},
		{Type: models.ProjectAssetPluginResource, ID: "1:s:a"},
		{Type: models.ProjectAssetPluginResource, ID: "1:s:b"},
		{Type: models.ProjectAssetTool, ID: "3"},
	}, got)

	for _, bad := range [][]projects.Asset{
		{{Type: "widget", ID: "1"}},
		{{Type: models.ProjectAssetLLM, ID: "x"}},
		{{Type: models.ProjectAssetLLM, ID: "0"}},
		{{Type: models.ProjectAssetPluginResource, ID: "nope"}},
	} {
		_, err := projects.NormalizeAssets(bad)
		assert.ErrorIs(t, err, projects.ErrValidation)
	}
	empty, err := projects.NormalizeAssets(nil)
	require.NoError(t, err)
	assert.Empty(t, empty)
}
