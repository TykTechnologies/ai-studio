package api

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// getCatalogueLLMs godoc
// @Summary Get LLMs in a catalogue
// @Description Get the list of LLMs in a catalogue by catalogue ID, excluding sensitive information
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "Catalogue ID"
// @Success 200 {array} LLMResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/catalogues/{id}/llms [get]
func (a *API) getCatalogueLLMs(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid catalogue ID"}}})
		return
	}

	// Check if the user has access to this catalogue
	catalogues, err := currentUser.GetAccessibleCatalogues(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	hasAccess := false
	for _, cat := range catalogues {
		if cat.ID == uint(id) {
			hasAccess = true
			break
		}
	}

	if !hasAccess {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "User does not have access to this catalogue"}}})
		return
	}

	// Portal users only see live LLMs; drafts stay admin-only until activated.
	llms, err := a.service.GetCatalogueActiveLLMs(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := a.withLLMGovernedMetadata(a.serializeLLMs(llms), true)

	c.JSON(http.StatusOK, response)
}

// getDataCatalogueDatasources godoc
// @Summary Get datasources in a data catalogue
// @Description Get the list of datasources in a data catalogue by catalogue ID, excluding sensitive information
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "Data Catalogue ID"
// @Success 200 {array} DatasourceResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/data-catalogues/{id}/datasources [get]
func (a *API) getDataCatalogueDatasources(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid data catalogue ID"}}})
		return
	}

	// Check if the user has access to this data catalogue
	dataCatalogues, err := currentUser.GetAccessibleDataCatalogues(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	hasAccess := false
	for _, cat := range dataCatalogues {
		if cat.ID == uint(id) {
			hasAccess = true
			break
		}
	}

	if !hasAccess {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "User does not have access to this data catalogue"}}})
		return
	}

	dataCatalogue, err := a.service.GetDataCatalogueByID(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]DatasourceResponse, len(dataCatalogue.Datasources))
	for i, ds := range dataCatalogue.Datasources {
		response[i] = serializeDatasource(&ds)
	}

	response = a.withDatasourceGovernedMetadata(response, true)
	c.JSON(http.StatusOK, response)
}

// getCommonToolCatalogueTools godoc
// @Summary Get tools in a tool catalogue
// @Description Get the list of tools in a tool catalogue by catalogue ID, excluding sensitive information
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "Tool Catalogue ID"
// @Success 200 {array} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/tool-catalogues/{id}/tools [get]
func (a *API) getCommonToolCatalogueTools(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid tool catalogue ID"}}})
		return
	}

	// Check if the user has access to this tool catalogue
	toolCatalogues, err := currentUser.GetAccessibleToolCatalogues(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	hasAccess := false
	for _, cat := range toolCatalogues {
		if cat.ID == uint(id) {
			hasAccess = true
			break
		}
	}

	if !hasAccess {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "User does not have access to this tool catalogue"}}})
		return
	}

	toolCatalogue, err := a.service.GetToolCatalogueByID(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	// This is a portal page: a chat-only tool is not listed (see
	// models.AccessibleToolQuery).
	response := make([]ToolResponse, 0, len(toolCatalogue.Tools))
	for _, tool := range toolCatalogue.Tools {
		if !tool.AppGrantable() {
			continue
		}
		response = append(response, ToolResponse{
			Type: "tool",
			ID:   strconv.FormatUint(uint64(tool.ID), 10),
			Attributes: ToolResponseAttributes{
				Name:         tool.Name,
				Description:  tool.Description,
				ToolType:     tool.ToolType,
				PrivacyScore: tool.PrivacyScore,
				Operations:   tool.GetOperations(),
				Active:       tool.Active,

				ToolGatewayAccess: toolGatewayAccess(&tool),
			},
		})
	}

	response = a.withToolGovernedMetadata(response, true)
	c.JSON(http.StatusOK, response)
}

