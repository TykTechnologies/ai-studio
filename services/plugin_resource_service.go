package services

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"

	"sync"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/eventbridge"
	"github.com/TykTechnologies/midsommar/v2/pkg/plugin_sdk"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/xeipuuv/gojsonschema"
)

// ErrInvalidSubmissionSchema is returned when a resource type declares a
// submission schema that is not a valid JSON Schema object.
var ErrInvalidSubmissionSchema = errors.New("invalid submission schema")

// ValidateSubmissionSchema checks that a resource type's submission schema is
// either empty or a JSON Schema describing an object. Community submissions
// for the type are validated against it, and the portal renders a form from it.
func ValidateSubmissionSchema(schema string) error {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		return nil
	}
	var doc map[string]interface{}
	if err := json.Unmarshal([]byte(schema), &doc); err != nil {
		return fmt.Errorf("%w: not a JSON object: %v", ErrInvalidSubmissionSchema, err)
	}
	if t, ok := doc["type"]; ok {
		if v, isString := t.(string); !isString || v != "object" {
			return fmt.Errorf("%w: top-level type must be \"object\"", ErrInvalidSubmissionSchema)
		}
	}
	if _, err := gojsonschema.NewSchema(gojsonschema.NewStringLoader(schema)); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidSubmissionSchema, err)
	}
	return nil
}

// ErrInvalidPortalDetailPath is returned when a resource type declares a
// portal detail path that is not a same-origin path.
var ErrInvalidPortalDetailPath = errors.New("invalid portal detail path")

// ValidatePortalDetailPath checks that a resource type's portal detail path is
// either empty or a same-origin path: it must start with a single "/" and
// carry no scheme, so a plugin cannot turn the catalog's link into an
// off-site or javascript: redirect. "{id}" is optional.
func ValidatePortalDetailPath(path string) error {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil
	}
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return fmt.Errorf("%w: must be a same-origin path starting with \"/\"", ErrInvalidPortalDetailPath)
	}
	if strings.Contains(path, "://") || strings.ContainsAny(path, " \t\r\n") {
		return fmt.Errorf("%w: must not contain a scheme or whitespace", ErrInvalidPortalDetailPath)
	}
	return nil
}

// ValidatePayloadAgainstSchema validates a submission payload against a
// resource type's submission schema. An empty schema accepts any payload.
// Returns a single error listing every violation.
func ValidatePayloadAgainstSchema(schema string, payload map[string]interface{}) error {
	schema = strings.TrimSpace(schema)
	if schema == "" {
		return nil
	}
	if payload == nil {
		payload = map[string]interface{}{}
	}
	result, err := gojsonschema.Validate(gojsonschema.NewStringLoader(schema), gojsonschema.NewGoLoader(payload))
	if err != nil {
		return fmt.Errorf("schema validation failed: %v", err)
	}
	if result.Valid() {
		return nil
	}
	msgs := make([]string, 0, len(result.Errors()))
	for _, e := range result.Errors() {
		msgs = append(msgs, e.String())
	}
	return fmt.Errorf("payload does not match the resource type schema: %s", strings.Join(msgs, "; "))
}

// --- Plugin Resource Type Registration ---

// RegisterPluginResourceTypes upserts resource type records for a plugin.
// Called when a plugin is loaded and its manifest/capabilities are parsed.
// After registration, reconciles default group access by fetching instances
// from the plugin and ensuring new ones are assigned to the default group.
//
// The plugin row is loaded so AccessGrantedViaApp can be resolved from its
// hook types when the registration leaves it undeclared; callers that already
// hold the plugin should use RegisterPluginResourceTypesForPlugin.
func (s *Service) RegisterPluginResourceTypes(pluginID uint, registrations []models.PluginResourceType) error {
	var plugin models.Plugin
	if err := s.DB.First(&plugin, pluginID).Error; err != nil {
		return fmt.Errorf("load plugin %d for resource type registration: %w", pluginID, err)
	}
	return s.RegisterPluginResourceTypesForPlugin(&plugin, registrations)
}

