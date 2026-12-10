package services

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/pkg/ociplugins"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/rs/zerolog/log"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PluginService implements plugin management for AI Studio
type PluginService struct {
	sourcePolicyHolder
	db               *gorm.DB
	ociClient        *ociplugins.OCIPluginClient
	pluginManager    *AIStudioPluginManager // For loading plugins to get config schemas
	permissionSync   pluginPermissionSyncer // Keeps the RBAC catalogue in step with the plugins table
}

// SetPermissionSync installs the callback that registers or removes a
// plugin's permission resource after create, update and delete.
func (s *PluginService) SetPermissionSync(fn pluginPermissionSyncer) {
	s.permissionSync = fn
}

func (s *PluginService) syncPermissions(plugin *models.Plugin, removed bool) {
	if s.permissionSync != nil && plugin != nil {
		s.permissionSync(plugin, removed)
	}
}

// NewPluginService creates a new plugin service
func NewPluginService(db *gorm.DB) *PluginService {
	return &PluginService{
		db: db,
	}
}

// SetSecurityService sets the enterprise security service for OCI signature verification
func (s *PluginService) SetSecurityService(service ociplugins.SecurityService) {
	if s.ociClient != nil {
		s.ociClient.SetSecurityService(service)
	}
}

// SetPluginManager sets the AI Studio plugin manager (to avoid circular dependency)
func (s *PluginService) SetPluginManager(pluginManager *AIStudioPluginManager) {
	s.pluginManager = pluginManager
}

// NewPluginServiceWithOCI creates a new plugin service with OCI support
func NewPluginServiceWithOCI(db *gorm.DB, ociConfig *ociplugins.OCIConfig) (*PluginService, error) {
	var ociClient *ociplugins.OCIPluginClient
	var err error

	if ociConfig != nil {
		ociClient, err = ociplugins.NewOCIPluginClient(ociConfig)
		if err != nil {
			return nil, fmt.Errorf("failed to create OCI plugin client: %w", err)
		}
	}

	return &PluginService{
		db:        db,
		ociClient: ociClient,
	}, nil
}

// Plugin request/response structures (adapted from microgateway)
type CreatePluginRequest struct {
	Name            string                 `json:"name" binding:"required"`
	Description     string                 `json:"description"`
	Command         string                 `json:"command" binding:"required"`
	Checksum        string                 `json:"checksum"` // Optional
	Config          map[string]interface{} `json:"config"`
	HookType        string                 `json:"hook_type"` // Optional - will be populated from manifest
	HookTypes       []string               `json:"hook_types"`
	HookTypesCustomized bool               `json:"hook_types_customized"`
	IsActive        bool                   `json:"is_active"`
	Namespace       string                 `json:"namespace,omitempty"`
	OCIReference    string                 `json:"oci_reference,omitempty"` // OCI artifact reference
	LoadImmediately bool                   `json:"load_immediately,omitempty"` // Auto-load AI Studio plugins
	// AllowInternalHost is the admin-only "Allow internal host" switch: the
	// plugin's own hosts (OCI registry, grpc:// host) may be internal. The
	// API refuses it from a non-admin.
	AllowInternalHost bool `json:"allow_internal_host"`
}

type UpdatePluginRequest struct {
	Name                *string                `json:"name"`
	Description         *string                `json:"description"`
	Command             *string                `json:"command"`
	Checksum            *string                `json:"checksum"`
	Config              map[string]interface{} `json:"config"`
	HookType            *string                `json:"hook_type"`
	HookTypes           []string               `json:"hook_types"`
	HookTypesCustomized *bool                  `json:"hook_types_customized"`
	IsActive            *bool                  `json:"is_active"`
	Namespace           *string                `json:"namespace"`
	OCIReference        *string                `json:"oci_reference"`
	LoadImmediately     *bool                  `json:"load_immediately,omitempty"` // Auto-load AI Studio plugins
	// AllowInternalHost: absent keeps the stored switch (admin-only).
	AllowInternalHost *bool `json:"allow_internal_host"`
}

// PluginServiceInterface defines the interface for plugin operations (adapted from microgateway)
type PluginServiceInterface interface {
	// CRUD operations
	CreatePlugin(req *CreatePluginRequest) (*models.Plugin, error)
	GetPlugin(id uint) (*models.Plugin, error)
	ListPlugins(page, limit int, hookType string, isActive bool) ([]models.Plugin, int64, error)
	ListAllPlugins(page, limit int, hookType string) ([]models.Plugin, int64, error)
	UpdatePlugin(id uint, req *UpdatePluginRequest) (*models.Plugin, error)
	DeletePlugin(id uint) error
	
	// LLM associations
	GetPluginsForLLM(llmID uint) ([]models.Plugin, error)
	UpdateLLMPlugins(llmID uint, pluginIDs []uint) error
	GetLLMPluginConfig(llmID, pluginID uint) (map[string]interface{}, error)
	
	// Validation and utilities
	TestPlugin(pluginID uint, testData interface{}) (interface{}, error)
}