// getUserChatHistoryRecords godoc
// @Summary Get chat history records for a user
// @Description Get the chat history records for a specific user
// @Tags common
// @Accept json
// @Produce json
// @Param user_id path int true "User ID"
// @Success 200 {array} ChatHistoryRecordResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/users/{user_id}/chat-history-records [get]
func (a *API) getUserChatHistoryRecords(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	userID, err := strconv.ParseUint(c.Param("user_id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid user ID"}}})
		return
	}

	// Ensure the user is requesting their own chat history
	if currentUser.ID != uint(userID) {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You can only access your own chat history"}}})
		return
	}

	records, _, _, err := models.ListChatHistoryRecordsByUserID(a.service.DB, uint(userID), 1, 1, true)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]ChatHistoryRecordResponse, len(records))
	for i, record := range records {
		response[i] = ChatHistoryRecordResponse{
			Type: "chat_history_record",
			ID:   strconv.FormatUint(uint64(record.ID), 10),
			Attributes: struct {
				SessionID string `json:"session_id"`
				ChatID    uint   `json:"chat_id"`
				UserID    uint   `json:"user_id"`
				Name      string `json:"name"`
			}{
				SessionID: record.SessionID,
				ChatID:    record.ChatID,
				UserID:    record.UserID,
				Name:      record.Name,
			},
		}
	}

	c.JSON(http.StatusOK, response)
}