// RegisterPluginResourceTypesForPlugin is RegisterPluginResourceTypes for a
// caller that already holds the plugin row. Each registration's
// AccessGrantedViaApp is resolved here (models.ResolveAccessGrantedViaApp)
// from AccessGrantedViaAppDeclared and the plugin's hook types, and stored,
// so every read path sees the effective value without loading the plugin.
func (s *Service) RegisterPluginResourceTypesForPlugin(plugin *models.Plugin, registrations []models.PluginResourceType) error {
	if plugin == nil {
		return errors.New("plugin is required for resource type registration")
	}
	pluginID := plugin.ID
	for _, reg := range registrations {
		if err := ValidateSubmissionSchema(reg.SubmissionSchema); err != nil {
			return fmt.Errorf("resource type %s: %w", reg.Slug, err)
		}
		if err := ValidatePortalDetailPath(reg.PortalDetailPath); err != nil {
			return fmt.Errorf("resource type %s: %w", reg.Slug, err)
		}
	}
	for _, reg := range registrations {
		resolvedAccess := models.ResolveAccessGrantedViaApp(reg.AccessGrantedViaAppDeclared, plugin)
		existing := &models.PluginResourceType{}
		err := existing.GetByPluginAndSlug(s.DB, pluginID, reg.Slug)
		if err != nil {
			// Not found — create
			reg.PluginID = pluginID
			reg.IsActive = true
			reg.AccessGrantedViaApp = resolvedAccess
			reg.PortalDetailPath = strings.TrimSpace(reg.PortalDetailPath)
			reg.DefaultAccess = models.NormalizeDefaultAccess(reg.DefaultAccess)
			if err := reg.Create(s.DB); err != nil {
				return fmt.Errorf("failed to create resource type %s: %w", reg.Slug, err)
			}
		} else {
			// Found — update
			existing.Name = reg.Name
			existing.Description = reg.Description
			existing.Icon = reg.Icon
			existing.HasPrivacyScore = reg.HasPrivacyScore
			existing.SupportsSubmissions = reg.SupportsSubmissions
			existing.SupportsMetadata = reg.SupportsMetadata
			existing.FormComponentTag = reg.FormComponentTag
			existing.FormComponentEntry = reg.FormComponentEntry
			existing.SubmissionSchema = reg.SubmissionSchema
			existing.AccessGrantedViaAppDeclared = reg.AccessGrantedViaAppDeclared
			existing.AccessGrantedViaApp = resolvedAccess
			existing.PortalDetailPath = strings.TrimSpace(reg.PortalDetailPath)
			existing.DefaultAccess = models.NormalizeDefaultAccess(reg.DefaultAccess)
			existing.IsActive = true
			if err := existing.Update(s.DB); err != nil {
				return fmt.Errorf("failed to update resource type %s: %w", reg.Slug, err)
			}
		}
	}

	// Reconcile default group access for all registered types.
	// This runs at plugin load time so new instances are immediately visible.
	if s.AIStudioPluginManager != nil {
		for _, reg := range registrations {
			prt := &models.PluginResourceType{}
			if err := prt.GetByPluginAndSlug(s.DB, pluginID, reg.Slug); err != nil {
				continue
			}
			if !autoGrantsDefaultGroup(prt) {
				continue
			}
			instances, err := s.AIStudioPluginManager.ListResourceInstances(pluginID, reg.Slug)
			if err != nil {
				continue
			}
			var activeIDs []string
			for _, inst := range instances {
				if inst.IsActive {
					activeIDs = append(activeIDs, inst.Id)
				}
			}
			if err := s.EnsureDefaultGroupAccess(prt.ID, activeIDs); err != nil {
				log.Printf("Warning: failed to ensure default group access for %s: %v", reg.Slug, err)
			}
		}
	}

	return nil
}

// DeactivatePluginResourceTypes marks all resource types for a plugin as inactive.
// Called when a plugin is unloaded.
func (s *Service) DeactivatePluginResourceTypes(pluginID uint) error {
	return s.DB.Model(&models.PluginResourceType{}).
		Where("plugin_id = ?", pluginID).
		Update("is_active", false).Error
}

