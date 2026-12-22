package api

import (
	"github.com/TykTechnologies/midsommar/v2/models/wsstamp"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// @Summary Create a new tool
// @Description Create a new tool with the provided information
// @Tags tools
// @Accept json
// @Produce json
// @Param tool body ToolInput true "Tool information"
// @Success 201 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools [post]
// @Security BearerAuth
func (a *API) createTool(c *gin.Context) {
	var input ToolInput
	// Bound with the body kept, so workspace_id can be read from it too.
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		fmt.Printf("Error binding JSON: %v\n", err)
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	if input.Data.Attributes.Name == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Name is required"}},
		})
		return
	}

	if input.Data.Attributes.ToolType == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Tool type is required"}},
		})
		return
	}

	if !validatePrivacyScore(c, input.Data.Attributes.PrivacyScore) {
		return
	}
	if input.Data.Attributes.ToolType == models.ToolTypeREST {
		if len(input.Data.Attributes.OASSpec) == 0 {
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: "OAS spec is required for REST tools"}},
			})
			return
		}
	}

	if err := services.ValidateToolOASSpec(input.Data.Attributes.ToolType, input.Data.Attributes.OASSpec); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// The write checks, shared with PATCH and PUT by external_id; the
	// Workspace the tool lands in (decision D5) and its live state.
	workspaceID, wantActive, ok := a.checkToolWrite(c, toolWrite{
		AuthKey:               input.Data.Attributes.AuthKey,
		TracingContentModeMax: input.Data.Attributes.TracingContentModeMax,
		AllowInternalHost:     input.Data.Attributes.AllowInternalHost,
		Active:                input.Data.Attributes.Active,
		Namespace:             input.Data.Attributes.Namespace,
		GovernedMetadata:      input.Data.Attributes.GovernedMetadata,
	})
	if !ok {
		return
	}
	allowInternal := input.Data.Attributes.AllowInternalHost != nil && *input.Data.Attributes.AllowInternalHost
	// Optional data.attributes.external_id and managed_by (TAS-49).
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindTool, "", err)
		return
	}
	if !refuseApplyOnlyRefs(c, "tools", "filter_external_ids", "dependency_external_ids") {
		return
	}

	// Refuse an impossible access-method request before anything is written.
	if err := applyToolAccessInput(&models.Tool{ToolType: input.Data.Attributes.ToolType},
		input.Data.Attributes.RESTAccessEnabled, input.Data.Attributes.MCPAccessEnabled); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// Create the tool via the service layer, fully configured in one step
	// (operations, namespace, live state and access methods), so its hooks
	// and the single created event describe the tool as it will be served.
	// Includes auto-assignment to the Default catalogue.
	tool, err := a.service.CreateToolWithOptions(
		a.config.DB.WithContext(wsstamp.WithWorkspace(c.Request.Context(), workspaceID)),
		input.Data.Attributes.Name,
		input.Data.Attributes.Description,
		input.Data.Attributes.ToolType,
		input.Data.Attributes.OASSpec,
		input.Data.Attributes.PrivacyScore,
		input.Data.Attributes.AuthSchemaName,
		input.Data.Attributes.AuthKey,
		services.ToolCreateOptions{
			Operations:        input.Data.Attributes.Operations,
			Namespace:         input.Data.Attributes.Namespace,
			Active:            &wantActive,
			RESTAccessEnabled: input.Data.Attributes.RESTAccessEnabled,
			MCPAccessEnabled:  input.Data.Attributes.MCPAccessEnabled,
			TracingContentModeMax: input.Data.Attributes.TracingContentModeMax,
			AllowInternalHost:     allowInternal,
			ExternalRef:           ref,
		},
	)
	if respondToolSlugConflict(c, err) {
		return
	}
	if err != nil && externalRefWriteError(err) {
		a.writeExternalIDError(c, services.ExternalKindTool, ref.ExternalID, err)
		return
	}
	if isWorkspaceNotFound(err) {
		invalidWorkspace(c)
		return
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

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(tool.ID), input.Data.Attributes.GovernedMetadata)
	c.JSON(http.StatusCreated, dataWithMeta(a.withToolGovernedMetadataOne(serializeTool(tool, a.config.DB)), meta))
}