// createUserApp godoc
// @Summary Create a new app for the authenticated user
// @Description Create a new app associated with the authenticated user, checking for catalogue access and privacy score compatibility
// @Tags common
// @Accept json
// @Produce json
// @Param app body CreateAppRequest true "App creation request"
// @Success 201 {object} AppResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps [post]
func (a *API) createUserApp(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	var req CreateAppRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: err.Error()}}})
		return
	}

	// Check if user has access to the specified datasources and LLMs
	accessibleDataSources, err := currentUser.GetAccessibleDataSources(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to retrieve accessible data sources"}}})
		return
	}

	accessibleLLMs, err := currentUser.GetAccessibleLLMs(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to retrieve accessible LLMs"}}})
		return
	}

	// Validate access to specified datasources and LLMs
	for _, dsID := range req.DataSourceIDs {
		if !containsDataSource(accessibleDataSources, dsID) {
			c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Forbidden", Detail: "User does not have access to one or more specified data sources"}}})
			return
		}
	}

	for _, llmID := range req.LLMIDs {
		if !containsLLM(accessibleLLMs, llmID) {
			c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Forbidden", Detail: "User does not have access to one or more specified LLMs"}}})
			return
		}
	}

	// Validate access to plugin resources and build selections
	var pluginResources []services.PluginResourceSelection
	if len(req.PluginResources) > 0 {
		// For non-admins, batch-fetch all accessible plugin resources in one query
		var accessibleByType map[uint]map[string]bool
		if !currentUser.IsAdmin {
			allAccessible, err := a.service.GetAllAccessiblePluginResources(currentUser.ID)
			if err != nil {
				// Fail-closed: deny if we can't check access
				c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Internal Server Error", Detail: "Failed to verify plugin resource access"}}})
				return
			}
			accessibleByType = make(map[uint]map[string]bool)
			for _, gpr := range allAccessible {
				if accessibleByType[gpr.PluginResourceTypeID] == nil {
					accessibleByType[gpr.PluginResourceTypeID] = make(map[string]bool)
				}
				accessibleByType[gpr.PluginResourceTypeID][gpr.InstanceID] = true
			}
		}

		// Batch-resolve all resource type slugs in a single query
		keys := make([]services.PluginResourceTypeKey, len(req.PluginResources))
		for i, pr := range req.PluginResources {
			keys[i] = services.PluginResourceTypeKey{PluginID: pr.PluginID, Slug: pr.ResourceTypeSlug}
		}
		typeMap, err := a.service.GetPluginResourceTypesBatch(keys)
		if err != nil {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Failed to resolve plugin resource types"}}})
			return
		}

		for _, pr := range req.PluginResources {
			key := services.PluginResourceTypeKey{PluginID: pr.PluginID, Slug: pr.ResourceTypeSlug}
			prt, ok := typeMap[key]
			if !ok {
				c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "Unknown plugin resource type: " + pr.ResourceTypeSlug}}})
				return
			}

			// Validate user has access to selected instances (fail-closed)
			if accessibleByType != nil {
				accessibleSet := accessibleByType[prt.ID]
				for _, instanceID := range pr.InstanceIDs {
					if accessibleSet == nil || !accessibleSet[instanceID] {
						c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
							Title  string `json:"title"`
							Detail string `json:"detail"`
						}{{Title: "Forbidden", Detail: "User does not have access to plugin resource instance: " + instanceID}}})
						return
					}
				}
			}

			pluginResources = append(pluginResources, services.PluginResourceSelection{
				PluginID:         pr.PluginID,
				ResourceTypeSlug: pr.ResourceTypeSlug,
				InstanceIDs:      pr.InstanceIDs,
			})
		}
	}

	// MCP server bindings are validated before the app exists so a refusal
	// leaves nothing behind.
	if len(req.MCPServerIDs) > 0 && !a.validateAppMCPBindings(c, currentUser.ID, currentUser.IsAdmin, req.LLMIDs, req.MCPServerIDs) {
		return
	}
	var modelRouterIDs, semanticRouterIDs *[]uint
	if len(req.ModelRouterIDs) > 0 {
		modelRouterIDs = &req.ModelRouterIDs
	}
	if len(req.SemanticRouterIDs) > 0 {
		semanticRouterIDs = &req.SemanticRouterIDs
	}
	if !a.validateAppRouterBindings(c, currentUser.ID, currentUser.IsAdmin, modelRouterIDs, semanticRouterIDs) {
		return
	}
	routerOpts := append(appRouterOptions(modelRouterIDs, semanticRouterIDs), services.WithSelfService())
	// Portal Apps land in the Default workspace (Workspaces B4c); the
	// portal itself shows no Workspaces. Without a Default row the App keeps
	// 0, which reads as the Default.
	if def, err := a.service.DefaultWorkspaceID(); err == nil {
		routerOpts = append(routerOpts, services.WithAppWorkspace(def))
	}

	// Create the app (with plugin resources if any)
	var app *models.App
	if len(pluginResources) > 0 {
		app, err = a.service.CreateAppWithResources(req.Name, req.Description, currentUser.ID, req.DataSourceIDs, req.LLMIDs, req.ToolIDs, nil, nil, nil, pluginResources, routerOpts...)
	} else {
		app, err = a.service.CreateApp(req.Name, req.Description, currentUser.ID, req.DataSourceIDs, req.LLMIDs, req.ToolIDs, nil, nil, nil, routerOpts...)
	}
	if err != nil {
		// Check for specific error types and return appropriate responses
		if errors.Is(err, services.ERRPrivacyScoreMismatch) {
			c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Privacy Score Mismatch", Detail: err.Error()}}})
		} else if errors.Is(err, services.ErrResourceNotAppGranted) {
			c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Resource Not Available To Apps", Detail: err.Error()}}})
		} else if he, ok := asHelperError(err); ok {
			helpers.SendErrorResponse(c, he)
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	// Log the app.Tools right after receiving from service
	slog.Info("App received from service", "appID", app.ID, "toolsCount", len(app.Tools))
	if len(app.Tools) > 0 {
		slog.Info("First tool name from service", "toolName", app.Tools[0].Name)
	}

	currentAppTools := app.Tools // Explicitly copy/reference before response construction

	if len(req.MCPServerIDs) > 0 {
		var ok bool
		if app, ok = a.applyAppMCPServers(c, app, req.MCPServerIDs); !ok {
			return
		}
	}

	// Prepare the response (use shared serializer)
	_ = currentAppTools // verified above for logging
	response := serializeApp(app)
	response.Attributes.WorkspaceID = 0 // the portal shows no Workspaces
	a.addBudgetCodes(&response)

	c.JSON(http.StatusCreated, response)
}

// portalAppSecret is the key secret the portal shows an App's owner: none
// for an agent, whose key is shown once, when it is registered (znqr.70),
// and never again.
func portalAppSecret(app *models.App, credential *models.Credential) string {
	if app.IsAgent() {
		return ""
	}
	return credential.Secret
}

// Helper functions to check if a data source or LLM is in the accessible list
func containsDataSource(dataSources []models.Datasource, id uint) bool {
	for _, ds := range dataSources {
		if ds.ID == id {
			return true
		}
	}
	return false
}

func containsLLM(llms []models.LLM, id uint) bool {
	for _, llm := range llms {
		if llm.ID == id {
			return true
		}
	}
	return false
}

// CreateAppRequest represents the request body for creating a new app
type CreateAppRequest struct {
	Name          string `json:"name" binding:"required"`
	Description   string `json:"description" binding:"required"`
	DataSourceIDs []uint `json:"data_source_ids" binding:"required"`
	LLMIDs        []uint `json:"llm_ids" binding:"required"`
	ToolIDs       []uint `json:"tool_ids" binding:"required"`
	// No budget fields: a self-service App takes its owner's team default,
	// else DEFAULT_APP_BUDGET, and only an administrator sets its budget
	// (C-M9). monthly_budget, budget_start_date and budget_period in the
	// body are ignored.
	PluginResources []PluginResourceInput `json:"plugin_resources,omitempty"`
	// MCPServerIDs binds Tyk-managed MCP servers the user's teams can see.
	MCPServerIDs []uint `json:"mcp_server_ids,omitempty"`
	// ModelRouterIDs grants Model Routers published in the user's LLM
	// catalogues (Enterprise).
	ModelRouterIDs []uint `json:"model_router_ids,omitempty"`
	// SemanticRouterIDs grants Semantic Routers published in the user's LLM
	// catalogues (Enterprise).
	SemanticRouterIDs []uint `json:"semantic_router_ids,omitempty"`
}

// getUserAccessibleDataSources godoc
// @Summary Get accessible data sources for the authenticated user
// @Description Get the list of data sources accessible to the authenticated user
// @Tags common
// @Accept json
// @Produce json
// @Success 200 {array} DatasourceResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/accessible-datasources [get]
func (a *API) getUserAccessibleDataSources(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	dataSources, err := currentUser.GetAccessibleDataSources(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]DatasourceResponse, len(dataSources))
	for i, ds := range dataSources {
		response[i] = serializeDatasource(&ds)
	}

	response = a.withDatasourceGovernedMetadata(response, true)
	c.JSON(http.StatusOK, response)
}