// CreatePlugin creates a new plugin (adapted from microgateway)
func (s *PluginService) CreatePlugin(req *CreatePluginRequest) (*models.Plugin, error) {
	// Validate required fields
	if strings.TrimSpace(req.Name) == "" {
		return nil, fmt.Errorf("plugin name cannot be empty")
	}
	if strings.TrimSpace(req.Command) == "" {
		return nil, fmt.Errorf("plugin command cannot be empty")
	}

	// Security validation for plugin command
	if err := s.validatePluginCommandWith(req.Command, netguard.CommandExemption(req.AllowInternalHost, req.Command)); err != nil {
		return nil, err
	}

	// Hook type is optional during creation - will be populated from manifest
	// If provided, validate it
	hookType := req.HookType
	if hookType == "" {
		// Default to "pending" - will be updated from manifest via validate-and-load
		hookType = "pending"
	} else if !models.IsValidHookType(hookType) {
		return nil, fmt.Errorf("invalid hook type: %s - must be one of: %v", hookType, models.GetValidHookTypes())
	}

	// Hook types from request (if customized)
	hookTypes := req.HookTypes
	if len(hookTypes) == 0 && hookType != "pending" {
		hookTypes = []string{hookType}
	}

	plugin := &models.Plugin{
		Name:                req.Name,
		Description:         req.Description,
		Command:             req.Command,
		Checksum:            req.Checksum,
		Config:              req.Config,
		HookType:            hookType,
		HookTypes:           hookTypes,
		HookTypesCustomized: req.HookTypesCustomized,
		IsActive:            req.IsActive,
		Namespace:           req.Namespace,
		OCIReference:        req.OCIReference,
		Manifest:            make(map[string]interface{}),
		AllowInternalHost:   req.AllowInternalHost,
	}

	if err := plugin.Create(s.db); err != nil {
		return nil, fmt.Errorf("failed to create plugin: %w", err)
	}
	s.syncPermissions(plugin, false)

	return plugin, nil
}

// GetPlugin retrieves a plugin by ID (adapted from microgateway)
func (s *PluginService) GetPlugin(id uint) (*models.Plugin, error) {
	plugin := models.NewPlugin()
	if err := plugin.Get(s.db, id); err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("plugin not found: %d", id)
		}
		return nil, fmt.Errorf("failed to get plugin: %w", err)
	}

	return plugin, nil
}

// ListPlugins lists plugins with pagination and filtering (adapted from microgateway)
func (s *PluginService) ListPlugins(page, limit int, hookType string, isActive bool, namespace string) ([]models.Plugin, int64, error) {
	var plugins models.Plugins
	totalCount, _, err := plugins.ListWithPagination(s.db, limit, page, false, hookType, isActive, namespace)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list plugins: %w", err)
	}

	return []models.Plugin(plugins), totalCount, nil
}

// ListAllPlugins lists all plugins (both active and inactive) with pagination and filtering
func (s *PluginService) ListAllPlugins(page, limit int, hookType string, namespace string) ([]models.Plugin, int64, error) {
	var plugins models.Plugins
	totalCount, _, err := plugins.ListAllWithPagination(s.db, limit, page, false, hookType, namespace)
	if err != nil {
		return nil, 0, fmt.Errorf("failed to list all plugins: %w", err)
	}

	return []models.Plugin(plugins), totalCount, nil
}

// UpdateHostCheckExemption is the exemption a plugin update checks command's
// hosts with. A command left as stored was accepted when it was saved, so
// its hosts are not checked again: turning the "Allow internal host" switch
// off must save, and the plugin is then refused when it is loaded or dialled
// (fail closed), not at the edit (w4e.5). A new command is checked with the
// switch as it will be stored.
func UpdateHostCheckExemption(allowInternalHost bool, stored, command string) netguard.Exemption {
	return netguard.CommandExemption(allowInternalHost || command == stored, command)
}

// PluginBinaryChanged reports whether plugin now names another binary than
// the command and OCI reference it had.
func PluginBinaryChanged(commandBefore, ociReferenceBefore string, plugin *models.Plugin) bool {
	return plugin.Command != commandBefore || plugin.OCIReference != ociReferenceBefore
}

// PluginRunsInStudio reports whether Studio itself runs plugin (a UI, an
// agent, object hooks), as opposed to a gateway-only plugin.
func PluginRunsInStudio(plugin *models.Plugin) bool { return loadsAtStart(plugin) }