// @Summary Get a tool by ID
// @Description Get details of a tool by its ID
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /tools/{id} [get]
// @Security BearerAuth
func (a *API) getTool(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": a.withToolGovernedMetadataOne(serializeTool(tool, a.config.DB))})
}

// @Summary Update a tool
// @Description Update an existing tool's information
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param tool body ToolInput true "Updated tool information"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id} [patch]
// @Security BearerAuth
func (a *API) updateTool(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	var input ToolInput
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// Get existing tool
	tool, err := a.service.GetToolByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}
	present, err := boundAttributeKeys(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	if err := mergeToolPatch(&input, tool, present); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}
	// Write in the tool's Workspace; a changed workspace_id is a move.
	requested, ok := boundWorkspaceID(c)
	if !ok {
		return
	}
	moveTo, ok := a.checkObjectUpdate(c, "tools", tool.WorkspaceID, requested)
	if !ok {
		return
	}
	refsIn := tool.WorkspaceID
	if moveTo != nil {
		refsIn = *moveTo
	}

	// Only a changed spec (or type) is checked, so a tool stored with a bad
	// spec before validation existed can still be renamed or deactivated.
	if input.Data.Attributes.OASSpec != tool.OASSpec || input.Data.Attributes.ToolType != tool.ToolType {
		if err := services.ValidateToolOASSpec(input.Data.Attributes.ToolType, input.Data.Attributes.OASSpec); err != nil {
			c.JSON(http.StatusBadRequest, ErrorResponse{
				Errors: []struct {
					Title  string `json:"title"`
					Detail string `json:"detail"`
				}{{Title: "Bad Request", Detail: err.Error()}},
			})
			return
		}
	}
	if !validatePrivacyScore(c, input.Data.Attributes.PrivacyScore) {
		return
	}

	// The write checks, shared with POST and PUT by external_id, on the
	// tool as stored.
	if _, _, ok := a.checkToolWrite(c, toolWrite{
		Stored: tool, Workspace: refsIn,
		AuthKey:               input.Data.Attributes.AuthKey,
		OASSpec:               input.Data.Attributes.OASSpec,
		TracingContentModeMax: input.Data.Attributes.TracingContentModeMax,
		AllowInternalHost:     input.Data.Attributes.AllowInternalHost,
		Active:                input.Data.Attributes.Active,
		Namespace:             input.Data.Attributes.Namespace,
		GovernedMetadata:      input.Data.Attributes.GovernedMetadata,
	}); !ok {
		return
	}

	// Update fields
	before := *tool
	if input.Data.Attributes.Active != nil {
		tool.Active = *input.Data.Attributes.Active
	}
	tool.Name = input.Data.Attributes.Name
	tool.Description = input.Data.Attributes.Description
	tool.ToolType = input.Data.Attributes.ToolType
	tool.OASSpec = input.Data.Attributes.OASSpec
	tool.PrivacyScore = input.Data.Attributes.PrivacyScore
	tool.AuthSchemaName = input.Data.Attributes.AuthSchemaName
	if input.Data.Attributes.AuthKey != services.REDACTED_VALUE {
		tool.AuthKey = input.Data.Attributes.AuthKey
	}
	if moveTo != nil && !a.requireSecretRefsStayIn(c, *moveTo, map[string]string{"auth_key": tool.AuthKey}) {
		return
	}
	tool.Namespace = input.Data.Attributes.Namespace
	if input.Data.Attributes.TracingContentModeMax != nil {
		tool.TracingContentModeMax = *input.Data.Attributes.TracingContentModeMax
	}
	// New hosts clear the switch unless the request sets it again (C-M6;
	// checkToolWrite let only an administrator retarget it).
	services.ClearAllowInternalHostIfRetargeted(&before, tool)
	if input.Data.Attributes.AllowInternalHost != nil {
		tool.AllowInternalHost = *input.Data.Attributes.AllowInternalHost
	}

	// Access methods; an omitted switch keeps its value.
	if err := applyToolAccessInput(tool, input.Data.Attributes.RESTAccessEnabled, input.Data.Attributes.MCPAccessEnabled); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// Update operations
	tool.AvailableOperations = ""
	for _, op := range input.Data.Attributes.Operations {
		tool.AddOperation(op)
	}

	// data.attributes.external_id can be set once, while the tool has none
	// (adoption, TAS-49); omitted, the stored one is kept.
	ref, err := bindExternalRef(c)
	if err != nil {
		a.writeExternalIDError(c, services.ExternalKindTool, "", err)
		return
	}
	if !refuseApplyOnlyRefs(c, "tools", "filter_external_ids", "dependency_external_ids") {
		return
	}
	if ref.ExternalID != "" {
		tool.ExternalID = ref.ExternalID
	}
	if ref.ManagedBy != "" {
		tool.ManagedBy = ref.ManagedBy
	}

	// The move goes first, so the stored Workspace matches the checks
	// made against the destination; a failed update puts it back.
	finishMove, ok := a.beginMove(c, &models.Tool{}, tool.ID, tool.WorkspaceID, moveTo)
	if !ok {
		return
	}
	updated := false
	defer func() { finishMove(updated) }()
	// Save changes
	if err := tool.Update(a.config.DB); err != nil {
		if respondToolSlugConflict(c, err) {
			return
		}
		if externalRefWriteError(err) {
			a.writeExternalIDError(c, services.ExternalKindTool, ref.ExternalID, err)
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
	if moveTo != nil {
		tool.WorkspaceID = *moveTo
	}
	updated = true
	if a.service != nil {
		var actorID uint
		if u := actingUser(c); u != nil {
			actorID = u.ID
		}
		a.service.ToolUpdated(c.Request.Context(), tool.ID, actorID)
	}
	a.emitToolUpdated(tool)

	meta := a.persistGovernedMetadata(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(tool.ID), input.Data.Attributes.GovernedMetadata)
	c.JSON(http.StatusOK, dataWithMeta(a.withToolGovernedMetadataOne(serializeTool(tool, a.config.DB)), meta))
}

// @Summary Delete a tool
// @Description Delete a tool by its ID
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 204 "No Content"
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id} [delete]
// @Security BearerAuth
func (a *API) deleteTool(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	err = a.service.DeleteTool(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}
	a.removeGovernedMetadata(c, models.GovernedObjectTypeTool, models.BuiltinObjectID(uint(id)))

	c.Status(http.StatusNoContent)
}

