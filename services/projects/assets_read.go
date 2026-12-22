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
// is named by its id; an asset deleted since keeps an empty name) and
// marked when member Apps do not get it (LeftOut). It costs one query for
// the rows, one per asset type and one for the marks, whatever the number
// of projects. A project without assets has no entry.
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
	all := make([][]Asset, 0, len(out))
	for _, set := range out {
		all = append(all, set)
	}
	if err := MarkLeftOut(db, all...); err != nil {
		return nil, err
	}
	return out, nil
}

// MarkLeftOut sets LeftOut on the assets of the sets that member Apps do
// not get: chat-only tools. One query at most, whatever the number of sets.
func MarkLeftOut(db *gorm.DB, sets ...[]Asset) error {
	var ids []uint
	for _, set := range sets {
		for _, a := range set {
			if a.Type != models.ProjectAssetTool {
				continue
			}
			if id, err := AssetUintID(a); err == nil {
				ids = append(ids, id)
			}
		}
	}
	chatOnly, err := ChatOnlyTools(db, ids)
	if err != nil {
		return err
	}
	for _, set := range sets {
		for i, a := range set {
			set[i].LeftOut = ""
			if a.Type != models.ProjectAssetTool {
				continue
			}
			if id, err := AssetUintID(a); err == nil && chatOnly[id] {
				set[i].LeftOut = AssetLeftOutChatOnly
			}
		}
	}
	return nil
}

// ChatOnlyTools reports which of the (live) tools an App cannot hold
// (models.Tool.AppGrantable).
func ChatOnlyTools(db *gorm.DB, ids []uint) (map[uint]bool, error) {
	out := map[uint]bool{}
	if len(ids) == 0 {
		return out, nil
	}
	var tools []models.Tool
	if err := db.Select("id", "tool_type", "rest_access_disabled", "mcp_access_disabled").
		Where("id IN ?", ids).Find(&tools).Error; err != nil {
		return nil, err
	}
	for i := range tools {
		if !tools[i].AppGrantable() {
			out[tools[i].ID] = true
		}
	}
	return out, nil
}