// DeactivatePluginResourceTypesExcept marks every active resource type of a
// plugin as inactive except those whose slug is in keepSlugs. Used when a
// plugin re-registers its types at runtime and some were removed. Returns the
// number of types deactivated.
func (s *Service) DeactivatePluginResourceTypesExcept(pluginID uint, keepSlugs []string) (int64, error) {
	q := s.DB.Model(&models.PluginResourceType{}).
		Where("plugin_id = ? AND is_active = ?", pluginID, true)
	if len(keepSlugs) > 0 {
		q = q.Where("slug NOT IN ?", keepSlugs)
	}
	res := q.Update("is_active", false)
	return res.RowsAffected, res.Error
}

// GetPluginResourceTypes returns all active resource types across all plugins.
func (s *Service) GetPluginResourceTypes() ([]models.PluginResourceType, error) {
	var types models.PluginResourceTypes
	if err := types.GetAllActive(s.DB); err != nil {
		return nil, err
	}
	return types, nil
}

// GetSubmittablePluginResourceTypes returns the active resource types that
// accept community submissions (portal submission form).
func (s *Service) GetSubmittablePluginResourceTypes() ([]models.PluginResourceType, error) {
	var types models.PluginResourceTypes
	if err := types.GetAllSubmittable(s.DB); err != nil {
		return nil, err
	}
	return types, nil
}

// GetPluginResourceTypeByID returns a resource type by its ID.
func (s *Service) GetPluginResourceTypeByID(id uint) (*models.PluginResourceType, error) {
	prt := &models.PluginResourceType{}
	if err := prt.Get(s.DB, id); err != nil {
		return nil, err
	}
	return prt, nil
}

// GetPluginResourceTypeByPluginAndSlug returns a resource type by plugin ID and slug.
func (s *Service) GetPluginResourceTypeByPluginAndSlug(pluginID uint, slug string) (*models.PluginResourceType, error) {
	prt := &models.PluginResourceType{}
	if err := prt.GetByPluginAndSlug(s.DB, pluginID, slug); err != nil {
		return nil, err
	}
	return prt, nil
}

// PluginResourceTypeKey identifies a resource type by plugin ID and slug.
type PluginResourceTypeKey struct {
	PluginID uint
	Slug     string
}

// GetPluginResourceTypesBatch fetches multiple resource types in a single query.
// Returns a map keyed by (PluginID, Slug) for O(1) lookup.
func (s *Service) GetPluginResourceTypesBatch(keys []PluginResourceTypeKey) (map[PluginResourceTypeKey]*models.PluginResourceType, error) {
	if len(keys) == 0 {
		return make(map[PluginResourceTypeKey]*models.PluginResourceType), nil
	}

	// Build OR conditions: (plugin_id = ? AND slug = ?) OR ...
	var types []models.PluginResourceType
	query := s.DB
	for i, k := range keys {
		cond := s.DB.Where("plugin_id = ? AND slug = ?", k.PluginID, k.Slug)
		if i == 0 {
			query = query.Where(cond)
		} else {
			query = query.Or(cond)
		}
	}
	if err := query.Find(&types).Error; err != nil {
		return nil, fmt.Errorf("failed to batch-fetch plugin resource types: %w", err)
	}

	result := make(map[PluginResourceTypeKey]*models.PluginResourceType, len(types))
	for i := range types {
		key := PluginResourceTypeKey{PluginID: types[i].PluginID, Slug: types[i].Slug}
		result[key] = &types[i]
	}
	return result, nil
}

// --- App ↔ Plugin Resource Associations ---

// SetAppPluginResources replaces all plugin resource associations for an app
// and a given resource type. This is a full replace (delete old, insert new).
// Unless opts name a full administrator (WithCapabilityActor), a change
// clears the App's attested guardrail capability.
func (s *Service) SetAppPluginResources(appID, resourceTypeID uint, instanceIDs []string, opts ...AppOption) error {
	_, err := s.SetAppPluginResourcesReportingReset(appID, resourceTypeID, instanceIDs, opts...)
	return err
}