// @Summary Get all tools
// @Description Get a list of all tools
// @Tags tools
// @Accept json
// @Produce json
// @Param search query string false "Case-insensitive substring match on name and description fields"
// @Param sort query string false "Sort field, prefix with - for descending. One of: id, name, created_at, updated_at, privacy_score, active"
// @Param external_id query string false "Only the object with this caller-defined external_id (declarative management)"
// @Success 200 {array} ToolResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools [get]
// @Security BearerAuth
func (a *API) getAllTools(c *gin.Context) {
	pageSize, pageNumber, all := getPaginationParams(c)
	opts, ok := parseListQuery(c, toolSortFields)
	if !ok {
		return
	}

	if opts.Filters, ok = a.listWorkspaceScopes(c, "tools", ""); !ok {
		return
	}
	// ?external_id= (TAS-49).
	extFilter, ok := externalIDListFilter(c)
	if !ok {
		return
	}
	if extFilter != nil {
		opts.Filters = append(opts.Filters, extFilter)
	}
	tools, totalCount, totalPages, err := a.service.GetAllTools(pageSize, pageNumber, all, opts)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.Header("X-Total-Count", strconv.FormatInt(totalCount, 10))
	c.Header("X-Total-Pages", strconv.Itoa(totalPages))
	c.JSON(http.StatusOK, gin.H{"data": a.withToolGovernedMetadata(serializeTools(tools, a.config.DB), false)})
}