// UpdatePlugin updates an existing plugin (adapted from microgateway)
func (s *PluginService) UpdatePlugin(id uint, req *UpdatePluginRequest) (*models.Plugin, error) {
	plugin, err := s.GetPlugin(id)
	if err != nil {
		return nil, err
	}

	// Update fields
	if req.Name != nil {
		plugin.Name = *req.Name
	}
	if req.Description != nil {
		plugin.Description = *req.Description
	}
	// New hosts clear "Allow internal host" unless the request sets it
	// again (C-M6; the API lets only an administrator do either).
	next := *plugin
	if req.Command != nil {
		next.Command = *req.Command
	}
	if req.OCIReference != nil {
		next.OCIReference = *req.OCIReference
	}
	ClearAllowInternalHostIfRetargeted(plugin, &next)
	plugin.AllowInternalHost = next.AllowInternalHost
	if req.AllowInternalHost != nil {
		plugin.AllowInternalHost = *req.AllowInternalHost
	}
	// What Studio and the gateways run for this plugin before the update:
	// approval of its service scopes was given for that binary.
	binaryBefore := [2]string{plugin.Command, plugin.OCIReference}
	if req.Command != nil {
		// A plugin whose source the policy no longer allows can still be
		// edited, but not saved with a disallowed command.
		if err := s.checkSource(*req.Command); err != nil {
			return nil, err
		}
		if err := plugin_security.CheckCommandHostsWith(*req.Command, UpdateHostCheckExemption(plugin.AllowInternalHost, plugin.Command, *req.Command)); err != nil {
			return nil, err
		}
		plugin.Command = *req.Command
	}
	if req.Checksum != nil {
		plugin.Checksum = *req.Checksum
	}
	if req.Config != nil {
		plugin.Config = req.Config
	}
	if req.HookType != nil {
		if !isValidHookType(*req.HookType) {
			return nil, fmt.Errorf("invalid hook type: %s", *req.HookType)
		}
		plugin.HookType = *req.HookType
	}
	if req.IsActive != nil {
		plugin.IsActive = *req.IsActive
	}
	if req.Namespace != nil {
		plugin.Namespace = *req.Namespace
	}
	// PluginType field removed - use hook types instead
	// IsOCI is now determined by command prefix, no need to set explicitly
	if req.OCIReference != nil {
		if *req.OCIReference != "" {
			if err := s.checkSource(*req.OCIReference); err != nil {
				return nil, err
			}
			if err := plugin_security.CheckCommandHostsWith(*req.OCIReference, UpdateHostCheckExemption(plugin.AllowInternalHost, plugin.OCIReference, *req.OCIReference)); err != nil {
				return nil, err
			}
		}
		plugin.OCIReference = *req.OCIReference
	}

	// A different command is a different binary: the administrator approved
	// the service scopes of the old one, not of this one. Approval is
	// withdrawn with the same write that stores the command, whatever else
	// the update carries, so no request shape keeps it (6bg5.97). A marketplace
	// upgrade does not come through here: PluginUpgradeService compares the
	// declared scopes itself.
	if PluginBinaryChanged(binaryBefore[0], binaryBefore[1], plugin) {
		plugin.ServiceAccessAuthorized = false
	}

	if err := plugin.Update(s.db); err != nil {
		return nil, fmt.Errorf("failed to update plugin: %w", err)
	}
	s.syncPermissions(plugin, false)

	return plugin, nil
}

// DeletePlugin soft deletes a plugin (adapted from microgateway)
func (s *PluginService) DeletePlugin(id uint) error {
	plugin, err := s.GetPlugin(id)
	if err != nil {
		return err
	}

	// Remove all LLM associations first
	if err := models.DeleteAssociationsForPlugin(s.db, id); err != nil {
		return fmt.Errorf("failed to remove plugin associations: %w", err)
	}
	// And its place on endpoint auth lists, and its own endpoint's list.
	if err := models.DeleteEndpointAuthPluginsForPlugin(s.db, id); err != nil {
		return fmt.Errorf("failed to remove endpoint auth plugin associations: %w", err)
	}
	if err := models.DeleteEndpointTokenAuth(s.db, models.EndpointTypePlugin, id); err != nil {
		return fmt.Errorf("failed to remove the plugin endpoint's token auth: %w", err)
	}

	// Clean up UI registry entries for this plugin
	if err := s.db.Where("plugin_id = ?", id).Delete(&models.UIRegistry{}).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to clean up UI registry entries")
		// Don't fail the deletion, just log warning
	} else {
		log.Info().Uint("plugin_id", id).Msg("Cleaned up UI registry entries for deleted plugin")
	}

	// Clean up registered plugin entries
	if err := s.db.Where("plugin_id = ?", id).Delete(&models.RegisteredPlugin{}).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to clean up registered plugin entries")
		// Don't fail the deletion, just log warning
	} else {
		log.Info().Uint("plugin_id", id).Msg("Cleaned up registered plugin entries for deleted plugin")
	}

	// Clean up config schema if no other plugins use this command
	var otherPluginsCount int64
	if err := s.db.Model(&models.Plugin{}).
		Where("command = ? AND id != ?", plugin.Command, id).
		Count(&otherPluginsCount).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to check for other plugins with same command")
	} else if otherPluginsCount == 0 {
		// No other plugins use this command, safe to delete the cached schema
		if err := s.db.Where("command = ?", plugin.Command).Delete(&models.PluginConfigSchema{}).Error; err != nil {
			log.Warn().Err(err).Str("command", plugin.Command).Msg("Failed to clean up plugin config schema")
		} else {
			log.Info().Str("command", plugin.Command).Msg("Cleaned up plugin config schema for deleted plugin")
		}
	} else {
		log.Debug().
			Str("command", plugin.Command).
			Int64("other_plugins_count", otherPluginsCount).
			Msg("Keeping config schema - other plugins still use this command")
	}

	// Retire the plugin's resource types. Unload does this for a loaded
	// plugin, but a plugin deleted while not loaded left them active: the App
	// form then failed on them and portal Browse showed their tab twice.
	if err := s.db.Model(&models.PluginResourceType{}).
		Where("plugin_id = ?", id).
		Update("is_active", false).Error; err != nil {
		return fmt.Errorf("failed to deactivate plugin resource types: %w", err)
	}

	// Clean up plugin schedules and executions (CASCADE should handle this, but be explicit for SQLite)
	// Delete executions first (child records)
	if err := s.db.Where("plugin_id = ?", id).Delete(&models.PluginScheduleExecution{}).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to clean up plugin schedule executions")
	} else {
		log.Info().Uint("plugin_id", id).Msg("Cleaned up plugin schedule executions for deleted plugin")
	}

	// Delete schedules
	if err := s.db.Where("plugin_id = ?", id).Delete(&models.PluginSchedule{}).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to clean up plugin schedules")
	} else {
		log.Info().Uint("plugin_id", id).Msg("Cleaned up plugin schedules for deleted plugin")
	}

	// Clean up KV data. A reinstall gets a new id, so rows under this id are
	// unreachable afterwards; remove them outright rather than tombstoning.
	if err := s.db.Unscoped().Where("plugin_id = ?", id).Delete(&models.PluginData{}).Error; err != nil {
		log.Warn().Err(err).Uint("plugin_id", id).Msg("Failed to clean up plugin KV data")
	} else {
		log.Info().Uint("plugin_id", id).Msg("Cleaned up plugin KV data for deleted plugin")
	}

	if err := plugin.Delete(s.db); err != nil {
		return fmt.Errorf("failed to delete plugin: %w", err)
	}
	s.syncPermissions(plugin, true)

	return nil
}