// SetAppPluginResourcesReportingReset is SetAppPluginResources, reporting
// whether it cleared the App's guardrail capability visibly.
func (s *Service) SetAppPluginResourcesReportingReset(appID, resourceTypeID uint, instanceIDs []string, opts ...AppOption) (bool, error) {
	o := resolveAppOptions(opts)
	if err := s.refuseMemberAppSetChange(appID, o, func() ([]string, error) {
		var bound []string
		err := s.DB.Model(&models.AppPluginResource{}).Where("app_id = ? AND plugin_resource_type_id = ?", appID, resourceTypeID).
			Pluck("instance_id", &bound).Error
		return bound, err
	}, instanceIDs); err != nil {
		return false, err
	}

	// Build a map of instance details from plugin RPC (best-effort), before
	// the transaction: a plugin may take its time, or call Studio back.
	// Removing every instance needs none, nor the type to still exist.
	var instanceDetails map[string]instanceDetail
	if len(instanceIDs) > 0 {
		// Look up the resource type to get plugin ID for instance detail lookup
		prt, err := s.GetPluginResourceTypeByID(resourceTypeID)
		if err != nil {
			return false, fmt.Errorf("failed to get resource type %d: %w", resourceTypeID, err)
		}
		instanceDetails = s.fetchInstanceDetails(prt.PluginID, prt.Slug, instanceIDs)
	}

	return s.guardCapabilityDrift(appID, o, func(tx *gorm.DB) error {
		return setAppPluginResources(tx, appID, resourceTypeID, instanceIDs, instanceDetails)
	})
}

func setAppPluginResources(tx *gorm.DB, appID, resourceTypeID uint, instanceIDs []string, instanceDetails map[string]instanceDetail) error {
	// Delete existing associations for this app+type
	if err := models.DeleteAppPluginResourcesByType(tx, appID, resourceTypeID); err != nil {
		return fmt.Errorf("failed to clear app plugin resources: %w", err)
	}

	// Insert new associations with cached instance details
	for _, instanceID := range instanceIDs {
		apr := &models.AppPluginResource{
			AppID:                appID,
			PluginResourceTypeID: resourceTypeID,
			InstanceID:           instanceID,
		}
		if detail, ok := instanceDetails[instanceID]; ok {
			apr.InstanceName = detail.Name
			apr.InstancePrivacyScore = detail.PrivacyScore
			apr.InstanceMetadata = detail.Metadata
		}
		if err := tx.Create(apr).Error; err != nil {
			return fmt.Errorf("failed to create app plugin resource association: %w", err)
		}
	}
	return nil
}

// instanceDetail holds cached instance information from the plugin
type instanceDetail struct {
	Name         string
	PrivacyScore int
	Metadata     []byte
	// AccessGrantedViaApp is the instance's override of its type's value;
	// nil inherits the type.
	AccessGrantedViaApp *bool
}

// fetchInstanceDetails calls the plugin's ListResourceInstances RPC to get
// instance details for caching. Returns a map of instanceID -> details.
// Best-effort: returns an empty map if the plugin manager is not available.
func (s *Service) fetchInstanceDetails(pluginID uint, slug string, instanceIDs []string) map[string]instanceDetail {
	details := make(map[string]instanceDetail)

	if s.AIStudioPluginManager == nil {
		return details
	}

	// Call ListResourceInstances via plugin RPC
	instances, err := s.AIStudioPluginManager.ListResourceInstances(pluginID, slug)
	if err != nil {
		return details
	}

	// Build lookup map
	for _, inst := range instances {
		details[inst.Id] = instanceDetail{
			Name:                inst.Name,
			PrivacyScore:        int(inst.PrivacyScore),
			Metadata:            inst.Metadata,
			AccessGrantedViaApp: inst.AccessGrantedViaApp,
		}
	}
	return details
}

// GetAppPluginResources returns all plugin resource associations for an app.
func (s *Service) GetAppPluginResources(appID uint) ([]models.AppPluginResource, error) {
	var aprs models.AppPluginResources
	if err := aprs.GetByApp(s.DB, appID); err != nil {
		return nil, err
	}
	return aprs, nil
}

// ClearAppPluginResources removes all plugin resource associations for an app.
func (s *Service) ClearAppPluginResources(appID uint) error {
	return s.DB.Transaction(func(tx *gorm.DB) error {
		if _, err := lockApp(tx, appID); err != nil {
			return err
		}
		var held int64
		if err := tx.Model(&models.AppPluginResource{}).Where("app_id = ?", appID).Count(&held).Error; err != nil || held == 0 {
			return err
		}
		if err := models.DeleteAppPluginResources(tx, appID); err != nil {
			return err
		}
		return models.TouchApps(tx, appID)
	})
}

// --- Group ↔ Plugin Resource Access Control ---

