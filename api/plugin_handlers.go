package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	appconfig "github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/netguard"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/plugin_security"
	"github.com/gin-gonic/gin"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// PluginResponse represents a plugin in API responses
type PluginResponse struct {
	Type          string `json:"type"`
	ID            string `json:"id"`
	Attributes    struct {
		Name         string                 `json:"name"`
		Description  string                 `json:"description"`
		Command      string                 `json:"command"`
		Checksum     string                 `json:"checksum,omitempty"`
		Config       map[string]interface{} `json:"config"`
		HookType     string                 `json:"hook_type"`
		IsActive     bool                   `json:"is_active"`
		Namespace    string                 `json:"namespace"`
		PluginType   string                 `json:"plugin_type"`   // "gateway" or "ai_studio"
		OCIReference string                 `json:"oci_reference"` // OCI artifact reference (for OCI plugins)
		Manifest     map[string]interface{} `json:"manifest"`      // Plugin manifest for UI extensions
		CreatedAt    string                 `json:"created_at"`
		UpdatedAt    string                 `json:"updated_at"`
		AllowInternalHost bool `json:"allow_internal_host"`
	} `json:"attributes"`
	// PermissionKey is the RBAC resource that stands for this plugin
	// ("plugin:<manifest id>"); omitted for plugins with no admin surface.
	// Top level rather than inside Attributes so the many hand-written
	// Attributes literals in this package stay untouched.
	PermissionKey string `json:"permission_key,omitempty"`
	// Version and Marketplace are top level for the same reason.
	Version     string                 `json:"version,omitempty"`
	Marketplace *PluginMarketplaceInfo `json:"marketplace,omitempty"`
	Relationships *struct {
		LLMs struct {
			Data []struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Attributes struct {
					Name   string `json:"name"`
					Vendor string `json:"vendor"`
					Active bool   `json:"active"`
				} `json:"attributes"`
			} `json:"data"`
		} `json:"llms"`
	} `json:"relationships,omitempty"`
}

// PluginListResponse represents a list of plugins
type PluginListResponse struct {
	Data []PluginResponse `json:"data"`
	Meta struct {
		TotalCount int64 `json:"total_count"`
		TotalPages int   `json:"total_pages"`
		PageSize   int   `json:"page_size"`
		PageNumber int   `json:"page_number"`
	} `json:"meta"`
	// UpdatesAvailable counts installed plugins (across all pages) with a newer marketplace version.
	UpdatesAvailable int64 `json:"updates_available"`
}

// @Summary List plugins
// @Description Get a list of plugins with optional filtering
// @Tags plugins
// @Accept json
// @Produce json
// @Param hook_type query string false "Filter by hook type (pre_auth, auth, post_auth, on_response, data_collection)"
// @Param is_active query bool false "Filter by active status"
// @Param namespace query string false "Filter by namespace"
// @Param page query int false "Page number" default(1)
// @Param limit query int false "Items per page" default(20)
// @Success 200 {object} PluginListResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins [get]
// @Security BearerAuth
func (a *API) listPlugins(c *gin.Context) {
	// Parse query parameters
	hookType := c.Query("hook_type")
	namespace := c.Query("namespace")
	// Check if namespace parameter was actually provided
	_, namespaceProvided := c.GetQuery("namespace")
	// Handle is_active parameter - if not provided, show all plugins
	isActiveParam := c.Query("is_active")
	var isActive bool
	var filterByActive bool
	if isActiveParam != "" {
		isActive = isActiveParam == "true"
		filterByActive = true
	}
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))

	// Validate parameters
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}

	var plugins []models.Plugin
	var totalCount int64
	var err error

	// Determine namespace filter: if not provided, pass special value to indicate "no namespace filtering"
	namespaceFilter := namespace
	if !namespaceProvided {
		namespaceFilter = "__ALL_NAMESPACES__" // Special value to indicate no namespace filtering
	}

	// Use filtering based on whether is_active parameter was provided
	if filterByActive {
		plugins, totalCount, err = a.service.PluginService.ListPlugins(page, limit, hookType, isActive, namespaceFilter)
	} else {
		// Get all plugins (both active and inactive)
		plugins, totalCount, err = a.service.PluginService.ListAllPlugins(page, limit, hookType, namespaceFilter)
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Calculate pagination
	totalPages := int(totalCount) / limit
	if int(totalCount)%limit != 0 {
		totalPages++
	}

	// Serialize response
	response := PluginListResponse{
		Data: make([]PluginResponse, len(plugins)),
		Meta: struct {
			TotalCount int64 `json:"total_count"`
			TotalPages int   `json:"total_pages"`
			PageSize   int   `json:"page_size"`
			PageNumber int   `json:"page_number"`
		}{
			TotalCount: totalCount,
			TotalPages: totalPages,
			PageSize:   limit,
			PageNumber: page,
		},
	}

	// One query for the marketplace links of the whole page
	pluginIDs := make([]uint, len(plugins))
	for i := range plugins {
		pluginIDs[i] = plugins[i].ID
	}
	tracked, trackedErr := models.GetInstalledPluginVersions(a.service.DB, pluginIDs)
	if trackedErr != nil {
		log.Printf("Warning: failed to load marketplace links for plugins: %v", trackedErr)
	}
	if count, countErr := models.CountPluginUpdatesAvailable(a.service.DB); countErr == nil {
		response.UpdatesAvailable = count
	}

	// Serialize plugins inline to avoid N+1 queries from function calls
	red := a.pluginRedactorForList(plugins)
	for i, plugin := range plugins {
		pluginResponse := PluginResponse{
			Type: "plugins",
			ID:   strconv.FormatUint(uint64(plugin.ID), 10),
			Attributes: struct {
				Name         string                 `json:"name"`
				Description  string                 `json:"description"`
				Command      string                 `json:"command"`
				Checksum     string                 `json:"checksum,omitempty"`
				Config       map[string]interface{} `json:"config"`
				HookType     string                 `json:"hook_type"`
				IsActive     bool                   `json:"is_active"`
				Namespace    string                 `json:"namespace"`
				PluginType   string                 `json:"plugin_type"`   // "gateway" or "ai_studio"
				OCIReference string                 `json:"oci_reference"` // OCI artifact reference (for OCI plugins)
				Manifest     map[string]interface{} `json:"manifest"`      // Plugin manifest for UI extensions
				CreatedAt    string                 `json:"created_at"`
				UpdatedAt    string                 `json:"updated_at"`
				AllowInternalHost bool `json:"allow_internal_host"`
			}{
				Name:         plugin.Name,
				Description:  plugin.Description,
				Command:      plugin.Command,
				Checksum:     plugin.Checksum,
				Config:       red.config(&plugin),
				HookType:     plugin.HookType,
				IsActive:     plugin.IsActive,
				Namespace:    plugin.Namespace,
				PluginType:   plugin.GetCapabilityCategory(),
				OCIReference: plugin.OCIReference,
				Manifest:     plugin.Manifest,
				CreatedAt:    plugin.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
				UpdatedAt:    plugin.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
				AllowInternalHost: plugin.AllowInternalHost,
			},
		}

		// Include LLM relationships if they exist (using preloaded data)
		if len(plugin.LLMs) > 0 {
			pluginResponse.Relationships = &struct {
				LLMs struct {
					Data []struct {
						Type string `json:"type"`
						ID   string `json:"id"`
						Attributes struct {
							Name   string `json:"name"`
							Vendor string `json:"vendor"`
							Active bool   `json:"active"`
						} `json:"attributes"`
					} `json:"data"`
				} `json:"llms"`
			}{}

			pluginResponse.Relationships.LLMs.Data = make([]struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Attributes struct {
					Name   string `json:"name"`
					Vendor string `json:"vendor"`
					Active bool   `json:"active"`
				} `json:"attributes"`
			}, len(plugin.LLMs))

			for j, llm := range plugin.LLMs {
				pluginResponse.Relationships.LLMs.Data[j] = struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Attributes struct {
						Name   string `json:"name"`
						Vendor string `json:"vendor"`
						Active bool   `json:"active"`
					} `json:"attributes"`
				}{
					Type: "llms",
					ID:   strconv.FormatUint(uint64(llm.ID), 10),
					Attributes: struct {
						Name   string `json:"name"`
						Vendor string `json:"vendor"`
						Active bool   `json:"active"`
					}{
						Name:   llm.Name,
						Vendor: string(llm.Vendor),
						Active: llm.Active,
					},
				}
			}
		}

		decoratePluginResponse(&pluginResponse, &plugin, tracked[plugin.ID])
		response.Data[i] = pluginResponse
	}

	c.JSON(http.StatusOK, response)
}