// CleanupOrphanedUIRegistryEntries removes UI registry entries for plugins that no longer exist
func (s *PluginService) CleanupOrphanedUIRegistryEntries() error {
	// Get all existing plugin IDs (non-deleted)
	var existingPluginIDs []uint
	if err := s.db.Model(&models.Plugin{}).Pluck("id", &existingPluginIDs).Error; err != nil {
		return fmt.Errorf("failed to get existing plugin IDs: %w", err)
	}

	// Delete UI registry entries where plugin_id is not in the existing plugins list
	result := s.db.Where("plugin_id NOT IN ?", existingPluginIDs).Delete(&models.UIRegistry{})
	if result.Error != nil {
		return fmt.Errorf("failed to cleanup orphaned UI registry entries: %w", result.Error)
	}

	if result.RowsAffected > 0 {
		log.Info().Int64("cleaned_entries", result.RowsAffected).Msg("Cleaned up orphaned UI registry entries")
	}

	// Also cleanup orphaned registered plugin entries
	result = s.db.Where("plugin_id NOT IN ?", existingPluginIDs).Delete(&models.RegisteredPlugin{})
	if result.Error != nil {
		return fmt.Errorf("failed to cleanup orphaned registered plugin entries: %w", result.Error)
	}

	if result.RowsAffected > 0 {
		log.Info().Int64("cleaned_entries", result.RowsAffected).Msg("Cleaned up orphaned registered plugin entries")
	}

	return nil
}

// GetPluginsForLLM returns plugins associated with an LLM, ordered by execution order (adapted from microgateway)
func (s *PluginService) GetPluginsForLLM(llmID uint) ([]models.Plugin, error) {
	var llmPlugins models.LLMPlugins
	if err := llmPlugins.GetPluginsForLLM(s.db, llmID); err != nil {
		return nil, fmt.Errorf("failed to get plugins for LLM: %w", err)
	}

	// Extract plugin objects from associations
	plugins := make([]models.Plugin, len(llmPlugins))
	for i, lp := range llmPlugins {
		if lp.Plugin != nil {
			plugins[i] = *lp.Plugin
		}
	}

	return plugins, nil
}

// UpdateLLMPlugins updates plugin associations for an LLM (adapted from microgateway)
func (s *PluginService) UpdateLLMPlugins(llmID uint, pluginIDs []uint) error {
	return models.UpdatePluginOrder(s.db, llmID, pluginIDs)
}

// GetLLMPluginConfig returns the configuration for a specific plugin-LLM association (adapted from microgateway)
func (s *PluginService) GetLLMPluginConfig(llmID, pluginID uint) (map[string]interface{}, error) {
	var llmPlugin models.LLMPlugin
	if err := llmPlugin.Get(s.db, llmID, pluginID); err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, fmt.Errorf("plugin-LLM association not found")
		}
		return nil, fmt.Errorf("failed to get plugin-LLM config: %w", err)
	}

	return llmPlugin.ConfigOverride, nil
}

// UpdateLLMPluginConfig updates the configuration override for a specific plugin-LLM association
func (s *PluginService) UpdateLLMPluginConfig(llmID, pluginID uint, configOverride map[string]interface{}) error {
	var llmPlugin models.LLMPlugin
	if err := llmPlugin.Get(s.db, llmID, pluginID); err != nil {
		if err == gorm.ErrRecordNotFound {
			return fmt.Errorf("plugin-LLM association not found")
		}
		return fmt.Errorf("failed to get plugin-LLM association: %w", err)
	}

	// Update the configuration override
	if err := llmPlugin.UpdateConfig(s.db, configOverride); err != nil {
		return fmt.Errorf("failed to update plugin-LLM config: %w", err)
	}

	log.Info().
		Uint("llm_id", llmID).
		Uint("plugin_id", pluginID).
		Int("config_keys", len(configOverride)).
		Msg("Updated LLM plugin configuration override")

	return nil
}

// TestPlugin tests a plugin with provided test data (simplified from microgateway)
func (s *PluginService) TestPlugin(pluginID uint, testData interface{}) (interface{}, error) {
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return nil, err
	}

	if !plugin.IsActive {
		return nil, fmt.Errorf("plugin is not active")
	}

	// Create a test result structure (simplified - no binary execution)
	testResult := map[string]interface{}{
		"plugin_id":   pluginID,
		"plugin_name": plugin.Name,
		"hook_type":   plugin.HookType,
		"status":      "passed",
		"message":     "Plugin configuration validation completed successfully",
		"details": map[string]interface{}{
			"command_valid":     plugin.Command != "",
			"hook_type_valid":   plugin.IsValidHookType(),
			"config_keys":       len(plugin.Config),
			"has_checksum":      plugin.Checksum != "",
			"namespace":         plugin.Namespace,
			"tests_run": []string{
				"command_validation",
				"hook_type_validation",
				"config_parsing",
			},
		},
	}

	// Validate hook type
	if !plugin.IsValidHookType() {
		testResult["status"] = "failed"
		testResult["message"] = fmt.Sprintf("Invalid hook type: %s", plugin.HookType)
		return testResult, nil
	}

	// Validate command is present
	if plugin.Command == "" {
		testResult["status"] = "failed"
		testResult["message"] = "Plugin command is empty"
		return testResult, nil
	}

	return testResult, nil
}