// SetGroupPluginResources replaces all plugin resource access entries for a group
// and a given resource type.
func (s *Service) SetGroupPluginResources(groupID, resourceTypeID uint, instanceIDs []string) error {
	// Delete existing entries for this group+type
	if err := models.DeleteGroupPluginResourcesByType(s.DB, groupID, resourceTypeID); err != nil {
		return fmt.Errorf("failed to clear group plugin resources: %w", err)
	}

	// Insert new entries
	for _, instanceID := range instanceIDs {
		gpr := &models.GroupPluginResource{
			GroupID:              groupID,
			PluginResourceTypeID: resourceTypeID,
			InstanceID:           instanceID,
		}
		if err := s.DB.Create(gpr).Error; err != nil {
			return fmt.Errorf("failed to create group plugin resource entry: %w", err)
		}
	}
	return nil
}

// GroupPluginResourceUpdate represents a single resource type update for a group.
type GroupPluginResourceUpdate struct {
	ResourceTypeID uint
	InstanceIDs    []string
}

// SetGroupPluginResourcesBatch atomically replaces plugin resource access entries
// for a group across multiple resource types in a single transaction.
func (s *Service) SetGroupPluginResourcesBatch(groupID uint, updates []GroupPluginResourceUpdate) error {
	tx := s.DB.Begin()
	if tx.Error != nil {
		return fmt.Errorf("failed to start transaction: %w", tx.Error)
	}

	for _, u := range updates {
		if err := models.DeleteGroupPluginResourcesByType(tx, groupID, u.ResourceTypeID); err != nil {
			tx.Rollback()
			return fmt.Errorf("failed to clear group plugin resources for type %d: %w", u.ResourceTypeID, err)
		}
		for _, instanceID := range u.InstanceIDs {
			gpr := &models.GroupPluginResource{
				GroupID:              groupID,
				PluginResourceTypeID: u.ResourceTypeID,
				InstanceID:           instanceID,
			}
			if err := tx.Create(gpr).Error; err != nil {
				tx.Rollback()
				return fmt.Errorf("failed to create group plugin resource entry: %w", err)
			}
		}
	}

	if err := tx.Commit().Error; err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	return nil
}

// GetGroupPluginResources returns all plugin resource access entries for a group.
func (s *Service) GetGroupPluginResources(groupID uint) ([]models.GroupPluginResource, error) {
	var gprs models.GroupPluginResources
	if err := gprs.GetByGroup(s.DB, groupID); err != nil {
		return nil, err
	}
	return gprs, nil
}

// GetAccessiblePluginResourceInstances returns instance IDs accessible to a user
// for a given resource type, by joining through their group memberships.
func (s *Service) GetAccessiblePluginResourceInstances(userID, resourceTypeID uint) ([]string, error) {
	return models.GetAccessiblePluginResourceInstanceIDs(s.DB, userID, resourceTypeID)
}

// GetAllAccessiblePluginResources returns all plugin resource access entries for a user.
func (s *Service) GetAllAccessiblePluginResources(userID uint) ([]models.GroupPluginResource, error) {
	return models.GetAllAccessiblePluginResources(s.DB, userID)
}

// EnsureDefaultGroupAccess checks all instances reported by the plugin and ensures
// any new instances are automatically assigned to the default group. This mirrors the
// built-in resource pattern where new LLMs/Datasources/Tools are added to the default
// catalogue so they're immediately visible to all users.
//
// Called at registration and when a plugin reports an instance changed, for
// types that grant the Default group automatically (autoGrantsDefaultGroup),
// so plugins need not manage group assignments themselves.
func (s *Service) EnsureDefaultGroupAccess(resourceTypeID uint, instanceIDs []string) error {
	// Find the default group
	defaultGroup := &models.Group{}
	if err := s.DB.Where("name = ?", models.DefaultGroupName).First(defaultGroup).Error; err != nil {
		// No default group — nothing to do
		return nil
	}

	// Get currently assigned instance IDs for this type in the default group
	var existing models.GroupPluginResources
	if err := existing.GetByGroupAndType(s.DB, defaultGroup.ID, resourceTypeID); err != nil {
		return nil
	}

	existingSet := make(map[string]bool)
	for _, gpr := range existing {
		existingSet[gpr.InstanceID] = true
	}

	// Add any new instances that aren't already in the default group
	for _, id := range instanceIDs {
		if existingSet[id] {
			continue
		}
		gpr := &models.GroupPluginResource{
			GroupID:              defaultGroup.ID,
			PluginResourceTypeID: resourceTypeID,
			InstanceID:           id,
		}
		if err := s.DB.Create(gpr).Error; err != nil {
			// Log but don't fail — this is best-effort
			continue
		}
	}
	return nil
}

