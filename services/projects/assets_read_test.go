package projects_test

import (
	"strconv"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadAssets(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, models.InitModels(db))

	gpt := models.LLM{Name: "GPT"}
	require.NoError(t, db.Create(&gpt).Error)
	gone := models.LLM{Name: "Gone"}
	require.NoError(t, db.Create(&gone).Error)
	require.NoError(t, db.Delete(&gone).Error)
	wiki := models.Datasource{Name: "Wiki"}
	require.NoError(t, db.Create(&wiki).Error)

	search := models.Tool{Name: "Search"}
	require.NoError(t, db.Create(&search).Error)
	genUI := models.Tool{Name: "Generative UI", RESTAccessDisabled: true, MCPAccessDisabled: true}
	require.NoError(t, db.Create(&genUI).Error)

	id := func(n uint) string { return strconv.FormatUint(uint64(n), 10) }
	rows := []models.ProjectAsset{
		{ProjectID: 1, AssetType: models.ProjectAssetLLM, AssetID: id(gpt.ID)},
		{ProjectID: 1, AssetType: models.ProjectAssetDatasource, AssetID: id(wiki.ID)},
		{ProjectID: 1, AssetType: models.ProjectAssetPluginResource, AssetID: "3:vectors:ns"},
		{ProjectID: 1, AssetType: models.ProjectAssetTool, AssetID: id(search.ID)},
		{ProjectID: 1, AssetType: models.ProjectAssetTool, AssetID: id(genUI.ID)},
		{ProjectID: 2, AssetType: models.ProjectAssetLLM, AssetID: id(gpt.ID)},
		{ProjectID: 2, AssetType: models.ProjectAssetLLM, AssetID: id(gone.ID)},
	}
	require.NoError(t, db.Create(&rows).Error)

	got, err := projects.ReadAssets(db, []uint{1, 2, 3})
	require.NoError(t, err)
	assert.Equal(t, []projects.Asset{
		{Type: models.ProjectAssetDatasource, ID: id(wiki.ID), Name: "Wiki"},
		{Type: models.ProjectAssetLLM, ID: id(gpt.ID), Name: "GPT"},
		{Type: models.ProjectAssetPluginResource, ID: "3:vectors:ns", Name: "3:vectors:ns"},
		{Type: models.ProjectAssetTool, ID: id(search.ID), Name: "Search"},
		{Type: models.ProjectAssetTool, ID: id(genUI.ID), Name: "Generative UI", LeftOut: projects.AssetLeftOutChatOnly},
	}, got[1])
	assert.Equal(t, []projects.Asset{
		{Type: models.ProjectAssetLLM, ID: id(gpt.ID), Name: "GPT"},
		{Type: models.ProjectAssetLLM, ID: id(gone.ID), Name: ""},
	}, got[2], "a deleted asset keeps an empty name")
	assert.NotContains(t, got, uint(3), "a project without assets has no entry")

	none, err := projects.ReadAssets(db, nil)
	require.NoError(t, err)
	assert.Empty(t, none)
}