// getUserAccessibleLLMs godoc
// @Summary Get accessible LLMs for the authenticated user
// @Description Get the list of LLMs accessible to the authenticated user
// @Tags common
// @Accept json
// @Produce json
// @Success 200 {array} LLMResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/accessible-llms [get]
func (a *API) getUserAccessibleLLMs(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	llms, err := currentUser.GetAccessibleLLMs(a.service.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := a.withLLMGovernedMetadata(a.serializeLLMs(llms), true)

	c.JSON(http.StatusOK, response)
}

// getUserApps godoc
// @Summary Get apps for the authenticated user
// @Description Get the list of apps created by the authenticated user
// @Tags common
// @Accept json
// @Produce json
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param all query bool false "Fetch all records"
// @Success 200 {object} AppListResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps [get]
func (a *API) getUserApps(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	pageSize, pageNumber, all := getPaginationParams(c)
	sort := c.Query("sort")

	apps, totalCount, totalPages, err := a.service.ListAppsByUserID(currentUser.ID, pageSize, pageNumber, all, sort, models.ExcludeMemberApps)
	if errors.Is(err, models.ErrInvalidAppSort) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]AppResponse, len(apps))
	ptrs := make([]*AppResponse, len(apps))
	for i, app := range apps {
		response[i] = serializeApp(&app)
		response[i].Attributes.WorkspaceID = 0 // the portal shows no Workspaces
		ptrs[i] = &response[i]
	}
	a.addBudgetCodes(ptrs...)

	c.JSON(http.StatusOK, AppListResponse{
		Data: response,
		Meta: struct {
			TotalCount int64 `json:"total_count"`
			TotalPages int   `json:"total_pages"`
			PageSize   int   `json:"page_size"`
			PageNumber int   `json:"page_number"`
		}{
			TotalCount: totalCount,
			TotalPages: totalPages,
			PageSize:   pageSize,
			PageNumber: pageNumber,
		},
	})
}