// @Summary Get tools by type
// @Description Get a list of tools of a specific type
// @Tags tools
// @Accept json
// @Produce json
// @Param type query string true "Tool Type"
// @Success 200 {array} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/by-type [get]
// @Security BearerAuth
func (a *API) getToolsByType(c *gin.Context) {
	toolType := c.Query("type")
	if toolType == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Tool type is required"}},
		})
		return
	}

	filters, ok := a.listWorkspaceScopes(c, "tools", "")
	if !ok {
		return
	}
	tools, err := a.service.GetToolsByType(toolType, filters...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTools(tools, a.config.DB)})
}

// @Summary Search tools
// @Description Search for tools by name or description
// @Tags tools
// @Accept json
// @Produce json
// @Param query query string true "Search Query"
// @Success 200 {array} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/search [get]
// @Security BearerAuth
func (a *API) searchTools(c *gin.Context) {
	query := c.Query("query")
	if query == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Search query is required"}},
		})
		return
	}

	filters, ok := a.listWorkspaceScopes(c, "tools", "")
	if !ok {
		return
	}
	tools, err := a.service.SearchTools(query, filters...)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTools(tools, a.config.DB)})
}

// bindOperationName reads the operation name from the request body, accepting
// either the JSON:API envelope or the bare form:
//
//	{"data": {"attributes": {"operation": "getExchangeRate"}}}
//	{"operation": "getExchangeRate"}
//
// The bare form is the natural reading of the endpoint name and what most
// people reach for when scripting the API. It used to bind to an empty
// OperationInput, and the handler then returned 200 with the serialised tool
// having changed nothing — leaving a Tool with no enabled operations, which is
// inert but looks fine until AsTool errors or getMCPServerForTool reports
// "tool has no whitelisted operations", neither of which points back here.
func bindOperationName(c *gin.Context) (string, error) {
	var body struct {
		// Bare form.
		Operation string `json:"operation"`
		// JSON:API envelope.
		Data *struct {
			Type       string `json:"type"`
			Attributes struct {
				Operation string `json:"operation"`
			} `json:"attributes"`
		} `json:"data"`
	}

	if err := c.ShouldBindJSON(&body); err != nil {
		return "", err
	}

	operation := body.Operation
	if body.Data != nil && body.Data.Attributes.Operation != "" {
		operation = body.Data.Attributes.Operation
	}

	if operation == "" {
		return "", errors.New(`operation is required: send {"operation":"<operationId>"} ` +
			`or {"data":{"attributes":{"operation":"<operationId>"}}}`)
	}
	return operation, nil
}