// @Summary Create plugin
// @Description Create a new plugin configuration
// @Tags plugins
// @Accept json
// @Produce json
// @Param plugin body services.CreatePluginRequest true "Plugin configuration"
// @Success 201 {object} PluginResponse
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins [post]
// @Security BearerAuth
func (a *API) createPlugin(c *gin.Context) {
	var req services.CreatePluginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	if _, ok := allowInternalHostUpdate(c, false, &req.AllowInternalHost, false); !ok {
		return
	}
	// Perform API-level security validation on the command field
	if err := validatePluginCommand(req.Command, a.pluginSecurityService, netguard.CommandExemption(req.AllowInternalHost, req.Command)); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Security Validation Failed", Detail: err.Error()}},
		})
		return
	}

	// Installing an already-enabled plugin is the publish action on plugins.
	if !a.requirePublishToCreateLive(c, "plugins", req.IsActive) {
		return
	}

	// A redaction marker in a new plugin's secret field has no stored value
	// to stand for; it is dropped, never stored as the credential.
	restored, ok := a.restorePluginConfig(c, req.Command, req.Config, nil)
	if !ok {
		return
	}
	req.Config = restored
	if !requireSecretReadForReferences(c, nil, req.Config) {
		return
	}

	plugin, err := a.service.PluginService.CreatePlugin(&req)
	if err != nil {
		errMsg := err.Error()

		// Check for validation errors that should return 400 instead of 500
		if strings.Contains(errMsg, "cannot be empty") ||
		   strings.Contains(errMsg, "invalid hook type") {
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: err.Error()}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Auto-load AI Studio plugins if requested or if hook_type is pending
	shouldAutoLoad := req.LoadImmediately || plugin.HookType == "pending"
	if shouldAutoLoad && a.service.AIStudioPluginManager != nil {
		log.Printf("Auto-loading plugin to fetch manifest: %s (ID: %d)", plugin.Name, plugin.ID)

		// Load the plugin
		if _, loadErr := a.service.AIStudioPluginManager.LoadPlugin(plugin.ID); loadErr != nil {
			log.Printf("Warning: Failed to auto-load plugin %s: %v", plugin.Name, loadErr)
		} else {
			// Auto-fetch and parse manifest
			log.Printf("Auto-fetching manifest for plugin: %s", plugin.Name)
			if manifestJSON, manifestErr := a.service.AIStudioPluginManager.GetPluginManifest(plugin.ID); manifestErr != nil {
				log.Printf("Warning: Failed to auto-fetch manifest for plugin %s: %v", plugin.Name, manifestErr)
			} else {
				// Parse manifest
				manifest := &models.PluginManifest{}
				if parseErr := json.Unmarshal([]byte(manifestJSON), manifest); parseErr != nil {
					log.Printf("Warning: Failed to parse auto-fetched manifest for plugin %s: %v", plugin.Name, parseErr)
				} else {
					// Update hook types from manifest if they were pending
					if plugin.HookType == "pending" && manifest.Capabilities.PrimaryHook != "" {
						log.Printf("Updating plugin hook_type from manifest: %s -> %s", plugin.HookType, manifest.Capabilities.PrimaryHook)

						// Update the plugin with manifest-derived hook types
						updateReq := services.UpdatePluginRequest{
							HookType: &manifest.Capabilities.PrimaryHook,
						}

						// If hook_types_customized is false, also update hook_types array from manifest
						if !plugin.HookTypesCustomized && len(manifest.Capabilities.Hooks) > 0 {
							updateReq.HookTypes = manifest.Capabilities.Hooks
						}

						if _, updateErr := a.service.PluginService.UpdatePlugin(plugin.ID, &updateReq); updateErr != nil {
							log.Printf("Warning: Failed to update plugin hook types from manifest: %v", updateErr)
						} else {
							log.Printf("✅ Updated plugin hook types from manifest")
							// Refresh plugin object for response
							if updatedPlugin, getErr := a.service.PluginService.GetPlugin(plugin.ID); getErr == nil {
								plugin = updatedPlugin
							}
						}
					}

					// Register UI components if it's a studio_ui plugin
					if plugin.SupportsHookType(models.HookTypeStudioUI) {
						if registerErr := a.service.PluginManifestService.RegisterPluginUI(plugin, manifest); registerErr != nil {
							log.Printf("Warning: Failed to auto-register UI for plugin %s: %v", plugin.Name, registerErr)
						} else {
							log.Printf("✅ Auto-loaded and registered UI for plugin: %s", plugin.Name)
						}
					}
				}
			}
		}
	}

	// Emit system event for plugin creation
	if a.service.SystemEvents != nil {
		a.service.SystemEvents.EmitPluginCreated(plugin, plugin.ID, 0)
	}

	a.notifyMarketplacePluginChanged(plugin.ID)

	c.JSON(http.StatusCreated, gin.H{"data": a.serializePluginWithMarketplace(plugin)})
}

// @Summary Get plugin
// @Description Get a specific plugin by ID
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} PluginResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id} [get]
// @Security BearerAuth
func (a *API) getPlugin(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		if err.Error() == "plugin not found: "+strconv.FormatUint(id, 10) {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}
		
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializePluginWithMarketplace(plugin)})
}