// GetPluginsInNamespace returns plugins in a specific namespace (AI Studio specific)
func (s *PluginService) GetPluginsInNamespace(namespace string) ([]models.Plugin, error) {
	var plugins models.Plugins
	if err := plugins.GetPluginsInNamespace(s.db, namespace); err != nil {
		return nil, fmt.Errorf("failed to get plugins in namespace: %w", err)
	}
	return []models.Plugin(plugins), nil
}

// GetActivePluginsInNamespace returns active plugins in a specific namespace (AI Studio specific)
func (s *PluginService) GetActivePluginsInNamespace(namespace string) ([]models.Plugin, error) {
	var plugins []models.Plugin
	
	query := s.db.Where("is_active = ?", true)
	if namespace == "" {
		// Global namespace - only global plugins
		query = query.Where("namespace = ''")
	} else {
		// Specific namespace - global + matching namespace
		query = query.Where("(namespace = '' OR namespace = ?)", namespace)
	}
	
	if err := query.Order("created_at DESC").Find(&plugins).Error; err != nil {
		return nil, fmt.Errorf("failed to get active plugins in namespace: %w", err)
	}

	return plugins, nil
}

// isValidHookType validates hook type values against the model's canonical
// list so that hook types added there (portal_ui, resource_provider, ...) are
// accepted on update as well as on create.
func isValidHookType(hookType string) bool {
	return models.IsValidHookType(hookType)
}

// validatePluginCommand performs security validation on plugin commands
func (s *PluginService) validatePluginCommand(command string) error {
	return s.validatePluginCommandWith(command, netguard.Exemption{})
}

// validatePluginCommandWith is validatePluginCommand with the plugin's own
// "Allow internal host" exemption (models.Plugin.Exemption).
func (s *PluginService) validatePluginCommandWith(command string, exempt netguard.Exemption) error {
	// The installation's plugin source policy (AI_STUDIO_PLUGIN_ALLOWED_SOURCES)
	if err := s.checkSource(command); err != nil {
		return err
	}
	// Plugin and registry hosts that are, or resolve to, internal addresses
	// (create, update, upgrade, marketplace install, management gRPC).
	if err := plugin_security.CheckCommandHostsWith(command, exempt); err != nil {
		return err
	}

	// Get configuration from environment variables
	allowlist := os.Getenv("PLUGIN_COMMAND_ALLOWLIST")
	blockInternalURLs := os.Getenv("PLUGIN_BLOCK_INTERNAL_URLS") == "true"

	// Check for path traversal attacks
	if strings.Contains(command, "../") {
		return fmt.Errorf("plugin command contains path traversal attempt (../): %s", command)
	}

	// Check for absolute paths outside allowed directories
	if strings.HasPrefix(command, "/") && !strings.HasPrefix(command, "/usr/bin/") &&
		!strings.HasPrefix(command, "/bin/") && !strings.HasPrefix(command, "/usr/local/bin/") {
		log.Warn().
			Str("command", command).
			Msg("⚠️  PLUGIN SECURITY WARNING: Plugin command uses absolute path outside standard directories. This may pose a security risk in production environments.")
	}

	// Check for internal network access (gRPC URLs, host:port arguments)
	if netguard.CommandTargetsInternalHost(command) {
		if blockInternalURLs {
			return fmt.Errorf("plugin command targets internal network address: %s", command)
		}
		log.Warn().
			Str("command", command).
			Msg("⚠️  PLUGIN SECURITY WARNING: Plugin command may target an internal network address (loopback, private, link-local). Set PLUGIN_BLOCK_INTERNAL_URLS=true to block this in production.")
	}

	// Check against allowlist if configured
	if allowlist != "" {
		allowed := strings.Split(allowlist, ",")
		commandAllowed := false
		for _, pattern := range allowed {
			pattern = strings.TrimSpace(pattern)
			if strings.Contains(command, pattern) || command == pattern {
				commandAllowed = true
				break
			}
		}
		if !commandAllowed {
			log.Warn().
				Str("command", command).
				Str("allowlist", allowlist).
				Msg("⚠️  PLUGIN SECURITY WARNING: Plugin command not in PLUGIN_COMMAND_ALLOWLIST. This command will be allowed but may pose security risks.")
		}
	} else {
		log.Info().
			Msg("ℹ️  PLUGIN INFO: No PLUGIN_COMMAND_ALLOWLIST configured. Set this environment variable to restrict plugin commands in production.")
	}

	return nil
}

// OCI Plugin Management Methods