// getUserAppDetails godoc
// @Summary Get details of a specific app for the authenticated user
// @Description Get the details of a specific app, including its credential, for the authenticated user
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} AppDetailResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps/{id} [get]
func (a *API) getUserAppDetails(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	appID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid app ID"}}})
		return
	}

	app, err := a.service.GetAppByID(uint(appID))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "App not found"}}})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	// Check if the current user owns the app
	if !app.OwnedBy(currentUser.ID) {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to access this app"}}})
		return
	}

	// Fetch the associated credential
	credential, err := a.service.GetCredentialByID(app.CredentialID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to retrieve app credential"}}})
		return
	}

	response := AppDetailResponse{
		Type: "app",
		ID:   strconv.FormatUint(uint64(app.ID), 10),
		Attributes: struct {
			Name            string           `json:"name"`
			Description     string           `json:"description"`
			UserID          uint             `json:"user_id"`
			CredentialID    uint             `json:"credential_id"`
			DatasourceIDs   []uint           `json:"datasource_ids"`
			LLMIDs          []uint           `json:"llm_ids"`
			ToolIDs         []uint           `json:"tool_ids"`
			MonthlyBudget   *float64         `json:"monthly_budget"`
			BudgetStartDate *time.Time       `json:"budget_start_date"`
			BudgetPeriod    string           `json:"budget_period"`
			TeamID          *uint            `json:"team_id"`
			// BudgetSource tells the portal where the budget came from: "team"
			// when the App's team hands out budgets from a pool, else empty.
			BudgetSource string `json:"budget_source,omitempty"`
			IsOrphaned   bool   `json:"is_orphaned"`
			IsActive        bool             `json:"is_active"`
			Credential      CredentialDetail `json:"credential"`
			MCPServerIDs    []uint               `json:"mcp_server_ids"`
			MCPServers      []AppMCPServerOutput `json:"mcp_servers,omitempty"`
			ModelRouterIDs  []uint                 `json:"model_router_ids"`
			ModelRouters    []AppModelRouterOutput `json:"model_routers,omitempty"`
			SemanticRouterIDs []uint                    `json:"semantic_router_ids"`
			SemanticRouters   []AppSemanticRouterOutput `json:"semantic_routers,omitempty"`
		}{
			Name:         app.Name,
			Description:  app.Description,
			UserID:       app.UserID,
			CredentialID: app.CredentialID,
			// The list endpoint already reports is_active; the detail page
			// needs it too so it can show "Disabled" as one status.
			IsActive: app.IsActive,
			DatasourceIDs: func() []uint {
				ids := make([]uint, len(app.Datasources))
				for i, ds := range app.Datasources {
					ids[i] = ds.ID
				}
				return ids
			}(),
			ToolIDs: func() []uint {
				ids := make([]uint, len(app.Tools))
				for i, tool := range app.Tools {
					ids[i] = tool.ID
				}
				return ids
			}(),
			LLMIDs: func() []uint {
				ids := make([]uint, len(app.LLMs))
				for i, llm := range app.LLMs {
					ids[i] = llm.ID
				}
				return ids
			}(),
			Credential: CredentialDetail{
				KeyID:  credential.KeyID,
				Secret: portalAppSecret(app, credential),
				Active: credential.Active,
			},
			MonthlyBudget:   app.MonthlyBudget,
			BudgetStartDate: app.BudgetStartDate,
			BudgetPeriod:    app.BudgetPeriod,
			TeamID:          app.TeamID,
			BudgetSource:    a.portalBudgetSource(app),
			IsOrphaned:      app.IsOrphaned,
		},
	}
	// Same shape as the list endpoint, so the portal app page can mount the
	// MCP access section (and its key minting) from the detail response.
	response.Attributes.MCPServerIDs, response.Attributes.MCPServers = appMCPServerOutputs(app.MCPServers)
	response.Attributes.ModelRouterIDs, response.Attributes.ModelRouters = appModelRouterOutputs(app.ModelRouters)
	response.Attributes.SemanticRouterIDs, response.Attributes.SemanticRouters = appSemanticRouterOutputs(app.SemanticRouters)

	c.JSON(http.StatusOK, response)
}