// @Summary Update plugin
// @Description Update an existing plugin configuration
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Param plugin body services.UpdatePluginRequest true "Updated plugin configuration"
// @Success 200 {object} PluginResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id} [patch]
// @Security BearerAuth
func (a *API) updatePlugin(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Read the body once: the raw keys decide what a per-plugin holder may
	// touch, and the typed request drives the update.
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "could not read request body"}},
		})
		return
	}
	var req services.UpdatePluginRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// A caller admitted by the per-plugin write permission alone may change
	// only the plugin's configuration, name and description (allowlist on
	// the raw body keys, so any field added later is denied by default);
	// everything else needs the platform permission.
	if !a.holds(c, authz.Write("plugins")) {
		var keys map[string]json.RawMessage
		if err := json.Unmarshal(rawBody, &keys); err != nil {
			keys = nil
		}
		for key := range keys {
			if !pluginSelfServiceFields[key] {
				c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(authz.Write("plugins")))
				return
			}
		}
	}

	// Get original plugin state to detect activation changes
	originalPlugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not found"}},
		})
		return
	}

	// The API returns secret configuration fields redacted; a write that
	// sends the marker back keeps the stored value.
	if req.Config != nil {
		restored, ok := a.restorePluginConfig(c, originalPlugin.Command, req.Config, originalPlugin.Config)
		if !ok {
			return
		}
		req.Config = restored
	}
	if !requireSecretReadForReferences(c, originalPlugin.Config, req.Config) {
		return
	}
	next := *originalPlugin
	if req.Command != nil {
		next.Command = *req.Command
	}
	if req.OCIReference != nil {
		next.OCIReference = *req.OCIReference
	}
	allowInternalHost, ok := allowInternalHostUpdate(c, originalPlugin.AllowInternalHost, req.AllowInternalHost,
		services.InternalHostRetargeted(originalPlugin, &next))
	if !ok {
		return
	}

	// Perform API-level security validation on the command field if it's
	// being updated, with the plugin's own "Allow internal host" exemption
	// (an unchanged command's hosts are not checked again, so the switch can
	// be turned off; see services.UpdateHostCheckExemption).
	if req.Command != nil {
		if err := validatePluginCommand(*req.Command, a.pluginSecurityService, services.UpdateHostCheckExemption(allowInternalHost, originalPlugin.Command, *req.Command)); err != nil {
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Security Validation Failed", Detail: err.Error()}},
			})
			return
		}
	}

	// Enabling or disabling a plugin is the publish action on plugins.
	if req.IsActive != nil && !a.requirePublishIfChanged(c, "plugins", originalPlugin.IsActive, *req.IsActive) {
		return
	}


	plugin, err := a.service.PluginService.UpdatePlugin(uint(id), &req)
	if err != nil {
		if err.Error() == "plugin not found: "+strconv.FormatUint(id, 10) {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Handle plugin activation state changes for AI Studio plugins
	loadImmediately := req.LoadImmediately != nil && *req.LoadImmediately
	commandChanged := services.PluginBinaryChanged(originalPlugin.Command, originalPlugin.OCIReference, plugin)
	a.applyPluginActivation(plugin, originalPlugin.IsActive, loadImmediately && !commandChanged)
	if commandChanged {
		// Another binary: the service stored the plugin unapproved. Studio
		// stops the old process and starts the new one, which says what
		// scopes it declares; an administrator approves them again.
		plugin = a.reloadForCommandChange(plugin)
		loadImmediately = false // done, by the reload
	} else if plugin.AllowInternalHost != originalPlugin.AllowInternalHost {
		a.reloadForInternalHostChange(plugin)
	} else if !(loadImmediately && plugin.SupportsHookType(models.HookTypeStudioUI)) &&
		originalPlugin.IsActive && plugin.IsActive && pluginConfigChanged(originalPlugin.Config, plugin.Config) {
		// The edit form does not ask for load_immediately; a plugin Studio
		// runs (UI, agent, object hooks) is reloaded so it picks up the new
		// configuration (53e.30). The internal host switch above and
		// load_immediately below reload it already.
		a.reloadForConfigChange(plugin)
	}

	// Auto-load AI Studio plugins if requested on update
	if loadImmediately && plugin.SupportsHookType(models.HookTypeStudioUI) && a.service.AIStudioPluginManager != nil {
		log.Printf("Auto-loading AI Studio plugin after update: %s (ID: %d)", plugin.Name, plugin.ID)

		// Unload if currently loaded to ensure fresh reload
		if a.service.AIStudioPluginManager.IsPluginLoaded(plugin.ID) {
			log.Printf("Unloading existing plugin for fresh reload: %s", plugin.Name)
			if unloadErr := a.service.AIStudioPluginManager.UnloadPlugin(plugin.ID); unloadErr != nil {
				log.Printf("Warning: Failed to unload existing plugin %s: %v", plugin.Name, unloadErr)
			}
		}

		// Load the plugin
		if _, loadErr := a.service.AIStudioPluginManager.LoadPlugin(plugin.ID); loadErr != nil {
			log.Printf("Warning: Failed to auto-load plugin %s: %v", plugin.Name, loadErr)
		} else {
			// Auto-fetch and parse manifest
			log.Printf("Auto-fetching manifest for updated plugin: %s", plugin.Name)
			if manifestJSON, manifestErr := a.service.AIStudioPluginManager.GetPluginManifest(plugin.ID); manifestErr != nil {
				log.Printf("Warning: Failed to auto-fetch manifest for plugin %s: %v", plugin.Name, manifestErr)
			} else {
				// Parse and register UI components
				manifest := &models.PluginManifest{}
				if parseErr := json.Unmarshal([]byte(manifestJSON), manifest); parseErr != nil {
					log.Printf("Warning: Failed to parse auto-fetched manifest for plugin %s: %v", plugin.Name, parseErr)
				} else {
					if registerErr := a.service.PluginManifestService.RegisterPluginUI(plugin, manifest); registerErr != nil {
						log.Printf("Warning: Failed to auto-register UI for plugin %s: %v", plugin.Name, registerErr)
					} else {
						log.Printf("✅ Auto-loaded and registered UI for updated plugin: %s", plugin.Name)
					}
				}
			}
		}
	}

	// Emit system event for plugin update
	if a.service.SystemEvents != nil {
		a.service.SystemEvents.EmitPluginUpdated(plugin, plugin.ID, 0)
	}

	// A hand-edited command can move the plugin to another marketplace
	// version (or away from the marketplace altogether).
	if req.Command != nil || req.OCIReference != nil {
		a.notifyMarketplacePluginChanged(plugin.ID)
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializePluginWithMarketplace(plugin)})
}

// pluginSelfServiceFields are the PATCH /plugins/:id body keys a caller holding
// only the per-plugin write permission may send. Everything else (command,
// checksum, hooks, namespace, OCI reference, activation, load flags) needs
// plugins:write.
var pluginSelfServiceFields = map[string]bool{"config": true, "name": true, "description": true}

// applyPluginActivation unloads a Studio plugin that was just disabled and,
// when loadOnActivate is set, loads one that was just enabled. Shared by the
// PATCH update and the dedicated enable/disable routes.
// reloadForInternalHostChange reloads a plugin Studio has loaded after its
// "Allow internal host" switch changed, so the running plugin does not keep
// a connection the switch no longer allows: the load validates the command
// with the new exemption and refuses an internal host (w4e.5).
func (a *API) reloadForInternalHostChange(plugin *models.Plugin) {
	if err := a.reloadLoadedPlugin(plugin); err != nil {
		log.Printf("Plugin %s not reloaded after its Allow internal host switch changed: %v", plugin.Name, err)
	}
}

// reloadForCommandChange brings Studio in line with a plugin whose command
// was just changed (and whose approval the update withdrew): the process of
// the old binary is stopped, so it no longer serves; if Studio runs this
// plugin and it is active, the new binary is started, its declared service
// scopes are stored as pending approval, and its UI is registered again.
// When the new binary cannot be loaded the plugin is left not running and
// unapproved, never on the old binary. It returns the plugin as stored
// afterwards.
func (a *API) reloadForCommandChange(plugin *models.Plugin) *models.Plugin {
	mgr := a.service.AIStudioPluginManager
	if mgr == nil {
		return plugin
	}
	wasLoaded := mgr.IsPluginLoaded(plugin.ID)
	if wasLoaded {
		if err := mgr.UnloadPlugin(plugin.ID); err != nil {
			log.Printf("Plugin %s (ID %d): the process of its previous command could not be stopped after the command changed: %v", plugin.Name, plugin.ID, err)
			return plugin
		}
	}
	if !plugin.IsActive || !(wasLoaded || services.PluginRunsInStudio(plugin)) {
		return plugin
	}
	if _, err := mgr.LoadPlugin(plugin.ID); err != nil {
		log.Printf("Plugin %s (ID %d) is not running: its new command could not be loaded: %v", plugin.Name, plugin.ID, err)
		return plugin
	}
	// The new binary's own declaration replaces the old one's scopes; they
	// stay unapproved.
	if err := a.service.PluginService.ExtractAndStoreServiceScopes(plugin.ID); err != nil {
		log.Printf("Plugin %s (ID %d): could not read the service scopes its new command declares: %v", plugin.Name, plugin.ID, err)
	}
	if plugin.SupportsHookType(models.HookTypeStudioUI) && a.service.PluginManifestService != nil {
		if manifestJSON, err := mgr.GetPluginManifest(plugin.ID); err != nil {
			log.Printf("Plugin %s (ID %d): could not fetch the manifest of its new command: %v", plugin.Name, plugin.ID, err)
		} else {
			manifest := &models.PluginManifest{}
			if err := json.Unmarshal([]byte(manifestJSON), manifest); err != nil {
				log.Printf("Plugin %s (ID %d): could not parse the manifest of its new command: %v", plugin.Name, plugin.ID, err)
			} else if err := a.service.PluginManifestService.RegisterPluginUI(plugin, manifest); err != nil {
				log.Printf("Plugin %s (ID %d): could not register the UI of its new command: %v", plugin.Name, plugin.ID, err)
			}
		}
	}
	if stored, err := a.service.PluginService.GetPlugin(plugin.ID); err == nil {
		return stored
	}
	return plugin
}

// reloadLoadedPlugin stops a plugin Studio has loaded and, when it is active,
// loads it again, so the load reads its stored command, exemption and
// configuration. It returns the unload error (wrapped "unload: ...", and the
// plugin is then not loaded again) or the load error, for the caller to
// log; nil when the plugin was not loaded, is inactive, or reloaded.
func (a *API) reloadLoadedPlugin(plugin *models.Plugin) error {
	mgr := a.service.AIStudioPluginManager
	if mgr == nil || !mgr.IsPluginLoaded(plugin.ID) {
		return nil
	}
	if err := mgr.UnloadPlugin(plugin.ID); err != nil {
		return fmt.Errorf("unload: %w", err)
	}
	if !plugin.IsActive {
		return nil
	}
	_, err := mgr.LoadPlugin(plugin.ID)
	return err
}

// pluginConfigChanged reports whether an update changed a plugin's stored
// configuration (compared as JSON, so map order does not count).
func pluginConfigChanged(before, after map[string]interface{}) bool {
	b, errB := json.Marshal(before)
	c, errC := json.Marshal(after)
	return errB != nil || errC != nil || !bytes.Equal(b, c)
}

