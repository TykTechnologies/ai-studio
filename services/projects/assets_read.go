package projects

import (
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// assetNameTables are the tables naming each numeric asset type.
var assetNameTables = map[string]string{
	models.ProjectAssetLLM:            "llms",
	models.ProjectAssetTool:           "tools",
	models.ProjectAssetDatasource:     "datasources",
	models.ProjectAssetMCPServer:      "mcp_servers",
	models.ProjectAssetModelRouter:    "model_routers",
	models.ProjectAssetSemanticRouter: "semantic_routers",
}

// ReadAssets lists the asset sets of several projects at once, by project
// id, each normalized and named as GetAssets names them (a plugin resource
// is named by its id; an asset deleted since keeps an empty name). It
// costs one query for the rows plus one per asset type, whatever the
// number of projects. A project without assets has no entry.
func ReadAssets(db *gorm.DB, projectIDs []uint) (map[uint][]Asset, error) {
	out := map[uint][]Asset{}
	if len(projectIDs) == 0 {
		return out, nil
	}
	var rows []models.ProjectAsset
	if err := db.Where("project_id IN ?", projectIDs).Find(&rows).Error; err != nil {
		return nil, err
	}
	byProject := map[uint][]Asset{}
	ids := map[string][]uint{}
	seenID := map[Asset]bool{}
	for _, r := range rows {
		a := Asset{Type: r.AssetType, ID: r.AssetID}
		byProject[r.ProjectID] = append(byProject[r.ProjectID], a)
		if _, numeric := assetNameTables[r.AssetType]; !numeric || seenID[a] {
			continue
		}
		if n, err := strconv.ParseUint(r.AssetID, 10, 32); err == nil {
			seenID[a] = true
			ids[r.AssetType] = append(ids[r.AssetType], uint(n))
		}
	}
	names := map[Asset]string{}
	for typ, list := range ids {
		var named []struct {
			ID   uint
			Name string
		}
		if err := db.Table(assetNameTables[typ]).Select("id", "name").
			Where("id IN ? AND deleted_at IS NULL", list).Scan(&named).Error; err != nil {
			return nil, err
		}
		for _, n := range named {
			names[Asset{Type: typ, ID: strconv.FormatUint(uint64(n.ID), 10)}] = n.Name
		}
	}
	for pid, assets := range byProject {
		normalized, err := NormalizeAssets(assets)
		if err != nil {
			return nil, err
		}
		for i, a := range normalized {
			if a.Type == models.ProjectAssetPluginResource {
				normalized[i].Name = a.ID
				continue
			}
			normalized[i].Name = names[a]
		}
		out[pid] = normalized
	}
	return out, nil
}