// Add this to your common.go file

// deleteUserApp godoc
// @Summary Delete an app owned by the authenticated user
// @Description Delete an app if it's owned by the authenticated user
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "App ID"
// @Success 200 {object} SuccessResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps/{id} [delete]
func (a *API) deleteUserApp(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	appID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid app ID"}}})
		return
	}

	app, err := a.service.GetAppByID(uint(appID))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "App not found"}}})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	// Check if the current user owns the app
	if !app.OwnedBy(currentUser.ID) {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to delete this app"}}})
		return
	}

	// Delete the app
	if err := a.service.DeleteApp(uint(appID)); err != nil {
		if writeProjectRefusal(c, err) {
			return
		}
		var tmpl *services.AppIsTemplateError
		if errors.As(err, &tmpl) {
			jsonError(c, http.StatusConflict, "Conflict", tmpl.Error())
			return
		}
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to delete the app"}}})
		return
	}

	c.JSON(http.StatusOK, SuccessResponse{
		Message: "App successfully deleted",
	})
}

// Add this struct if you haven't already defined it
type SuccessResponse struct {
	Message string `json:"message"`
}

// listChatHistoryRecords godoc
// @Summary List chat history records
// @Description List chat history records for a given user
// @Tags chat-history
// @Accept json
// @Produce json
// @Param user_id query int true "User ID"
// @Param page query int false "Page number"
// @Param page_size query int false "Page size"
// @Param all query bool false "Retrieve all records"
// @Success 200 {object} ChatHistoryRecordListResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /chat-history-records [get]
func (a *API) listChatHistoryRecordsForMe(c *gin.Context) {
	user, ok := c.Get("user")
	if !ok {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "Not Authorized"}}})
		return
	}

	userID := user.(*models.User).ID

	pageSize, pageNumber, all := getPaginationParams(c)

	records, totalCount, totalPages, err := a.service.ListChatHistoryRecordsByUserIDPaginated(uint(userID), pageSize, pageNumber, all)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := ChatHistoryRecordListResponse{Data: serializeChatHistoryRecords(records)}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, response)
}

// getUserAccessibleTools godoc
// @Summary Get accessible tools for the authenticated user
// @Description Get the list of tools accessible to the authenticated user based on their group memberships
// @Tags common
// @Accept json
// @Produce json
// @Param app_grantable query bool false "Only tools an App can reach (REST or MCP access on); omits chat-only tools"
// @Success 200 {array} ToolResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/accessible-tools [get]
func (a *API) getUserAccessibleTools(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		slog.Error("user not found in context", "user", user)
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	// The chat tool picker and the portal's App builder both read this list.
	// Chat offers every tool; the App builder asks for app_grantable=true so a
	// chat-only tool, which an App credential cannot reach, is left out. The
	// filter runs in SQL (models.AppGrantableToolScope).
	listTools := a.service.GetAccessibleToolsForUser
	if c.Query("app_grantable") == "true" {
		listTools = a.service.GetAppGrantableToolsForUser
	}
	tools, err := listTools(currentUser.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]ToolResponse, 0, len(tools))
	for _, tool := range tools {
		response = append(response, ToolResponse{
			Type: "tool",
			ID:   strconv.FormatUint(uint64(tool.ID), 10),
			Attributes: ToolResponseAttributes{
				Name:         tool.Name,
				Description:  tool.Description,
				ToolType:     tool.ToolType,
				PrivacyScore: tool.PrivacyScore,
				Operations:   tool.GetOperations(),
				Active:       tool.Active,
				// Note: We're not including OASSpec and AuthKey for security reasons

				ToolGatewayAccess: toolGatewayAccess(&tool),
			},
		})
	}

	response = a.withToolGovernedMetadata(response, true)
	c.JSON(http.StatusOK, response)
}