// reloadForConfigChange reloads a plugin Studio has loaded after its
// configuration changed: the configuration reaches a plugin only when it is
// loaded (Initialize), so the running process would keep the old settings.
func (a *API) reloadForConfigChange(plugin *models.Plugin) {
	mgr := a.service.AIStudioPluginManager
	if mgr == nil || !mgr.IsPluginLoaded(plugin.ID) {
		return
	}
	log.Printf("Reloading plugin %s (ID: %d) to apply its updated configuration", plugin.Name, plugin.ID)
	if err := a.reloadLoadedPlugin(plugin); err != nil {
		log.Printf("Warning: Failed to reload plugin %s after its configuration changed: %v", plugin.Name, err)
	}
}

func (a *API) applyPluginActivation(plugin *models.Plugin, wasActive, loadOnActivate bool) {
	if !plugin.SupportsHookType(models.HookTypeStudioUI) || a.service.AIStudioPluginManager == nil {
		return
	}
	isNowActive := plugin.IsActive

	// Plugin was deactivated - unload it
	if wasActive && !isNowActive {
		log.Printf("Plugin deactivated, unloading: %s (ID: %d)", plugin.Name, plugin.ID)

		if a.service.AIStudioPluginManager.IsPluginLoaded(plugin.ID) {
			if unloadErr := a.service.AIStudioPluginManager.UnloadPlugin(plugin.ID); unloadErr != nil {
				log.Printf("Warning: Failed to unload deactivated plugin %s: %v", plugin.Name, unloadErr)
			} else {
				log.Printf("✅ Successfully unloaded deactivated plugin: %s", plugin.Name)

				// Clean up UI registry entries for deactivated plugin
				if a.service.PluginManifestService != nil {
					if unloadUIErr := a.service.PluginManifestService.UnloadPluginUI(plugin.ID); unloadUIErr != nil {
						log.Printf("Warning: Failed to clean up UI for deactivated plugin %s: %v", plugin.Name, unloadUIErr)
					} else {
						log.Printf("✅ Cleaned up UI registry for deactivated plugin: %s", plugin.Name)
					}
				}
			}
		}
	}

	// Plugin was activated - load it if requested
	if !wasActive && isNowActive && loadOnActivate {
		log.Printf("Plugin activated with load_immediately, loading: %s (ID: %d)", plugin.Name, plugin.ID)

		if _, loadErr := a.service.AIStudioPluginManager.LoadPlugin(plugin.ID); loadErr != nil {
			log.Printf("Warning: Failed to auto-load activated plugin %s: %v", plugin.Name, loadErr)
		} else {
			log.Printf("✅ Successfully loaded activated plugin: %s", plugin.Name)
		}
	}
}