// SubscribeResourceInstanceChanges registers an event handler that refreshes
// denormalized instance data in app_plugin_resources when a plugin notifies
// that an instance has changed. This keeps cached names, privacy scores, and
// metadata consistent with the plugin's source of truth.
//
// Call this after SetEventBus to activate the subscription.
func (s *Service) SubscribeResourceInstanceChanges(bus eventbridge.Bus) {
	if bus == nil {
		return
	}

	bus.Subscribe(plugin_sdk.ResourceInstanceChangedEvent, func(evt eventbridge.Event) {
		// The replica where the plugin published it refreshes the rows; a
		// relayed copy would repeat the RPC and the writes.
		if evt.RelayedFrom != "" {
			return
		}
		var payload struct {
			ResourceTypeSlug string `json:"resource_type_slug"`
			InstanceID       string `json:"instance_id"`
		}
		if err := json.Unmarshal(evt.Payload, &payload); err != nil {
			log.Printf("Warning: failed to parse instance_changed event payload: %v", err)
			return
		}

		if payload.ResourceTypeSlug == "" || payload.InstanceID == "" {
			return
		}

		s.refreshInstanceDetails(payload.ResourceTypeSlug, payload.InstanceID)
	})

	log.Printf("Subscribed to %s events for denormalized data refresh", plugin_sdk.ResourceInstanceChangedEvent)
}

// refreshInstanceDetails fetches updated instance details from the plugin and
// updates all AppPluginResource rows that reference the given instance. A new
// or re-activated instance of a type that grants the Default group
// automatically joins it here, rather than at the next plugin load.
//
// The event names only the type slug, which two plugins may share, so every
// active type with that slug is checked; only the plugin that owns the
// instance reports it.
func (s *Service) refreshInstanceDetails(resourceTypeSlug, instanceID string) {
	if s.AIStudioPluginManager == nil {
		return
	}
	var types []models.PluginResourceType
	if err := s.DB.Where("slug = ? AND is_active = ?", resourceTypeSlug, true).Find(&types).Error; err != nil || len(types) == 0 {
		return // Unknown type, nothing to refresh
	}
	for i := range types {
		if s.refreshInstanceOfType(&types[i], instanceID) {
			return
		}
	}
	log.Printf("Warning: instance %s not found in plugin response during refresh", instanceID)
}

// refreshInstanceOfType is refreshInstanceDetails for one resource type. It
// reports whether the type's plugin knows the instance.
func (s *Service) refreshInstanceOfType(prt *models.PluginResourceType, instanceID string) bool {
	instances, err := s.AIStudioPluginManager.ListResourceInstances(prt.PluginID, prt.Slug)
	if err != nil {
		log.Printf("Warning: failed to fetch instances for refresh (plugin %d, type %s): %v", prt.PluginID, prt.Slug, err)
		return false
	}
	for _, inst := range instances {
		if inst.Id != instanceID {
			continue
		}

		if inst.IsActive && autoGrantsDefaultGroup(prt) {
			if err := s.EnsureDefaultGroupAccess(prt.ID, []string{instanceID}); err != nil {
				log.Printf("Warning: failed to ensure default group access for instance %s: %v", instanceID, err)
			}
		}

		// Update all AppPluginResource rows that reference this instance
		updated, err := s.updateAppInstanceDetails(prt.ID, inst)
		if err != nil {
			log.Printf("Warning: failed to refresh instance %s details: %v", instanceID, err)
		} else if updated > 0 {
			log.Printf("Refreshed denormalized data for instance %s (%d rows updated)", instanceID, updated)
		}
		return true
	}
	return false
}