// getLastCMessagesForSession godoc
// @Summary Get last messages for a session
// @Description Get the last X messages for a given session ID, ordered from oldest to newest
// @Tags common
// @Accept json
// @Produce json
// @Param session_id path string true "Session ID"
// @Param limit query int false "Number of messages to retrieve (default 10)"
// @Success 200 {array} CMessageResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/sessions/{session_id}/messages [get]
func (a *API) getLastCMessagesForSession(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	sessionID := c.Param("session_id")
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "10"))

	// Check if the user has access to this session
	chatHistoryRecord, err := a.service.GetChatHistoryRecordBySessionID(sessionID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Session not found"}}})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	if chatHistoryRecord.UserID != currentUser.ID {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to access this session"}}})
		return
	}

	messages, err := a.service.GetLastCMessagesForSession(sessionID, limit)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: err.Error()}}})
		return
	}

	response := make([]CMessageResponse, len(messages))
	for i, msg := range messages {
		response[i] = CMessageResponse{
			Type: "cmessage",
			ID:   strconv.FormatUint(uint64(msg.ID), 10),
			Attributes: struct {
				Session   string    `json:"session"`
				Content   any       `json:"content"`
				CreatedAt time.Time `json:"created_at"`
				ChatID    uint      `json:"chat_id"`
			}{
				Session:   msg.Session,
				Content:   msg.UnmarshalContent(),
				CreatedAt: msg.CreatedAt,
				ChatID:    msg.ChatID,
			},
		}
	}

	c.JSON(http.StatusOK, response)
}

// updateChatHistoryRecordName godoc
// @Summary Update the name of a chat history record
// @Description Update the name of a chat history record for the authenticated user
// @Tags chat-history
// @Accept json
// @Produce json
// @Param session_id path string true "Session ID"
// @Param name body string true "New name for the chat history record"
// @Success 200 {object} SuccessResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/chat-history-records/{session_id}/name [put]
func (a *API) updateChatHistoryRecordName(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	sessionID := c.Param("session_id")

	var requestBody struct {
		Name string `json:"name" binding:"required"`
	}

	if err := c.ShouldBindJSON(&requestBody); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: err.Error()}}})
		return
	}

	// Get the ChatHistoryRecord
	chatHistoryRecord := &models.ChatHistoryRecord{}
	err := chatHistoryRecord.GetBySessionID(a.service.DB, sessionID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Chat history record not found"}}})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	// Check if the current user owns this chat history record
	if chatHistoryRecord.UserID != currentUser.ID {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to update this chat history record"}}})
		return
	}

	// Update the name
	err = chatHistoryRecord.UpdateName(a.service.DB, requestBody.Name)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to update chat history record name"}}})
		return
	}

	c.JSON(http.StatusOK, SuccessResponse{
		Message: "Chat history record name updated successfully",
	})
}

// getChatDefaults godoc
// @Summary Get default tools and datasource for a specific chat
// @Description Get the default tools and datasource configured for a specific chat with redacted sensitive information
// @Tags common
// @Accept json
// @Produce json
// @Param id path int true "Chat ID"
// @Success 200 {object} ChatDefaultsResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/chats/{id}/defaults [get]
func (a *API) getChatDefaults(c *gin.Context) {
	_, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}

	chatID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid chat ID"}}})
		return
	}

	// Get the chat
	chat, err := a.service.GetChatByID(uint(chatID))
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Chat not found"}}})
		} else {
			c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}}})
		}
		return
	}

	// Create simplified tool responses
	simplifiedTools := make([]SimplifiedToolResponse, 0)
	if chat.DefaultTools != nil {
		for _, tool := range chat.DefaultTools {
			simplifiedTools = append(simplifiedTools, SimplifiedToolResponse{
				ID:   tool.ID,
				Name: tool.Name,
			})
		}
	}

	// Create simplified datasource response
	var simplifiedDataSource *SimplifiedDataSourceResponse
	if chat.DefaultDataSource != nil {
		simplifiedDataSource = &SimplifiedDataSourceResponse{
			ID:   chat.DefaultDataSource.ID,
			Name: chat.DefaultDataSource.Name,
		}
	}

	response := ChatDefaultsResponse{
		Type: "chat_defaults",
		ID:   strconv.FormatUint(chatID, 10),
		Attributes: struct {
			Name                string                        `json:"name"`
			DefaultDataSource   *SimplifiedDataSourceResponse `json:"default_data_source"`
			DefaultTools        []SimplifiedToolResponse      `json:"default_tools"`
			SupportsTools       bool                          `json:"supports_tools"`
			RagResultsPerSource int                           `json:"rag_results_per_source"`
		}{
			Name:                chat.Name,
			DefaultDataSource:   simplifiedDataSource,
			DefaultTools:        simplifiedTools,
			SupportsTools:       chat.SupportsTools,
			RagResultsPerSource: chat.RagResultsPerSource,
		},
	}

	c.JSON(http.StatusOK, response)
}

type ChatDefaultsResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name                string                        `json:"name"`
		DefaultDataSource   *SimplifiedDataSourceResponse `json:"default_data_source"`
		DefaultTools        []SimplifiedToolResponse      `json:"default_tools"`
		SupportsTools       bool                          `json:"supports_tools"`
		RagResultsPerSource int                           `json:"rag_results_per_source"`
	} `json:"attributes"`
}

// SimplifiedToolResponse represents a redacted version of tool information
type SimplifiedToolResponse struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// SimplifiedDataSourceResponse represents a redacted version of datasource information
type SimplifiedDataSourceResponse struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// getUserAppUsage godoc
// @Summary Get app usage analytics for portal user
// @Description Get token usage and cost analytics for a user's app
// @Tags portal-analytics
// @Accept json
// @Produce json
// @Param id path string true "App ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} models.MultiAxisChartData
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps/{id}/analytics/usage [get]
func (a *API) getUserAppUsage(c *gin.Context) {
	// Get current user
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	// Parse app ID from URL path
	appID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid app ID"}}})
		return
	}

	// Validate user owns the app
	app, err := a.service.GetAppByID(uint(appID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Not Found", Detail: "App not found"}}})
		return
	}

	if !app.OwnedBy(currentUser.ID) {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to access this app's analytics"}}})
		return
	}

	// Parse date range
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: err.Error()}}})
		return
	}

	// Get analytics data
	appIDPtr := uint(appID)
	chartData, err := analytics.GetUsage(a.service.DB, startDate, endDate, "", nil, &appIDPtr, nil, "")
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to get usage analytics"}}})
		return
	}

	c.JSON(http.StatusOK, chartData)
}

// getUserAppInteractions godoc
// @Summary Get app interactions analytics for portal user
// @Description Get interaction analytics for a user's app
// @Tags portal-analytics
// @Accept json
// @Produce json
// @Param id path string true "App ID"
// @Param start_date query string true "Start date (YYYY-MM-DD)"
// @Param end_date query string true "End date (YYYY-MM-DD)"
// @Success 200 {object} analytics.ChartData
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps/{id}/analytics/interactions [get]
func (a *API) getUserAppInteractions(c *gin.Context) {
	// Get current user
	user, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not found in context"}}})
		return
	}
	currentUser := user.(*models.User)

	// Parse app ID from URL path
	appID, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "Invalid app ID"}}})
		return
	}

	// Validate user owns the app
	app, err := a.service.GetAppByID(uint(appID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Not Found", Detail: "App not found"}}})
		return
	}

	if !app.OwnedBy(currentUser.ID) {
		c.JSON(http.StatusForbidden, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Forbidden", Detail: "You don't have permission to access this app's analytics"}}})
		return
	}

	// Parse date range
	startDate, endDate, err := getDateRange(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: err.Error()}}})
		return
	}

	// Get analytics data
	chartData, err := analytics.GetAppInteractionsOverTime(a.service.DB, startDate, endDate, uint(appID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Internal Server Error", Detail: "Failed to get interactions analytics"}}})
		return
	}

	c.JSON(http.StatusOK, chartData)
}