// @Summary Delete plugin
// @Description Delete a plugin configuration
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 204 "No Content"
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id} [delete]
// @Security BearerAuth
func (a *API) deletePlugin(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Get plugin details before deletion to check if it needs cleanup
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not found"}},
		})
		return
	}

	// Stop the plugin process if it's an AI Studio plugin (UI, Agent, or Object Hooks)
	if plugin.SupportsHookType(models.HookTypeStudioUI) ||
	   plugin.SupportsHookType(models.HookTypeAgent) ||
	   plugin.SupportsHookType(models.HookTypeObjectHooks) {
		if a.service.AIStudioPluginManager != nil {
			if a.service.AIStudioPluginManager.IsPluginLoaded(plugin.ID) {
				log.Printf("Stopping plugin process before deletion: %s (ID: %d)", plugin.Name, plugin.ID)

				// Unload the plugin (this stops the process)
				if unloadErr := a.service.AIStudioPluginManager.UnloadPlugin(plugin.ID); unloadErr != nil {
					log.Printf("Warning: Failed to stop plugin process during deletion: %v", unloadErr)
					// Continue with deletion even if unload fails
				} else {
					log.Printf("✅ Successfully stopped plugin process: %s", plugin.Name)
				}

				// Clean up UI registry entries
				if a.service.PluginManifestService != nil {
					if unloadUIErr := a.service.PluginManifestService.UnloadPluginUI(plugin.ID); unloadUIErr != nil {
						log.Printf("Warning: Failed to clean up UI registry during deletion: %v", unloadUIErr)
					} else {
						log.Printf("✅ Cleaned up UI registry for deleted plugin: %s", plugin.Name)
					}
				}
			}
		}
	}

	// Now delete the plugin from the database
	if err := a.service.PluginService.DeletePlugin(uint(id)); err != nil {
		if err.Error() == "plugin not found: "+strconv.FormatUint(id, 10) {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Emit system event for plugin deletion
	if a.service.SystemEvents != nil {
		a.service.SystemEvents.EmitPluginDeleted(plugin.ID, 0)
	}

	if err := models.DeleteInstalledPluginVersion(a.service.DB, plugin.ID); err != nil {
		log.Printf("Warning: failed to remove marketplace tracking for plugin %d: %v", plugin.ID, err)
	}

	log.Printf("✅ Plugin deleted successfully: %s (ID: %d)", plugin.Name, plugin.ID)
	c.Status(http.StatusNoContent)
}

// @Summary Clear plugin data
// @Description Delete all key-value data stored by a plugin
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 204 "No Content - plugin data cleared successfully"
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/data [delete]
// @Security BearerAuth
func (a *API) clearPluginData(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Create plugin KV service
	pluginKVService := services.NewPluginKVService(a.service.GetDB())

	// Clear all plugin data
	if err := pluginKVService.ClearAllPluginData(uint(id)); err != nil {
		if strings.Contains(err.Error(), "plugin not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}

		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Status(http.StatusNoContent)
}

// @Summary Test plugin
// @Description Test a plugin configuration
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Param test_data body map[string]interface{} false "Test data for plugin"
// @Success 200 {object} map[string]interface{}
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/test [post]
// @Security BearerAuth
func (a *API) testPlugin(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	var testData map[string]interface{}
	if err := c.ShouldBindJSON(&testData); err != nil {
		// Empty body is okay for testing
		testData = make(map[string]interface{})
	}

	result, err := a.service.PluginService.TestPlugin(uint(id), testData)
	if err != nil {
		if err.Error() == "plugin not found: "+strconv.FormatUint(id, 10) {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}
		
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": result})
}

// @Summary Get LLM plugins
// @Description Get plugins associated with an LLM
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Success 200 {array} PluginResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id}/plugins [get]
// @Security BearerAuth
func (a *API) getLLMPlugins(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}

	plugins, err := a.service.PluginService.GetPluginsForLLM(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	response := make([]PluginResponse, len(plugins))
	red := a.pluginRedactorForList(plugins)
	for i, plugin := range plugins {
		response[i] = a.pluginForObjectRead(c, serializePlugin(&plugin, red))
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// @Summary Update LLM plugins
// @Description Update plugin associations for an LLM
// @Tags llms
// @Accept json
// @Produce json
// @Param id path int true "LLM ID"
// @Param plugin_ids body object true "Plugin IDs in execution order"
// @Success 200 {object} SuccessResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /llms/{id}/plugins [put]
// @Security BearerAuth
func (a *API) updateLLMPlugins(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid LLM ID"}},
		})
		return
	}
	if !a.requireOnObject(c, &models.LLM{}, uint(id), authz.Write("llms")) {
		return
	}

	var req struct {
		PluginIDs []uint `json:"plugin_ids"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	if err := a.service.PluginService.UpdateLLMPlugins(uint(id), req.PluginIDs); err != nil {
		if err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "LLM or plugin not found"}},
			})
			return
		}
		
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "LLM plugins updated successfully"})
}

// @Summary Reload AI Studio plugin
// @Description Reload an AI Studio plugin and auto-fetch its manifest
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/reload [post]
// @Security BearerAuth
func (a *API) reloadPlugin(c *gin.Context) {
	if a.service.AIStudioPluginManager == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "AI Studio plugin manager not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Get plugin to verify it's an AI Studio plugin
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	if !plugin.SupportsHookType(models.HookTypeStudioUI) {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Only AI Studio UI plugins can be reloaded"}},
		})
		return
	}

	log.Printf("Reloading AI Studio plugin: %s (ID: %d)", plugin.Name, plugin.ID)

	// Unload plugin if currently loaded to force fresh reload
	if a.service.AIStudioPluginManager.IsPluginLoaded(uint(id)) {
		log.Printf("Unloading existing plugin process for: %s", plugin.Name)
		if unloadErr := a.service.AIStudioPluginManager.UnloadPlugin(uint(id)); unloadErr != nil {
			log.Printf("Warning: Failed to unload existing plugin %s: %v", plugin.Name, unloadErr)
		}
	}

	// Load the plugin fresh (new process)
	if _, loadErr := a.service.AIStudioPluginManager.LoadPlugin(uint(id)); loadErr != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: fmt.Sprintf("Failed to load plugin: %v", loadErr)}},
		})
		return
	}

	// Auto-fetch and parse manifest
	log.Printf("Auto-fetching manifest for reloaded plugin: %s", plugin.Name)
	manifestJSON, manifestErr := a.service.AIStudioPluginManager.GetPluginManifest(uint(id))
	if manifestErr != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: fmt.Sprintf("Failed to fetch manifest: %v", manifestErr)}},
		})
		return
	}

	// Parse and register UI components
	manifest := &models.PluginManifest{}
	if parseErr := json.Unmarshal([]byte(manifestJSON), manifest); parseErr != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: fmt.Sprintf("Failed to parse manifest: %v", parseErr)}},
		})
		return
	}

	if registerErr := a.service.PluginManifestService.RegisterPluginUI(plugin, manifest); registerErr != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: fmt.Sprintf("Failed to register UI: %v", registerErr)}},
		})
		return
	}

	log.Printf("✅ Successfully reloaded and registered UI for plugin: %s", plugin.Name)

	c.JSON(http.StatusOK, gin.H{
		"message": "Plugin reloaded and manifest registered successfully",
		"plugin":  a.serializePlugin(plugin),
	})
}

// serializePlugin converts a Plugin model to API response format. The
// plugin's configuration is returned with its secret fields redacted (red;
// see plugin_config_redaction.go).
func serializePlugin(plugin *models.Plugin, red pluginRedactor) PluginResponse {
	response := PluginResponse{
		Type: "plugins",
		ID:   strconv.FormatUint(uint64(plugin.ID), 10),
		Attributes: struct {
			Name         string                 `json:"name"`
			Description  string                 `json:"description"`
			Command      string                 `json:"command"`
			Checksum     string                 `json:"checksum,omitempty"`
			Config       map[string]interface{} `json:"config"`
			HookType     string                 `json:"hook_type"`
			IsActive     bool                   `json:"is_active"`
			Namespace    string                 `json:"namespace"`
			PluginType   string                 `json:"plugin_type"`   // "gateway" or "ai_studio"
			OCIReference string                 `json:"oci_reference"` // OCI artifact reference (for OCI plugins)
			Manifest     map[string]interface{} `json:"manifest"`      // Plugin manifest for UI extensions
			CreatedAt    string                 `json:"created_at"`
			UpdatedAt    string                 `json:"updated_at"`
			AllowInternalHost bool `json:"allow_internal_host"`
		}{
			Name:         plugin.Name,
			Description:  plugin.Description,
			Command:      plugin.Command,
			Checksum:     plugin.Checksum,
			Config:       red.config(plugin),
			HookType:     plugin.HookType,
			IsActive:     plugin.IsActive,
			Namespace:    plugin.Namespace,
			PluginType:   plugin.GetCapabilityCategory(),
			OCIReference: plugin.OCIReference,
			Manifest:     plugin.Manifest,
			CreatedAt:    plugin.CreatedAt.Format("2006-01-02T15:04:05Z07:00"),
			UpdatedAt:    plugin.UpdatedAt.Format("2006-01-02T15:04:05Z07:00"),
			AllowInternalHost: plugin.AllowInternalHost,
		},
	}
	if plugin.HasAdminSurface() {
		response.PermissionKey = plugin.PermissionKey()
	}

	// Include LLM relationships if they exist
	if len(plugin.LLMs) > 0 {
		response.Relationships = &struct {
			LLMs struct {
				Data []struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Attributes struct {
						Name   string `json:"name"`
						Vendor string `json:"vendor"`
						Active bool   `json:"active"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"llms"`
		}{}

		response.Relationships.LLMs.Data = make([]struct {
			Type string `json:"type"`
			ID   string `json:"id"`
			Attributes struct {
				Name   string `json:"name"`
				Vendor string `json:"vendor"`
				Active bool   `json:"active"`
			} `json:"attributes"`
		}, len(plugin.LLMs))

		for i, llm := range plugin.LLMs {
			response.Relationships.LLMs.Data[i] = struct {
				Type string `json:"type"`
				ID   string `json:"id"`
				Attributes struct {
					Name   string `json:"name"`
					Vendor string `json:"vendor"`
					Active bool   `json:"active"`
				} `json:"attributes"`
			}{
				Type: "llms",
				ID:   strconv.FormatUint(uint64(llm.ID), 10),
				Attributes: struct {
					Name   string `json:"name"`
					Vendor string `json:"vendor"`
					Active bool   `json:"active"`
				}{
					Name:   llm.Name,
					Vendor: string(llm.Vendor),
					Active: llm.Active,
				},
			}
		}
	}

	return response
}

// OCI Plugin Endpoints

// @Summary Create plugin from OCI artifact
// @Description Create a new AI Studio plugin from an OCI artifact reference
// @Tags plugins
// @Accept json
// @Produce json
// @Param plugin body services.CreateOCIPluginRequest true "OCI Plugin"
// @Success 201 {object} PluginResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/oci [post]
// @Security BearerAuth
func (a *API) createOCIPlugin(c *gin.Context) {
	var req services.CreateOCIPluginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	restoredConfig, ok := a.restorePluginConfig(c, "", req.Config, nil)
	if !ok {
		return
	}
	req.Config = restoredConfig
	if !requireSecretReadForReferences(c, nil, req.Config) {
		return
	}
	if _, ok := allowInternalHostUpdate(c, false, &req.AllowInternalHost, false); !ok {
		return
	}

	plugin, err := a.service.PluginService.CreateOCIPluginFromReference(&req)
	if err != nil {
		if respondPluginSourceNotAllowed(c, err) {
			return
		}
		if strings.Contains(err.Error(), "already exists") {
			c.JSON(http.StatusConflict, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Conflict", Detail: err.Error()}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	a.notifyMarketplacePluginChanged(plugin.ID)

	c.JSON(http.StatusCreated, gin.H{"data": a.serializePluginWithMarketplace(plugin)})
}

// @Summary List cached OCI plugins
// @Description Get a list of all cached OCI plugins from the local cache
// @Tags plugins
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} ErrorResponse
// @Router /plugins/oci/cached [get]
// @Security BearerAuth
func (a *API) listCachedOCIPlugins(c *gin.Context) {
	plugins, err := a.service.PluginService.ListCachedOCIPlugins()
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": plugins})
}

// @Summary Refresh OCI plugin
// @Description Refresh an OCI plugin from the registry to get the latest version
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} PluginResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/refresh [post]
// @Security BearerAuth
func (a *API) refreshOCIPlugin(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	plugin, err := a.service.PluginService.RefreshOCIPlugin(uint(id))
	if err != nil {
		if respondPluginSourceNotAllowed(c, err) {
			return
		}
		if strings.Contains(err.Error(), "not found") || err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.serializePlugin(plugin)})
}

// @Summary Get plugins by type
// @Description Get plugins filtered by plugin type (gateway or ai_studio)
// @Tags plugins
// @Accept json
// @Produce json
// @Param type path string true "Plugin type" Enums(gateway, ai_studio)
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/type/{type} [get]
// @Security BearerAuth
func (a *API) getPluginsByType(c *gin.Context) {
	typeParam := c.Param("type")

	// Map old type names to hook types for backward compatibility
	var hookTypes []string
	switch typeParam {
	case "gateway":
		hookTypes = []string{models.HookTypeAuth, models.HookTypePreAuth, models.HookTypePostAuth, models.HookTypeOnResponse, models.HookTypeDataCollection}
	case "ai_studio":
		hookTypes = []string{models.HookTypeStudioUI, models.HookTypeAgent, models.HookTypeObjectHooks}
	default:
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin type. Must be 'gateway' or 'ai_studio'"}},
		})
		return
	}

	// Get all plugins and filter by hook types
	allPlugins, _, err := a.service.PluginService.ListAllPlugins(1, 10000, "", "__ALL_NAMESPACES__")
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Filter plugins that support any of the requested hook types
	var plugins []models.Plugin
	for _, plugin := range allPlugins {
		for _, hookType := range hookTypes {
			if plugin.SupportsHookType(hookType) {
				plugins = append(plugins, plugin)
				break
			}
		}
	}

	// Serialize response
	response := make([]PluginResponse, len(plugins))
	red := a.pluginRedactorForList(plugins)
	for i, plugin := range plugins {
		response[i] = serializePlugin(&plugin, red)
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// @Summary Get AI Studio plugins with manifests
// @Description Get AI Studio plugins that have UI extension manifests
// @Tags plugins
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} ErrorResponse
// @Router /plugins/ai-studio/manifests [get]
// @Security BearerAuth
func (a *API) getAIStudioPluginsWithManifests(c *gin.Context) {
	// Get all plugins and filter for studio_ui hook type with manifests
	allPlugins, _, err := a.service.PluginService.ListAllPlugins(1, 10000, "", "__ALL_NAMESPACES__")
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Filter for AI Studio UI plugins with manifests
	var plugins []models.Plugin
	for _, plugin := range allPlugins {
		if plugin.SupportsHookType(models.HookTypeStudioUI) && len(plugin.Manifest) > 0 {
			plugins = append(plugins, plugin)
		}
	}

	// Serialize response
	response := make([]PluginResponse, len(plugins))
	red := a.pluginRedactorForList(plugins)
	for i, plugin := range plugins {
		response[i] = serializePlugin(&plugin, red)
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// Plugin UI Management Endpoints

// @Summary Get UI registry
// @Description Get all registered UI components from plugins
// @Tags plugins
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} ErrorResponse
// @Router /plugins/ui-registry [get]
// @Security BearerAuth
func (a *API) getUIRegistry(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	entries, err := a.service.PluginManifestService.GetUIRegistry()
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Serve only the mounts the caller may open, each carrying the
	// permission it requires, so the frontend never receives (or routes) a
	// page the user cannot see.
	visible := make([]models.UIRegistry, 0, len(entries))
	for i := range entries {
		entry := entries[i]
		entry.RequiredPermission = services.RequiredPermissionOf(&entry)
		if entry.Plugin != nil {
			entry.PluginPermissionKey = entry.Plugin.PermissionKey()
		}
		if !authz.Can(c, authz.Permission(entry.RequiredPermission)) {
			continue
		}
		visible = append(visible, entry)
	}
	entries = visible
	a.redactRegistryPlugins(entries, a.mayReadPluginConfig(c))

	c.JSON(http.StatusOK, gin.H{"data": entries})
}

// @Summary Get sidebar menu items
// @Description Get sidebar menu items contributed by plugins
// @Tags plugins
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Failure 500 {object} ErrorResponse
// @Router /plugins/sidebar-menu [get]
// @Security BearerAuth
func (a *API) getSidebarMenuItems(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	// Plugin pages call plugin RPCs, so entries default to plugins:execute
	// unless the manifest names another permission.
	menuItems, err := a.service.PluginManifestService.GetSidebarMenuItemsFor(func(required string) bool {
		return authz.Can(c, authz.Permission(required))
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": menuItems})
}

// @Summary Load plugin UI
// @Description Mark a plugin's UI as loaded
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/ui/load [post]
// @Security BearerAuth
func (a *API) loadPluginUI(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	err = a.service.PluginManifestService.LoadPluginUI(uint(id))
	if err != nil {
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: err.Error()}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Plugin UI loaded successfully"})
}

// @Summary Unload plugin UI
// @Description Mark a plugin's UI as unloaded
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/ui/unload [post]
// @Security BearerAuth
func (a *API) unloadPluginUI(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	err = a.service.PluginManifestService.UnloadPluginUI(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Plugin UI unloaded successfully"})
}

// @Summary Parse plugin manifest
// @Description Parse and register a plugin's manifest
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/manifest/parse [post]
// @Security BearerAuth
func (a *API) parsePluginManifest(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Get plugin
	log.Printf("DEBUG MANIFEST: Getting plugin ID %d", id)
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		log.Printf("DEBUG MANIFEST: Failed to get plugin ID %d: %v", id, err)
		if strings.Contains(err.Error(), "not found") || err == gorm.ErrRecordNotFound {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// For AI Studio plugins, get manifest from running plugin via gRPC
	log.Printf("DEBUG MANIFEST: Plugin retrieved - ID=%d, Name=%s, Hooks=%v", plugin.ID, plugin.Name, plugin.GetAllHookTypes())
	var manifest *models.PluginManifest

	if plugin.SupportsHookType(models.HookTypeStudioUI) && a.service.AIStudioPluginManager != nil {
		log.Printf("DEBUG MANIFEST: Taking AI Studio path for plugin ID %d", plugin.ID)
		// Ensure plugin is loaded
		if !a.service.AIStudioPluginManager.IsPluginLoaded(uint(id)) {
			_, loadErr := a.service.AIStudioPluginManager.LoadPlugin(uint(id))
			if loadErr != nil {
				c.JSON(http.StatusBadRequest, ErrorResponse{
					Errors: []struct {
						Title  string `json:"title"`
						Detail string `json:"detail"`
					}{{Title: "Bad Request", Detail: fmt.Sprintf("Failed to load plugin: %v", loadErr)}},
				})
				return
			}
		}

		// Get manifest from plugin via gRPC
		log.Printf("DEBUG MANIFEST: Getting manifest via gRPC for plugin ID %d", plugin.ID)
		manifestJSON, manifestErr := a.service.AIStudioPluginManager.GetPluginManifest(uint(id))
		if manifestErr != nil {
			log.Printf("DEBUG MANIFEST: Failed to get manifest via gRPC: %v", manifestErr)
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: fmt.Sprintf("Failed to get manifest from plugin: %v", manifestErr)}},
			})
			return
		}

		// Parse the manifest JSON
		log.Printf("DEBUG MANIFEST: Parsing manifest JSON (%d bytes)", len(manifestJSON))
		manifest = &models.PluginManifest{}
		if parseErr := json.Unmarshal([]byte(manifestJSON), manifest); parseErr != nil {
			log.Printf("DEBUG MANIFEST: Failed to parse manifest JSON: %v", parseErr)
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: fmt.Sprintf("Failed to parse manifest JSON: %v", parseErr)}},
			})
			return
		}

		// Validate manifest
		if validateErr := manifest.ValidateManifest(); validateErr != nil {
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: fmt.Sprintf("Invalid manifest: %v", validateErr)}},
			})
			return
		}

		// Update the plugin's manifest field in the database
		manifestMap := make(map[string]interface{})
		if manifestBytes, err := json.Marshal(manifest); err == nil {
			if err := json.Unmarshal(manifestBytes, &manifestMap); err == nil {
				plugin.Manifest = manifestMap
				// Update plugin via service to ensure proper handling
				updateReq := &services.UpdatePluginRequest{
					Namespace: &plugin.Namespace,
				}
				if _, updateErr := a.service.PluginService.UpdatePlugin(plugin.ID, updateReq); updateErr != nil {
					log.Printf("Warning: Failed to update plugin via service: %v", updateErr)
				}
			}
		}
	} else {
		// For non-AI Studio plugins, use existing manifest parsing
		log.Printf("DEBUG MANIFEST: Taking non-AI Studio path for plugin ID %d", plugin.ID)
		var parseErr error
		manifest, parseErr = a.service.PluginManifestService.ParsePluginManifest(plugin)
		if parseErr != nil {
			log.Printf("DEBUG MANIFEST: Failed to parse non-AI Studio manifest: %v", parseErr)
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: parseErr.Error()}},
			})
			return
		}
	}

	// Update hook_types from manifest capabilities (if not customized by user)
	if manifest.Capabilities != nil && !plugin.HookTypesCustomized && len(manifest.Capabilities.Hooks) > 0 {
		updateReq := &services.UpdatePluginRequest{
			HookTypes: manifest.Capabilities.Hooks,
		}
		if manifest.Capabilities.PrimaryHook != "" {
			updateReq.HookType = &manifest.Capabilities.PrimaryHook
		}
		if _, updateErr := a.service.PluginService.UpdatePlugin(plugin.ID, updateReq); updateErr != nil {
			log.Printf("Warning: Failed to update plugin hook types from manifest: %v", updateErr)
		} else {
			log.Printf("Updated plugin hook_types from manifest: %v", manifest.Capabilities.Hooks)
		}
	}

	// Register UI components
	log.Printf("DEBUG MANIFEST: About to register UI for plugin ID %d, name %s", plugin.ID, plugin.Name)
	log.Printf("DEBUG MANIFEST: Manifest parsed successfully - ID=%s, Version=%s", manifest.ID, manifest.Version)
	err = a.service.PluginManifestService.RegisterPluginUI(plugin, manifest)
	if err != nil {
		log.Printf("DEBUG MANIFEST: RegisterPluginUI failed: %v", err)
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":  "Plugin manifest parsed and UI registered successfully",
		"manifest": manifest,
	})
}

// @Summary Serve plugin asset
// @Description Serve static assets for plugins (JS, CSS, images, etc.)
// @Tags plugins
// @Accept json
// @Produce application/javascript,text/css,image/*
// @Param id path int true "Plugin ID"
// @Param filepath path string true "Asset file path"
// @Success 200 {file} file
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/assets/{id}/{filepath} [get]
func (a *API) servePluginAsset(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "Plugin manifest service not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	assetPath := c.Param("filepath")
	if assetPath == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Asset path is required"}},
		})
		return
	}

	// Get asset from loaded plugin via gRPC
	if a.service.AIStudioPluginManager == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "AI Studio plugin manager not configured"}},
		})
		return
	}

	// Check if plugin is loaded (don't auto-load on asset requests)
	if !a.service.AIStudioPluginManager.IsPluginLoaded(uint(id)) {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: fmt.Sprintf("Plugin %d not loaded - please load the plugin first", id)}},
		})
		return
	}

	// Get asset content from plugin via gRPC
	content, mimeType, err := a.service.AIStudioPluginManager.GetPluginAsset(uint(id), assetPath)
	if err != nil {
		if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "not loaded") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: err.Error()}},
			})
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Serve the asset content with proper MIME type and CORS headers for dynamic import
	c.Header("Content-Type", mimeType)
	c.Header("Content-Length", fmt.Sprintf("%d", len(content)))
	if origin, configured := corsutil.AllowOrigin(c.GetHeader("Origin")); origin != "" {
		c.Header("Access-Control-Allow-Origin", origin)
		if configured {
			c.Writer.Header().Add("Vary", "Origin")
		}
	}
	c.Header("Access-Control-Allow-Methods", "GET, OPTIONS")
	c.Header("Access-Control-Allow-Headers", "Content-Type, Authorization")
	c.Header("Cross-Origin-Resource-Policy", "cross-origin")
	c.Data(http.StatusOK, mimeType, content)
}

// @Summary Get plugin status
// @Description Get the runtime status of a plugin (loaded, healthy, etc.)
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /plugins/{id}/status [get]
// @Security BearerAuth
func (a *API) getPluginStatus(c *gin.Context) {
	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	// Get plugin from database
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not found"}},
		})
		return
	}

	status := map[string]interface{}{
		"plugin_id":       plugin.ID,
		"plugin_name":     plugin.Name,
		"plugin_category": plugin.GetCapabilityCategory(),
		"hook_types":      plugin.GetAllHookTypes(),
		"is_active":       plugin.IsActive,
		"command":         plugin.Command,
		"is_oci":          plugin.IsOCIPlugin(),
		"is_local":        plugin.IsLocalPlugin(),
		"is_grpc":         plugin.IsGRPCPlugin(),
		"hook_type":       plugin.HookType,
		"loaded":          false,
		"healthy":         false,
		"load_time":       nil,
		"last_ping":       nil,
		"error":           nil,
	}

	// Check if plugin is loaded (for AI Studio plugins)
	if plugin.SupportsHookType(models.HookTypeStudioUI) && a.service.AIStudioPluginManager != nil {
		if loadedPlugin, exists := a.service.AIStudioPluginManager.GetLoadedPlugin(uint(id)); exists {
			status["loaded"] = true
			status["healthy"] = loadedPlugin.IsHealthy
			status["load_time"] = loadedPlugin.LoadTime
			status["last_ping"] = loadedPlugin.LastPing

			// Try to ping the plugin
			if pingErr := a.service.AIStudioPluginManager.PingPlugin(uint(id)); pingErr != nil {
				status["healthy"] = false
				status["error"] = pingErr.Error()
			}
		}
	}

	c.JSON(http.StatusOK, gin.H{"data": status})
}

// @Summary List loaded plugins
// @Description Get status of all loaded AI Studio plugins
// @Tags plugins
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /plugins/loaded [get]
// @Security BearerAuth
func (a *API) getLoadedPlugins(c *gin.Context) {
	if a.service.AIStudioPluginManager == nil {
		c.JSON(http.StatusOK, gin.H{
			"data": []map[string]interface{}{},
			"message": "AI Studio plugin manager not configured",
		})
		return
	}

	// Get all AI Studio plugins
	plugins, err := a.service.PluginService.GetPluginsByType("ai_studio")
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	var statuses []map[string]interface{}
	for _, plugin := range plugins {
		status := map[string]interface{}{
			"plugin_id":   plugin.ID,
			"plugin_name": plugin.Name,
			"command":     plugin.Command,
			"is_oci":      plugin.IsOCIPlugin(),
			"loaded":      false,
			"healthy":     false,
		}

		if loadedPlugin, exists := a.service.AIStudioPluginManager.GetLoadedPlugin(plugin.ID); exists {
			status["loaded"] = true
			status["healthy"] = loadedPlugin.IsHealthy
			status["load_time"] = loadedPlugin.LoadTime
			status["last_ping"] = loadedPlugin.LastPing
		}

		statuses = append(statuses, status)
	}

	c.JSON(http.StatusOK, gin.H{"data": statuses})
}

// @Summary Call plugin RPC method
// @Description Execute RPC call on loaded AI Studio plugin
// @Tags plugins
// @Accept json
// @Produce json
// @Param id path int true "Plugin ID"
// @Param method path string true "RPC method name"
// @Param payload body map[string]interface{} false "RPC payload"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /plugins/{id}/rpc/{method} [post]
// @Security BearerAuth
func (a *API) callPluginRPC(c *gin.Context) {
	if a.service.AIStudioPluginManager == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Service Unavailable", Detail: "AI Studio plugin manager not configured"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	method := c.Param("method")
	if method == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "RPC method is required"}},
		})
		return
	}

	// Get request payload
	var payload map[string]interface{}
	if err := c.ShouldBindJSON(&payload); err != nil {
		// Allow empty payload
		payload = make(map[string]interface{})
	}

	// Validate plugin exists and is active
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not found"}},
		})
		return
	}

	if !plugin.IsActive {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Plugin is not active - RPC calls are disabled"}},
		})
		return
	}

	// Validate plugin is loaded
	if !a.service.AIStudioPluginManager.IsPluginLoaded(uint(id)) {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not loaded"}},
		})
		return
	}

	// TODO: Validate RPC permissions from manifest
	// For MVP, allow all RPC calls to loaded plugins

	// Pass the calling administrator so plugins implementing
	// UserAwareRPCHandler can attribute the action.
	var adminCtx *pb.PortalUserContext
	if userInterface, ok := c.Get("user"); ok {
		if user, ok := userInterface.(*models.User); ok && user != nil {
			adminCtx = &pb.PortalUserContext{
				UserId:      uint32(user.ID),
				Email:       user.Email,
				Name:        user.Name,
				IsAdmin:     user.IsAdmin,
				Groups:      extractUserGroupNames(c),
				Metadata:    pluginRPCMetadata(plugin),
				Permissions: pluginCallerPermissions(c, plugin),
			}
		}
	}

	// Call plugin RPC method
	response, err := a.service.AIStudioPluginManager.CallPluginRPCAs(uint(id), method, payload, adminCtx)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// getPluginConfigSchema retrieves the configuration schema for a plugin
func (a *API) getPluginConfigSchema(c *gin.Context) {
	// Parse plugin ID from URL
	pluginIDStr := c.Param("id")
	if pluginIDStr == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Plugin ID is required"}},
		})
		return
	}

	id, err := strconv.Atoi(pluginIDStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID format"}},
		})
		return
	}

	// Get plugin config schema
	ctx := c.Request.Context()
	schemaJSON, err := a.service.PluginService.GetPluginConfigSchema(ctx, uint(id))
	if err != nil {
		log.Printf("Failed to get plugin config schema: %v", err)

		// Check if it's a not found error
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: err.Error()}},
			})
		}
		return
	}

	// Parse schema to validate it's valid JSON
	var schemaObj interface{}
	if err := json.Unmarshal([]byte(schemaJSON), &schemaObj); err != nil {
		log.Printf("Plugin returned invalid JSON schema: %v", err)
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Plugin returned invalid JSON schema"}},
		})
		return
	}

	// Return schema with metadata
	response := gin.H{
		"data": gin.H{
			"type": "plugin-config-schema",
			"id":   pluginIDStr,
			"attributes": gin.H{
				"schema": schemaObj,
			},
		},
	}

	c.JSON(http.StatusOK, response)
}

// refreshPluginConfigSchema forces a refresh of the configuration schema for a plugin
func (a *API) refreshPluginConfigSchema(c *gin.Context) {
	// Parse plugin ID from URL
	pluginIDStr := c.Param("id")
	if pluginIDStr == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Plugin ID is required"}},
		})
		return
	}

	id, err := strconv.Atoi(pluginIDStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID format"}},
		})
		return
	}

	// Refresh plugin config schema (bypasses cache)
	ctx := c.Request.Context()
	schemaJSON, err := a.service.PluginService.RefreshPluginConfigSchema(ctx, uint(id))
	if err != nil {
		log.Printf("Failed to refresh plugin config schema: %v", err)

		// Check if it's a not found error
		if strings.Contains(err.Error(), "not found") {
			c.JSON(http.StatusNotFound, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Not Found", Detail: "Plugin not found"}},
			})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: err.Error()}},
			})
		}
		return
	}

	// Parse schema to validate it's valid JSON
	var schemaObj interface{}
	if err := json.Unmarshal([]byte(schemaJSON), &schemaObj); err != nil {
		log.Printf("Plugin returned invalid JSON schema on refresh: %v", err)
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Plugin returned invalid JSON schema"}},
		})
		return
	}

	// Return refreshed schema with metadata
	response := gin.H{
		"data": gin.H{
			"type": "plugin-config-schema",
			"id":   pluginIDStr,
			"attributes": gin.H{
				"schema": schemaObj,
			},
		},
	}

	c.JSON(http.StatusOK, response)
}

// ==================== Portal Plugin Handlers ====================

// getPortalUIRegistry returns the portal-scoped UI registry filtered by the user's groups
func (a *API) getPortalUIRegistry(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: "Plugin manifest service not available"}},
		})
		return
	}

	userGroups := extractUserGroupNames(c)

	entries, err := a.service.PluginManifestService.GetPortalUIRegistryForUser(userGroups)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: "Failed to get portal UI registry"}},
		})
		return
	}
	// Portal users never get plugin configuration.
	a.redactRegistryPlugins(entries, false)

	c.JSON(http.StatusOK, gin.H{"data": entries})
}

// getPortalSidebarMenuItems returns portal sidebar items from plugins filtered by the user's groups
func (a *API) getPortalSidebarMenuItems(c *gin.Context) {
	if a.service.PluginManifestService == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: "Plugin manifest service not available"}},
		})
		return
	}

	userGroups := extractUserGroupNames(c)

	menuItems, err := a.service.PluginManifestService.GetPortalSidebarMenuItemsForUser(userGroups)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: "Failed to get portal sidebar menu items"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": menuItems})
}

// callPortalPluginRPC calls a plugin's portal RPC method with the authenticated user's context.
// This endpoint is accessible to all authenticated portal users (not admin-only).
func (a *API) callPortalPluginRPC(c *gin.Context) {
	if a.service.AIStudioPluginManager == nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: "Plugin manager not available"}},
		})
		return
	}

	idParam := c.Param("id")
	id, err := strconv.ParseUint(idParam, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid plugin ID"}},
		})
		return
	}

	method := c.Param("method")
	if method == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Method name is required"}},
		})
		return
	}

	// Extract authenticated user
	userInterface, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Unauthorized", Detail: "User not authenticated"}},
		})
		return
	}
	user, ok := userInterface.(*models.User)
	if !ok {
		c.JSON(http.StatusUnauthorized, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Unauthorized", Detail: "Invalid user context"}},
		})
		return
	}

	// Get request payload
	var payload map[string]interface{}
	if err := c.ShouldBindJSON(&payload); err != nil {
		payload = make(map[string]interface{})
	}

	// Validate plugin exists and is active
	plugin, err := a.service.PluginService.GetPlugin(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not found"}},
		})
		return
	}

	if !plugin.IsActive {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Plugin is not active"}},
		})
		return
	}

	if !a.service.AIStudioPluginManager.IsPluginLoaded(uint(id)) {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Plugin not loaded"}},
		})
		return
	}

	// Validate plugin supports portal_ui
	if !plugin.SupportsHookType(models.HookTypePortalUI) {
		c.JSON(http.StatusForbidden, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Forbidden", Detail: "Plugin does not support portal RPC"}},
		})
		return
	}

	// Build portal user context from authenticated user
	groups := make([]string, 0, len(user.Groups))
	for _, g := range user.Groups {
		groups = append(groups, g.Name)
	}
	portalUserCtx := &pb.PortalUserContext{
		UserId:      uint32(user.ID),
		Email:       user.Email,
		Name:        user.Name,
		IsAdmin:     user.IsAdmin,
		Groups:      groups,
		Metadata:    pluginRPCMetadata(plugin),
		Permissions: pluginCallerPermissions(c, plugin),
	}

	response, err := a.service.AIStudioPluginManager.CallPluginPortalRPC(
		uint(id), method, payload, portalUserCtx,
	)
	if err != nil {
		log.Printf("Portal plugin RPC error: plugin=%d method=%s error=%v", id, method, err)
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Error", Detail: fmt.Sprintf("Portal RPC call failed: %s", err.Error())}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": response})
}

// extractUserGroupNames extracts group names from the authenticated user in gin context
func extractUserGroupNames(c *gin.Context) []string {
	userInterface, exists := c.Get("user")
	if !exists {
		return nil
	}
	user, ok := userInterface.(*models.User)
	if !ok {
		return nil
	}
	groups := make([]string, 0, len(user.Groups))
	for _, g := range user.Groups {
		groups = append(groups, g.Name)
	}
	return groups
}
// respondPluginSourceNotAllowed answers 400 when err is the installation's
// plugin source policy refusing the plugin, a configuration matter rather
// than a server error, and reports whether it did.
func respondPluginSourceNotAllowed(c *gin.Context, err error) bool {
	var notAllowed *plugin_security.ErrPluginSourceNotAllowed
	if !errors.As(err, &notAllowed) {
		return false
	}
	c.JSON(http.StatusBadRequest, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Plugin Source Not Allowed", Detail: notAllowed.Error()}},
	})
	return true
}

// getPluginPolicy returns the plugin deployment types this installation
// accepts and whether OCI plugins must be signed, for the plugin wizard,
// form and marketplace.
func (a *API) getPluginPolicy(c *gin.Context) {
	conf := appconfig.Get("")
	resp := PluginPolicyResponse{
		PluginAllowedSources: []string{},
		OCIEnabled:           conf.OCIPlugins.IsEnabled(),
		OCIRequireSignature:  conf.OCIPlugins.IsEnabled() && conf.OCIPlugins.RequireSignature,
	}
	for _, source := range conf.PluginSourcePolicy.Allowed() {
		resp.PluginAllowedSources = append(resp.PluginAllowedSources, string(source))
	}
	c.JSON(http.StatusOK, gin.H{"data": resp})
}

// pluginForObjectRead is a plugin listed on an object (an LLM's plugins, an
// endpoint's auth plugins): the plugin's own config is shown only to a
// caller who may read plugins (a global resource, .36). A reader of the
// object alone, possibly through a grant scoped to its Workspace, sees the
// plugin without its config, which may hold secrets (.46).
func (a *API) pluginForObjectRead(c *gin.Context, p PluginResponse) PluginResponse {
	if !a.mayReadPluginConfig(c) {
		p.Attributes.Config = nil
	}
	return p
}

// mayReadPluginConfig is the one rule for a plugin's own configuration
// embedded in another object's response (an endpoint's auth plugins, an
// agent's plugin): global plugins:read, as GET /plugins requires.
func (a *API) mayReadPluginConfig(c *gin.Context) bool {
	return a.holds(c, authz.Read("plugins"))
}