// updateAppInstanceDetails writes an instance's details to the Apps that hold
// it with others, and moves the updated_at of those Apps: edges get the
// details with the App. It returns how many it changed.
func (s *Service) updateAppInstanceDetails(typeID uint, inst *pb.ResourceInstanceProto) (updated int, err error) {
	err = s.DB.Transaction(func(tx *gorm.DB) error {
		var rows []models.AppPluginResource
		if err := tx.Where("plugin_resource_type_id = ? AND instance_id = ?", typeID, inst.Id).Find(&rows).Error; err != nil {
			return err
		}
		var apps []uint
		for _, r := range rows {
			if r.InstanceName != inst.Name || r.InstancePrivacyScore != int(inst.PrivacyScore) || !bytes.Equal(r.InstanceMetadata, inst.Metadata) {
				apps = append(apps, r.AppID)
			}
		}
		if len(apps) == 0 {
			return nil
		}
		// The Apps before their grants, as every App edit does it (lockApp).
		if err := models.LockApps(tx, apps); err != nil {
			return err
		}
		if err := tx.Model(&models.AppPluginResource{}).
			Where("plugin_resource_type_id = ? AND instance_id = ?", typeID, inst.Id).
			Updates(map[string]interface{}{
				"instance_name":          inst.Name,
				"instance_privacy_score": int(inst.PrivacyScore),
				"instance_metadata":      inst.Metadata,
			}).Error; err != nil {
			return err
		}
		updated = len(apps)
		return models.TouchApps(tx, apps...)
	})
	return updated, err
}

// AccessiblePluginResourceType is one plugin resource type with the active
// instances a user may use.
type AccessiblePluginResourceType struct {
	Type      models.PluginResourceType
	Instances []*pb.ResourceInstanceProto
}

// AccessiblePluginResourceInstances is the one visibility rule for plugin
// resources in the portal, shared by GET /common/accessible-plugin-resources
// (the AppBuilder) and the portal catalog: every active resource type with
// its active instances, all of them when seeAll is set (callers who manage
// teams), otherwise only the instances granted to the user's teams. `only`
// restricts the lookup to one type. Each type is one RPC to its plugin, run
// concurrently; a type whose plugin cannot be reached is returned with no
// instances. Nil is returned when nothing is registered or the plugin
// manager is not running.
func (s *Service) AccessiblePluginResourceInstances(userID uint, seeAll bool, only *PluginResourceTypeKey) ([]AccessiblePluginResourceType, error) {
	if s.AIStudioPluginManager == nil {
		return nil, nil
	}
	types, err := s.GetPluginResourceTypes()
	if err != nil || len(types) == 0 {
		return nil, err
	}
	if only != nil {
		filtered := types[:0]
		for _, rt := range types {
			if rt.PluginID == only.PluginID && rt.Slug == only.Slug {
				filtered = append(filtered, rt)
			}
		}
		types = filtered
	}

	var accessibleByType map[uint]map[string]bool
	if !seeAll {
		allAccessible, err := s.GetAllAccessiblePluginResources(userID)
		if err != nil {
			// Fail closed: an unknown grant set means no plugin resources.
			return nil, err
		}
		accessibleByType = make(map[uint]map[string]bool)
		for _, gpr := range allAccessible {
			if accessibleByType[gpr.PluginResourceTypeID] == nil {
				accessibleByType[gpr.PluginResourceTypeID] = make(map[string]bool)
			}
			accessibleByType[gpr.PluginResourceTypeID][gpr.InstanceID] = true
		}
	}

	result := make([]AccessiblePluginResourceType, len(types))
	var wg sync.WaitGroup
	for i, rt := range types {
		result[i].Type = rt
		wg.Add(1)
		go func(idx int, rt models.PluginResourceType) {
			defer wg.Done()
			protoInstances, err := s.AIStudioPluginManager.ListResourceInstances(rt.PluginID, rt.Slug)
			if err != nil {
				return
			}
			accessibleSet := accessibleByType[rt.ID] // nil when seeAll
			instances := make([]*pb.ResourceInstanceProto, 0, len(protoInstances))
			for _, inst := range protoInstances {
				if !inst.IsActive {
					continue
				}
				if accessibleByType != nil && !accessibleSet[inst.Id] {
					continue
				}
				instances = append(instances, inst)
			}
			result[idx].Instances = instances
		}(i, rt)
	}
	wg.Wait()
	return result, nil
}