// @Summary Add operation to tool
// @Description Add an operation to a specific tool. The body may use the JSON:API envelope ({"data":{"attributes":{"operation":"..."}}}) or the bare form ({"operation":"..."}).
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param operation body OperationInput true "Operation to add"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/operations [post]
// @Security BearerAuth
func (a *API) addOperationToTool(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	operation, err := bindOperationName(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err = a.service.AddOperationToTool(uint(id), operation)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Remove operation from tool
// @Description Remove an operation from a specific tool. The body may use the JSON:API envelope ({"data":{"attributes":{"operation":"..."}}}) or the bare form ({"operation":"..."}).
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param operation body OperationInput true "Operation to remove"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/operations [delete]
// @Security BearerAuth
func (a *API) removeOperationFromTool(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	operation, err := bindOperationName(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err = a.service.RemoveOperationFromTool(uint(id), operation)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(id))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Get tool operations
// @Description Get all operations associated with a specific tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {object} OperationsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/operations [get]
// @Security BearerAuth
func (a *API) getToolOperations(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	operations, err := a.service.GetToolOperations(uint(id))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": OperationsResponse{Operations: operations}})
}

// api/tool_handlers.go

// Add these new handlers to the existing file:

// @Summary Add FileStore to Tool
// @Description Add a FileStore to a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filestore_id path int true "FileStore ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filestores/{filestore_id} [post]
// @Security BearerAuth
func (a *API) addFileStoreToTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	fileStoreID, err := strconv.ParseUint(c.Param("filestore_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filestore ID"}},
		})
		return
	}

	err = a.service.AddFileStoreToTool(uint(toolID), uint(fileStoreID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Remove FileStore from Tool
// @Description Remove a FileStore from a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filestore_id path int true "FileStore ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filestores/{filestore_id} [delete]
// @Security BearerAuth
func (a *API) removeFileStoreFromTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	fileStoreID, err := strconv.ParseUint(c.Param("filestore_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filestore ID"}},
		})
		return
	}

	err = a.service.RemoveFileStoreFromTool(uint(toolID), uint(fileStoreID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Get Tool FileStores
// @Description Get all FileStores associated with a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {array} FileStoreResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filestores [get]
// @Security BearerAuth
func (a *API) getToolFileStores(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	fileStores, err := a.service.GetToolFileStores(uint(toolID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeFileStores(fileStores)})
}

// @Summary Set Tool FileStores
// @Description Replace all FileStore associations for a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filestore_ids body []int true "Array of FileStore IDs"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filestores [put]
// @Security BearerAuth
func (a *API) setToolFileStores(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	var fileStoreIDs []uint
	if err := c.ShouldBindJSON(&fileStoreIDs); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err = a.service.SetToolFileStores(uint(toolID), fileStoreIDs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Add Filter to Tool
// @Description Add a Filter to a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filter_id path int true "Filter ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filters/{filter_id} [post]
// @Security BearerAuth
func (a *API) addFilterToTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	filterID, err := strconv.ParseUint(c.Param("filter_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filter ID"}},
		})
		return
	}

	err = a.service.AddFilterToTool(uint(toolID), uint(filterID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Remove Filter from Tool
// @Description Remove a Filter from a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filter_id path int true "Filter ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filters/{filter_id} [delete]
// @Security BearerAuth
func (a *API) removeFilterFromTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	filterID, err := strconv.ParseUint(c.Param("filter_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid filter ID"}},
		})
		return
	}

	err = a.service.RemoveFilterFromTool(uint(toolID), uint(filterID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Get Tool Filters
// @Description Get all Filters associated with a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {array} FilterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filters [get]
// @Security BearerAuth
func (a *API) getToolFilters(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	filters, err := a.service.GetToolFilters(uint(toolID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeFiltersForTool(filters)})
}

// @Summary Set Tool Filters
// @Description Replace all Filter associations for a specific Tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param filter_ids body []int true "Array of Filter IDs"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/filters [put]
// @Security BearerAuth
func (a *API) setToolFilters(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	var filterIDs []uint
	if err := c.ShouldBindJSON(&filterIDs); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err = a.service.SetToolFilters(uint(toolID), filterIDs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

func serializeFiltersForTool(filters []models.Filter) []FilterResponse {
	result := make([]FilterResponse, len(filters))
	for i, filter := range filters {
		result[i] = FilterResponse{
			Type: "filters",
			ID:   strconv.FormatUint(uint64(filter.ID), 10),
			Attributes: toFilterResponse(&filter).Attributes,
		}
	}
	return result
}

func serializeTool(tool *models.Tool, db *gorm.DB) ToolResponse {
	fileStores, _ := tool.GetFileStores(db)
	filters, _ := tool.GetFilters(db)
	dependencies, _ := tool.GetDependencies(db)

	response := ToolResponse{
		Type: "tools",
		ID:   strconv.FormatUint(uint64(tool.ID), 10),
		Attributes: ToolResponseAttributes{
			Name:           tool.Name,
			Description:    tool.Description,
			ToolType:       tool.ToolType,
			OASSpec:        tool.OASSpec,
			PrivacyScore:   tool.PrivacyScore,
			Operations:     tool.GetOperations(),
			AuthKey:        services.REDACTED_VALUE,
			HasAuthKey:     tool.AuthKey != "",
			AuthSchemaName: tool.AuthSchemaName,
			Active:         tool.Active,
			Namespace:      tool.Namespace,
			AllowInternalHost: tool.AllowInternalHost,
			WorkspaceID:       responseWorkspaceIDFrom(db, tool.WorkspaceID),
			FileStores:     serializeFileStores(fileStores),
			Filters:        serializeFiltersForTool(filters),
			Dependencies:   serializeToolsPointers(dependencies, db),

			TracingContentModeMax: tool.TracingContentModeMax,

			ToolGatewayAccess:     toolGatewayAccess(tool),
			ExternalRefAttributes: externalRefAttributes(tool.ExternalRef, tool.UpdatedAt),
		},
	}

	return response
}

func serializeTools(tools []models.Tool, db *gorm.DB) []ToolResponse {
	result := make([]ToolResponse, len(tools))
	for i, tool := range tools {
		result[i] = serializeTool(&tool, db)
	}
	return result
}

func serializeToolsPointers(tools []*models.Tool, db *gorm.DB) []ToolResponse {
	result := make([]ToolResponse, len(tools))
	for i, tool := range tools {
		result[i] = serializeTool(tool, db)
	}
	return result
}

// serializeToolSlim returns a tool response without sensitive/large fields
// Used for entitlements and other contexts where the full spec isn't needed
func serializeToolSlim(tool *models.Tool, db *gorm.DB) ToolResponse {
	fileStores, _ := tool.GetFileStores(db)
	filters, _ := tool.GetFilters(db)
	dependencies, _ := tool.GetDependencies(db)

	response := ToolResponse{
		Type: "tools",
		ID:   strconv.FormatUint(uint64(tool.ID), 10),
		Attributes: ToolResponseAttributes{
			Name:           tool.Name,
			Description:    tool.Description,
			ToolType:       tool.ToolType,
			OASSpec:        "", // Omit large OAS spec
			PrivacyScore:   tool.PrivacyScore,
			Operations:     tool.GetOperations(),
			AuthKey:        services.REDACTED_VALUE,
			HasAuthKey:     tool.AuthKey != "",
			AuthSchemaName: tool.AuthSchemaName,
			Active:         tool.Active,
			Namespace:      tool.Namespace,
			AllowInternalHost: tool.AllowInternalHost,
			FileStores:     serializeFileStores(fileStores),
			Filters:        serializeFiltersForTool(filters),
			Dependencies:   serializeToolsPointersSlim(dependencies, db),

			ToolGatewayAccess:     toolGatewayAccess(tool),
			ExternalRefAttributes: externalRefAttributes(tool.ExternalRef, tool.UpdatedAt),
		},
	}

	return response
}

func serializeToolsSlim(tools []models.Tool, db *gorm.DB) []ToolResponse {
	result := make([]ToolResponse, len(tools))
	for i, tool := range tools {
		result[i] = serializeToolSlim(&tool, db)
	}
	return result
}

func serializeToolsPointersSlim(tools []*models.Tool, db *gorm.DB) []ToolResponse {
	result := make([]ToolResponse, len(tools))
	for i, tool := range tools {
		result[i] = serializeToolSlim(tool, db)
	}
	return result
}

// @Summary Add dependency to tool
// @Description Add a dependency to a specific tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param dependency_id path int true "Dependency ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/dependencies/{dependency_id} [post]
// @Security BearerAuth
func (a *API) addDependencyToTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	dependencyID, err := strconv.ParseUint(c.Param("dependency_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid dependency ID"}},
		})
		return
	}

	err = a.service.AddDependencyToTool(uint(toolID), uint(dependencyID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Remove dependency from tool
// @Description Remove a dependency from a specific tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param dependency_id path int true "Dependency ID"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/dependencies/{dependency_id} [delete]
// @Security BearerAuth
func (a *API) removeDependencyFromTool(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	dependencyID, err := strconv.ParseUint(c.Param("dependency_id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid dependency ID"}},
		})
		return
	}

	err = a.service.RemoveDependencyFromTool(uint(toolID), uint(dependencyID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary Get tool dependencies
// @Description Get all dependencies associated with a specific tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {object} DependencyListResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/dependencies [get]
// @Security BearerAuth
func (a *API) getToolDependencies(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	dependencies, err := a.service.GetToolDependencies(uint(toolID))
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeToolsPointers(dependencies, a.config.DB)})
}

// @Summary Set tool dependencies
// @Description Replace all dependencies for a specific tool
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param dependency_ids body []int true "Array of dependency IDs"
// @Success 200 {object} ToolResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/dependencies [put]
// @Security BearerAuth
func (a *API) setToolDependencies(c *gin.Context) {
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	var dependencyIDs []uint
	if err := c.ShouldBindJSON(&dependencyIDs); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err = a.service.SetToolDependencies(uint(toolID), dependencyIDs)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	tool, err := a.service.GetToolByID(uint(toolID))
	if err != nil {
		c.JSON(http.StatusNotFound, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Not Found", Detail: "Tool not found"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": serializeTool(tool, a.config.DB)})
}

// @Summary List Tool Operations from OpenAPI Spec
// @Description List all operations available in the tool's OpenAPI specification
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Success 200 {object} OperationsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/spec-operations [get]
// @Security BearerAuth
func (a *API) listToolSpecOperations(c *gin.Context) {
	startTime := time.Now()
	defer func() {
		duration := time.Since(startTime)
		if duration > 200*time.Millisecond {
			log.Printf("SLOW API: listToolSpecOperations took %v", duration)
		}
	}()
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	operations, err := a.service.ListToolOperationsFromSpec(uint(toolID))
	if errors.Is(err, services.ErrInvalidToolSpec) {
		// A spec stored before create/update validated it: the tool needs a
		// new spec, which is not a server fault.
		c.JSON(http.StatusUnprocessableEntity, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Unprocessable Entity", Detail: err.Error()}},
		})
		return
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

	c.JSON(http.StatusOK, gin.H{
		"data": struct {
			Type       string   `json:"type"`
			Operations []string `json:"operations"`
		}{
			Type:       "spec-operations",
			Operations: operations,
		},
	})
}

// CallOperationInput represents the input for calling a tool operation
type CallOperationInput struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			OperationID string                 `json:"operation_id"`
			Parameters  map[string][]string    `json:"parameters"`
			Payload     map[string]interface{} `json:"payload"`
			Headers     map[string][]string    `json:"headers"`
		} `json:"attributes"`
	} `json:"data"`
}