// CreateOCIPluginFromReference creates a plugin from an OCI reference
func (s *PluginService) CreateOCIPluginFromReference(req *CreateOCIPluginRequest) (*models.Plugin, error) {
	if s.ociClient == nil {
		return nil, fmt.Errorf("OCI client not configured")
	}
	if err := s.checkSource(req.OCIReference); err != nil {
		return nil, err
	}

	// Parse OCI reference
	ref, params, err := ociplugins.ParseOCICommand(req.OCIReference)
	if err != nil {
		return nil, fmt.Errorf("failed to parse OCI reference: %w", err)
	}
	ref.Exemption = netguard.CommandExemption(req.AllowInternalHost, req.OCIReference)

	// Fetch plugin from registry to verify it exists
	ctx := context.Background()
	_, err = s.ociClient.FetchPlugin(ctx, ref, params)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch OCI plugin: %w", err)
	}

	// For MVP, we'll use a default manifest structure
	// In full implementation, this would extract manifest.json from the OCI artifact
	manifest := map[string]interface{}{
		"id":      fmt.Sprintf("plugin-%d", time.Now().Unix()),
		"version": "1.0.0",
		"name":    req.Name,
		"description": req.Description,
		// Manifest will be populated later when parsed from the OCI artifact
	}

	// Create plugin record
	plugin := &models.Plugin{
		Name:         req.Name,
		Description:  req.Description,
		Command:      req.OCIReference, // Store OCI reference as command
		OCIReference: req.OCIReference,
		HookType:     models.HookTypeStudioUI, // OCI plugins default to studio_ui hook type
		HookTypes:    []string{models.HookTypeStudioUI}, // OCI plugins support UI extensions
		IsActive:     req.IsActive,
		Namespace:    req.Namespace,
		Config:       req.Config,
		Manifest:     manifest,

		AllowInternalHost: req.AllowInternalHost,
	}

	if err := plugin.Create(s.db); err != nil {
		return nil, fmt.Errorf("failed to create OCI plugin record: %w", err)
	}

	return plugin, nil
}

// ListCachedOCIPlugins returns all cached OCI plugins
func (s *PluginService) ListCachedOCIPlugins() ([]*ociplugins.LocalPlugin, error) {
	if s.ociClient == nil {
		return nil, fmt.Errorf("OCI client not configured")
	}
	return s.ociClient.ListCached()
}

// RefreshOCIPlugin refreshes an OCI plugin from the registry
func (s *PluginService) RefreshOCIPlugin(pluginID uint) (*models.Plugin, error) {
	if s.ociClient == nil {
		return nil, fmt.Errorf("OCI client not configured")
	}

	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return nil, err
	}

	if !plugin.IsOCIPlugin() {
		return nil, fmt.Errorf("plugin is not an OCI plugin")
	}
	// An existing oci plugin is not fetched again once oci is disallowed.
	if err := s.checkSource(plugin.Command); err != nil {
		return nil, err
	}

	// Parse OCI reference
	ref, params, err := ociplugins.ParseOCICommand(plugin.OCIReference)
	if err != nil {
		return nil, fmt.Errorf("failed to parse OCI reference: %w", err)
	}
	ref.Exemption = netguard.CommandExemption(plugin.AllowInternalHost, plugin.OCIReference)

	// Fetch latest version to verify it exists and update cache
	ctx := context.Background()
	_, err = s.ociClient.FetchPlugin(ctx, ref, params)
	if err != nil {
		return nil, fmt.Errorf("failed to refresh OCI plugin: %w", err)
	}

	// For MVP, maintain existing manifest
	// In full implementation, this would re-extract manifest.json from the updated OCI artifact
	// The manifest will be properly populated when ParsePluginManifest is called

	if err := plugin.Update(s.db); err != nil {
		return nil, fmt.Errorf("failed to update plugin: %w", err)
	}

	return plugin, nil
}

// GetPluginsByType returns plugins filtered by type
func (s *PluginService) GetPluginsByType(pluginType string) ([]models.Plugin, error) {
	var plugins []models.Plugin

	if err := s.db.Where("plugin_type = ? AND is_active = ?", pluginType, true).
		Order("created_at DESC").Find(&plugins).Error; err != nil {
		return nil, fmt.Errorf("failed to get plugins by type: %w", err)
	}

	return plugins, nil
}

// GetAIStudioPluginsWithManifests returns AI Studio plugins that have UI manifests
func (s *PluginService) GetAIStudioPluginsWithManifests() ([]models.Plugin, error) {
	// Get all active plugins
	var allPlugins []models.Plugin
	if err := s.db.Where("is_active = ?", true).
		Order("created_at DESC").Find(&allPlugins).Error; err != nil {
		return nil, fmt.Errorf("failed to get plugins: %w", err)
	}

	// Filter for plugins that support studio_ui hook and have manifests
	var plugins []models.Plugin
	for _, plugin := range allPlugins {
		if plugin.SupportsHookType(models.HookTypeStudioUI) && len(plugin.Manifest) > 0 {
			plugins = append(plugins, plugin)
		}
	}

	return plugins, nil
}

// CreateOCIPluginRequest represents a request to create a plugin from an OCI artifact
type CreateOCIPluginRequest struct {
	Name         string                 `json:"name" binding:"required"`
	Description  string                 `json:"description"`
	OCIReference string                 `json:"oci_reference" binding:"required"`
	Config       map[string]interface{} `json:"config"`
	HookType     string                 `json:"hook_type" binding:"required"`
	IsActive     bool                   `json:"is_active"`
	Namespace    string                 `json:"namespace,omitempty"`
	// AllowInternalHost: the admin-only "Allow internal host" switch.
	AllowInternalHost bool `json:"allow_internal_host"`
}

// Plugin Config Schema Methods

// GetPluginConfigSchema retrieves the configuration schema for a plugin, using cache when possible
func (s *PluginService) GetPluginConfigSchema(ctx context.Context, pluginID uint) (string, error) {
	// Get plugin to access its command
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return "", fmt.Errorf("failed to get plugin: %w", err)
	}

	return s.GetPluginConfigSchemaByCommand(plugin.Exemption().WithContext(ctx), plugin.Command)
}

