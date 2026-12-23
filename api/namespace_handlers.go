//go:build enterprise
// +build enterprise

package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/gin-gonic/gin"
)

// NamespaceResponse represents a namespace in API responses
type NamespaceResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		Name       string `json:"name"`
		EdgeCount  int64  `json:"edge_count"`
		LLMCount   int64  `json:"llm_count"`
		AppCount   int64  `json:"app_count"`
		TokenCount int64  `json:"token_count"`
		// Licensed is false for a namespace holding no licensed slot: its
		// edges get no configuration and are not push targets.
		Licensed bool `json:"licensed"`
	} `json:"attributes"`
}

// NamespaceListResponse represents a list of namespaces
type NamespaceListResponse struct {
	Data []NamespaceResponse `json:"data"`
}

// ReloadResponse represents a reload operation response
type ReloadResponse struct {
	Type       string `json:"type"`
	ID         string `json:"id"`
	Attributes struct {
		OperationID     string `json:"operation_id"`
		TargetNamespace string `json:"target_namespace"`
		Status          string `json:"status"`
		Message         string `json:"message"`
	} `json:"attributes"`
}

// @Summary List namespaces
// @Description Get a list of available namespaces with statistics (Enterprise; 402 in Community Edition)
// @Tags namespaces
// @Accept json
// @Produce json
// @Success 200 {object} NamespaceListResponse
// @Failure 500 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse "Community Edition"
// @Router /namespaces [get]
// @Security BearerAuth
func (a *API) listNamespaces(c *gin.Context) {
	namespaces, err := a.service.NamespaceService.ListNamespaces()
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// One query for which namespaces' edges are licensed (rather than one
	// licence check per namespace). A namespace with no edge has nothing to
	// gate and is reported licensed.
	var licensedNamespaces []string
	if err := a.service.EntitlementsService().LicensedNamespaceScope(a.service.DB.Model(&models.EdgeInstance{})).
		Distinct("namespace").Pluck("namespace", &licensedNamespaces).Error; err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return
	}
	licensed := make(map[string]bool, len(licensedNamespaces))
	for _, ns := range licensedNamespaces {
		licensed[models.CanonicalNamespace(ns)] = true
	}

	response := NamespaceListResponse{
		Data: make([]NamespaceResponse, len(namespaces)),
	}

	for i, ns := range namespaces {
		response.Data[i] = NamespaceResponse{
			Type: "namespaces",
			ID:   ns.Name,
			Attributes: struct {
				Name       string `json:"name"`
				EdgeCount  int64  `json:"edge_count"`
				LLMCount   int64  `json:"llm_count"`
				AppCount   int64  `json:"app_count"`
				TokenCount int64  `json:"token_count"`
				Licensed   bool   `json:"licensed"`
			}{
				Name:       ns.Name,
				EdgeCount:  ns.EdgeCount,
				LLMCount:   ns.LLMCount,
				AppCount:   ns.AppCount,
				TokenCount: ns.TokenCount,
				Licensed:   ns.EdgeCount == 0 || licensed[models.CanonicalNamespace(ns.Name)],
			},
		}
	}

	c.JSON(http.StatusOK, response)
}

// @Summary Trigger namespace reload
// @Description Push the current configuration to every edge in a namespace (connected, registered, or offline for less than 5 minutes; offline edges are waited for until the push's deadline). Returns the push operation (ID "push-..."); follow it with GET /api/v1/reload-operations/{operation_id}/status. 409 when the namespace has no edge to push to (up to v2.2: 404). Enterprise; 402 in Community Edition.
// @Tags namespaces
// @Accept json
// @Produce json
// @Param namespace path string true "Namespace name (use 'global' for global namespace)"
// @Success 202 {object} ReloadResponse
// @Failure 400 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Param body body PushPreconditionInput false "Optional push precondition (Enterprise Workspaces): refuse the push while changes from outside this Workspace are pending"
// @Failure 409 {object} PushStainedBody "push_stained (only_workspace_id), or no edges to push to"
// @Failure 422 {object} ErrorResponse "only_workspace_id names no Workspace"
// @Failure 402 {object} ErrorResponse "Community Edition"
// @Router /namespaces/{namespace}/reload [post]
// @Security BearerAuth
func (a *API) triggerNamespaceReload(c *gin.Context) {
	namespace := c.Param("namespace")

	// Security: Validate namespace parameter
	if err := validateNamespace(namespace); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	res, ok := a.push(c, func(only ...uint) (*pushes.Result, error) {
		return a.service.NamespaceService.TriggerNamespaceReload(namespace, initiatedBy(c), only...)
	})
	if !ok {
		return
	}
	pushAccepted(c, res)
}

// @Summary Get edges in namespace
// @Description Get all edge instances in a specific namespace (Enterprise; 402 in Community Edition)
// @Tags namespaces
// @Accept json
// @Produce json
// @Param namespace path string true "Namespace name (use 'global' for global namespace)"
// @Success 200 {object} EdgeListResponse
// @Failure 500 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse "Community Edition"
// @Router /namespaces/{namespace}/edges [get]
// @Security BearerAuth
func (a *API) getNamespaceEdges(c *gin.Context) {
	namespace := c.Param("namespace")

	// Security: Validate namespace parameter
	if err := validateNamespace(namespace); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	edges, err := a.service.NamespaceService.GetEdgesInNamespace(namespace)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	// Serialize response
	response := EdgeListResponse{
		Data: make([]EdgeResponse, len(edges)),
		Meta: struct {
			TotalCount int64 `json:"total_count"`
			TotalPages int   `json:"total_pages"`
			PageSize   int   `json:"page_size"`
			PageNumber int   `json:"page_number"`
		}{
			TotalCount: int64(len(edges)),
			TotalPages: 1,
			PageSize:   len(edges),
			PageNumber: 1,
		},
	}

	for i, edge := range edges {
		response.Data[i] = serializeEdgeWithHealth(&edge)
	}
	a.withEdgeOwners(c.Request.Context(), response.Data)

	c.JSON(http.StatusOK, response)
}

// @Summary Get reload operation status
// @Description Get the status of a push ("reload") operation, per edge (Enterprise; 402 in Community Edition). status is in_progress until every edge has answered or the deadline passed, then one of succeeded, succeeded_with_warnings, partially_failed, failed or expired (up to v2.2: completed, failed or timed_out).
// @Tags namespaces
// @Accept json
// @Produce json
// @Param operation_id path string true "Operation ID"
// @Success 200 {object} ReloadResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse "Community Edition"
// @Router /reload-operations/{operation_id}/status [get]
// @Security BearerAuth
func (a *API) getReloadOperationStatus(c *gin.Context) {
	a.pushStatus(c)
}