// @Summary Call Tool Operation
// @Description Call an operation from the tool's OpenAPI specification
// @Tags tools
// @Accept json
// @Produce json
// @Param id path int true "Tool ID"
// @Param operation body CallOperationInput true "Operation details"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /tools/{id}/call-operation [post]
// @Security BearerAuth
func (a *API) callToolOperation(c *gin.Context) {
	startTime := time.Now()
	defer func() {
		duration := time.Since(startTime)
		if duration > 1*time.Second {
			log.Printf("SLOW API: callToolOperation took %v", duration)
		}
	}()
	toolID, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid tool ID"}},
		})
		return
	}

	var input CallOperationInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// Only the headers the operation declares reach the tool (TAS-91, C-L4).
	result, err := a.service.CallToolOperationFromCaller(
		c.Request.Context(),
		uint(toolID),
		input.Data.Attributes.OperationID,
		input.Data.Attributes.Parameters,
		input.Data.Attributes.Payload,
		input.Data.Attributes.Headers,
	)
	if err != nil {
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

// respondToolSlugConflict answers 409 for a tool name whose slug another tool
// already has (models.SlugConflictError) and reports whether it did.
func respondToolSlugConflict(c *gin.Context, err error) bool {
	if !errors.Is(err, models.ErrSlugConflict) {
		return false
	}
	c.JSON(http.StatusConflict, ErrorResponse{
		Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Conflict", Detail: err.Error()}},
	})
	return true
}
