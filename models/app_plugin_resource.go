package models

import (
	"slices"

	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// AppPluginResource is the join table that associates Apps with plugin resource instances.
// This is the extensible equivalent of the hardcoded app_llms, app_datasources, app_tools tables.
type AppPluginResource struct {
	gorm.Model
	ID                   uint   `json:"id" gorm:"primaryKey"`
	AppID                uint   `json:"app_id" gorm:"uniqueIndex:idx_apr_unique;index:idx_apr_app"`
	PluginResourceTypeID uint   `json:"plugin_resource_type_id" gorm:"uniqueIndex:idx_apr_unique"`
	InstanceID           string `json:"instance_id" gorm:"size:255;uniqueIndex:idx_apr_unique"`

	// Denormalized instance details (cached at bind time, refreshed on instance change)
	InstanceName         string `json:"instance_name" gorm:"size:255"`
	InstancePrivacyScore int    `json:"instance_privacy_score" gorm:"default:0"`
	InstanceMetadata     []byte `json:"instance_metadata"`

	// Relationships
	App                *App                `json:"app,omitempty" gorm:"foreignKey:AppID"`
	PluginResourceType *PluginResourceType `json:"plugin_resource_type,omitempty" gorm:"foreignKey:PluginResourceTypeID"`
}

type AppPluginResources []AppPluginResource

func (AppPluginResource) TableName() string {
	return "app_plugin_resources"
}

// GetByApp returns all plugin resource associations for an app
func (aprs *AppPluginResources) GetByApp(db *gorm.DB, appID uint) error {
	return db.Where("app_id = ?", appID).
		Preload("PluginResourceType").
		Find(aprs).Error
}

// DeleteByAppAndType removes all associations for an app and resource type
func DeleteAppPluginResourcesByType(db *gorm.DB, appID, resourceTypeID uint) error {
	return db.Unscoped().Where("app_id = ? AND plugin_resource_type_id = ?", appID, resourceTypeID).
		Delete(&AppPluginResource{}).Error
}

// DeleteByApp removes all plugin resource associations for an app
func DeleteAppPluginResources(db *gorm.DB, appID uint) error {
	return db.Unscoped().Where("app_id = ?", appID).Delete(&AppPluginResource{}).Error
}

// LoadAppPluginResources sets PluginResources, with their types, on every App.
// They are in a fixed order, as an edge stores an App again when its encoding
// changes.
func LoadAppPluginResources(db *gorm.DB, apps ...*App) error {
	for chunk := range slices.Chunk(apps, IDsPerQuery) {
		ids := make([]uint, len(chunk))
		for i, a := range chunk {
			ids[i] = a.ID
		}
		var rows []AppPluginResource
		if err := db.Where("app_id IN ?", ids).Preload("PluginResourceType").Order("id").Find(&rows).Error; err != nil {
			return err
		}
		byApp := map[uint][]AppPluginResource{}
		for _, r := range rows {
			byApp[r.AppID] = append(byApp[r.AppID], r)
		}
		for _, a := range chunk {
			a.PluginResources, a.PluginResourcesLoaded = byApp[a.ID], true
		}
	}
	return nil
}