// GetPluginConfigSchemaByCommand retrieves schema by command, using cache when possible
func (s *PluginService) GetPluginConfigSchemaByCommand(ctx context.Context, command string) (string, error) {
	// Check cache first
	cachedSchema := &models.PluginConfigSchema{}
	err := cachedSchema.GetByCommand(s.db, command)

	if err == nil {
		// Cache hit - check if it's still fresh (24 hour TTL)
		if !cachedSchema.IsStale(24 * 60 * 60 * time.Second) {
			log.Debug().
				Str("command", command).
				Time("last_fetched", cachedSchema.LastFetched).
				Msg("Using cached plugin config schema")
			return cachedSchema.SchemaJSON, nil
		}
	} else if err != gorm.ErrRecordNotFound {
		return "", fmt.Errorf("failed to check schema cache: %w", err)
	}

	// Cache miss or stale - fetch from plugin
	log.Debug().
		Str("command", command).
		Msg("Cache miss or stale - fetching schema from plugin")

	schemaJSON, err := s.fetchSchemaFromPlugin(ctx, command)
	if err != nil {
		return "", fmt.Errorf("failed to fetch schema from plugin: %w", err)
	}

	// Update cache
	if err := cachedSchema.Upsert(s.db, command, schemaJSON); err != nil {
		log.Warn().Err(err).Str("command", command).Msg("Failed to update schema cache")
		// Don't fail the request just because caching failed
	}

	return schemaJSON, nil
}

// RefreshPluginConfigSchema forces a refresh of the schema from the plugin
func (s *PluginService) RefreshPluginConfigSchema(ctx context.Context, pluginID uint) (string, error) {
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return "", fmt.Errorf("failed to get plugin: %w", err)
	}

	log.Info().
		Uint("plugin_id", pluginID).
		Str("command", plugin.Command).
		Msg("Refreshing plugin config schema - fetching fresh from plugin")

	// Fetch fresh schema from plugin
	schemaJSON, err := s.fetchSchemaFromPlugin(plugin.Exemption().WithContext(ctx), plugin.Command)
	if err != nil {
		return "", fmt.Errorf("failed to fetch fresh schema from plugin: %w", err)
	}

	// Use GORM's proper upsert with Where + Updates
	now := time.Now()
	result := s.db.Model(&models.PluginConfigSchema{}).
		Where("command = ?", plugin.Command).
		Updates(map[string]interface{}{
			"schema_json":  schemaJSON,
			"last_fetched": now,
			"updated_at":   now,
		})

	if result.Error != nil {
		log.Warn().Err(result.Error).Str("command", plugin.Command).Msg("Failed to update schema cache")
	} else if result.RowsAffected == 0 {
		// No existing record to update, create new one
		cachedSchema := &models.PluginConfigSchema{
			Command:     plugin.Command,
			SchemaJSON:  schemaJSON,
			LastFetched: now,
		}
		if err := s.db.Create(cachedSchema).Error; err != nil {
			log.Warn().Err(err).Str("command", plugin.Command).Msg("Failed to create new schema cache entry")
		}
	}

	log.Info().
		Uint("plugin_id", pluginID).
		Str("command", plugin.Command).
		Int("schema_bytes", len(schemaJSON)).
		Msg("Successfully refreshed plugin config schema")

	return schemaJSON, nil
}

// InvalidateSchemaCache removes a schema from the cache
func (s *PluginService) InvalidateSchemaCache(command string) error {
	cachedSchema := &models.PluginConfigSchema{}
	err := cachedSchema.GetByCommand(s.db, command)
	if err == gorm.ErrRecordNotFound {
		return nil // Already not cached
	}
	if err != nil {
		return fmt.Errorf("failed to find cached schema: %w", err)
	}

	if err := cachedSchema.Delete(s.db); err != nil {
		return fmt.Errorf("failed to delete cached schema: %w", err)
	}

	log.Debug().Str("command", command).Msg("Invalidated plugin config schema cache")
	return nil
}

// fetchSchemaFromPlugin loads a plugin and calls GetConfigSchema
func (s *PluginService) fetchSchemaFromPlugin(ctx context.Context, command string) (string, error) {
	// Check if we have the AI Studio plugin manager available
	if s.pluginManager == nil {
		log.Warn().Str("command", command).Msg("Plugin manager not available - SetPluginManager may not have been called")

		// Return an error instead of default schema to help diagnose issues
		return "", fmt.Errorf("plugin manager not available - cannot fetch schema from plugin")
	}

	// Use plugin manager to load plugin for config-only access
	log.Info().Str("command", command).Msg("Loading plugin for schema extraction")

	configProvider, err := s.pluginManager.LoadPluginForConfigOnly(ctx, command)
	if err != nil {
		log.Error().Err(err).Str("command", command).Msg("Failed to load plugin for schema extraction")
		return "", fmt.Errorf("failed to load plugin for schema extraction: %w", err)
	}
	defer s.pluginManager.UnloadConfigProvider(configProvider)

	// Get schema from plugin
	schemaBytes, err := configProvider.GetConfigSchema(ctx)
	if err != nil {
		log.Error().Err(err).Str("command", command).Msg("Failed to get schema from plugin")
		return "", fmt.Errorf("failed to get config schema from plugin: %w", err)
	}

	log.Debug().
		Str("command", command).
		Int("schema_bytes", len(schemaBytes)).
		Msg("Successfully fetched schema from plugin")

	return string(schemaBytes), nil
}

// Universal Manifest Loading Methods

// LoadPluginManifestViaGRPC loads manifest from any plugin type using the GetManifest gRPC method
func (s *PluginService) LoadPluginManifestViaGRPC(pluginID uint) (*models.PluginManifest, error) {
	// Verify plugin exists and is AI Studio type
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return nil, fmt.Errorf("failed to get plugin: %w", err)
	}

	if !plugin.SupportsHookType(models.HookTypeStudioUI) {
		return nil, fmt.Errorf("manifest loading only supported for AI Studio UI plugins")
	}

	// Check if AI Studio plugin manager is available
	if s.pluginManager == nil {
		return nil, fmt.Errorf("AI Studio plugin manager not configured")
	}

	// Get manifest via gRPC (works for all deployment types: file, remote, OCI)
	manifestJSON, err := s.pluginManager.GetPluginManifest(pluginID)
	if err != nil {
		return nil, fmt.Errorf("failed to get manifest via gRPC: %w", err)
	}

	// Parse manifest
	var manifest models.PluginManifest
	if err := json.Unmarshal([]byte(manifestJSON), &manifest); err != nil {
		return nil, fmt.Errorf("failed to parse manifest JSON: %w", err)
	}

	// Validate manifest structure
	if err := manifest.ValidateManifest(); err != nil {
		return nil, fmt.Errorf("invalid manifest: %w", err)
	}

	log.Info().
		Uint("plugin_id", pluginID).
		Str("plugin_name", plugin.Name).
		Int("service_scopes", len(manifest.GetServiceScopes())).
		Msg("Successfully loaded plugin manifest via gRPC")

	return &manifest, nil
}

// ExtractAndStoreServiceScopes extracts service scopes from manifest and stores them in the database
func (s *PluginService) ExtractAndStoreServiceScopes(pluginID uint) error {
	// Load manifest via gRPC
	manifest, err := s.LoadPluginManifestViaGRPC(pluginID)
	if err != nil {
		return fmt.Errorf("failed to load plugin manifest: %w", err)
	}

	// Extract service scopes from manifest
	serviceScopes := manifest.GetServiceScopes()

	// Get plugin from database
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return fmt.Errorf("failed to get plugin: %w", err)
	}

	// Update plugin with extracted scopes (but don't authorize yet - admin must approve)
	plugin.ServiceScopes = serviceScopes
	plugin.ServiceAccessAuthorized = false // Require admin authorization

	if err := plugin.Update(s.db); err != nil {
		return fmt.Errorf("failed to update plugin with service scopes: %w", err)
	}

	log.Info().
		Uint("plugin_id", pluginID).
		Str("plugin_name", plugin.Name).
		Strs("service_scopes", serviceScopes).
		Msg("Extracted and stored service scopes from manifest")

	return nil
}

// AuthorizePluginServiceAccess authorizes service access for a plugin (admin operation)
func (s *PluginService) AuthorizePluginServiceAccess(pluginID uint, adminApproval bool) error {
	plugin, err := s.GetPlugin(pluginID)
	if err != nil {
		return fmt.Errorf("failed to get plugin: %w", err)
	}

	if adminApproval {
		// If plugin has service scopes, authorize them
		if len(plugin.ServiceScopes) > 0 {
			// Authorize access with the scopes declared in manifest
			if err := plugin.AuthorizeServiceAccess(s.db, plugin.ServiceScopes); err != nil {
				return fmt.Errorf("failed to authorize service access: %w", err)
			}

			log.Info().
				Uint("plugin_id", pluginID).
				Str("plugin_name", plugin.Name).
				Strs("authorized_scopes", plugin.ServiceScopes).
				Msg("Admin authorized plugin service access")
		} else {
			// Plugin has no service scopes (e.g., object_hooks plugins)
			// Just mark as reviewed/approved by setting ServiceAccessAuthorized to true
			plugin.ServiceAccessAuthorized = true
			if err := plugin.Update(s.db); err != nil {
				return fmt.Errorf("failed to update plugin authorization: %w", err)
			}

			log.Info().
				Uint("plugin_id", pluginID).
				Str("plugin_name", plugin.Name).
				Msg("Admin approved plugin (no service scopes required)")
		}
	} else {
		// Revoke access
		if err := plugin.RevokeServiceAccess(s.db); err != nil {
			return fmt.Errorf("failed to revoke service access: %w", err)
		}

		log.Info().
			Uint("plugin_id", pluginID).
			Str("plugin_name", plugin.Name).
			Msg("Admin revoked plugin service access")
	}

	return nil
}
// ConfigSecretsForCommands returns, per plugin command, the classifier of
// secret configuration fields (see NewPluginConfigSecrets), built from the
// cached configuration schema of that command. It reads the cache only: a
// read of a plugin never starts or calls the plugin. A schema whose cache
// entry was invalidated is still used (the last schema the plugin declared
// is a better guide than key names). A command without a cached schema is
// absent from the map; callers then classify by key name.
func (s *PluginService) ConfigSecretsForCommands(commands []string) map[string]*PluginConfigSecrets {
	out := make(map[string]*PluginConfigSecrets, len(commands))
	if s == nil || s.db == nil || len(commands) == 0 {
		return out
	}
	var rows []models.PluginConfigSchema
	if err := s.db.Unscoped().Where("command IN ?", commands).Order("updated_at ASC").Find(&rows).Error; err != nil {
		log.Warn().Err(err).Msg("Plugin config schemas could not be read; classifying secret fields by key name")
		return out
	}
	for i := range rows {
		// Later rows (the most recently updated) win.
		out[rows[i].Command] = NewPluginConfigSecrets(rows[i].SchemaJSON)
	}
	return out
}
