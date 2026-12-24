//go:build !enterprise
// +build !enterprise

package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/gin-gonic/gin"
)

// Swagger: the Enterprise handler documents /edges [get].
func (a *API) listEdges(c *gin.Context) {
	// CE: Ignore namespace query param (all edges are in "default")
	status := c.Query("status")
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "20"))

	// Validate parameters
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 100 {
		limit = 20
	}

	// List edges (all in "default" namespace)
	edges, totalCount, err := a.service.EdgeService.ListEdges("", status, page, limit)
	if err != nil {
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return
	}

	// Calculate pagination
	totalPages := int(totalCount) / limit
	if int(totalCount)%limit != 0 {
		totalPages++
	}

	// Serialize response WITHOUT namespace field
	response := EdgeListResponse{
		Data: make([]EdgeResponse, len(edges)),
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

	for i, edge := range edges {
		response.Data[i] = serializeEdgeWithHealth(&edge)
	}
	a.withEdgeOwners(c.Request.Context(), response.Data)

	c.JSON(http.StatusOK, response)
}

// Swagger: the Enterprise handler documents /edges/{edge_id} [get].
func (a *API) getEdge(c *gin.Context) {
	edgeID := c.Param("edge_id")

	// Security: Validate edge_id parameter
	if err := validateEdgeID(edgeID); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	edge, err := a.service.EdgeService.GetEdgeByEdgeID(edgeID)
	if err != nil {
		if err.Error() == "failed to get edge: record not found" {
			helpers.SendErrorResponse(c, helpers.NewNotFoundError("Edge instance not found"))
			return
		}
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return
	}

	// Serialize WITHOUT namespace field
	response := []EdgeResponse{serializeEdgeWithHealth(edge)}
	a.withEdgeOwners(c.Request.Context(), response)
	// Wrapped in "data", as in Enterprise and as the console reads it.
	c.JSON(http.StatusOK, gin.H{"data": response[0]})
}

// Swagger: the Enterprise handler documents /edges/{edge_id}/reload [post].
func (a *API) triggerEdgeReload(c *gin.Context) {
	edgeID := c.Param("edge_id")

	// Security: Validate edge_id parameter
	if err := validateEdgeID(edgeID); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	res, ok := a.push(c, func(only ...uint) (*pushes.Result, error) {
		return a.service.NamespaceService.TriggerEdgeReload(edgeID, initiatedBy(c), only...)
	})
	if !ok {
		return
	}
	pushAccepted(c, res)
}

// Swagger: the Enterprise handler documents /edges/{edge_id} [delete].
func (a *API) deleteEdge(c *gin.Context) {
	edgeID := c.Param("edge_id")

	// Security: Validate edge_id parameter
	if err := validateEdgeID(edgeID); err != nil {
		helpers.SendErrorResponse(c, helpers.NewBadRequestError(err.Error()))
		return
	}

	err := a.service.EdgeService.DeleteEdge(edgeID)
	if err != nil {
		if err.Error() == "edge not found" {
			helpers.SendErrorResponse(c, helpers.NewNotFoundError("Edge instance not found"))
			return
		}
		helpers.SendErrorResponse(c, helpers.NewInternalServerError(err.Error()))
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"message": "Edge instance deleted successfully",
	})
}

// Swagger: the Enterprise handler documents /edges/reload-operations [get].
func (a *API) listReloadOperations(c *gin.Context) {
	a.listPushes(c)
}

// Swagger: the Enterprise handler documents /edges/reload-all [post].
func (a *API) reloadAllEdges(c *gin.Context) {
	// CE: every edge is in the "default" namespace.
	res, ok := a.push(c, func(only ...uint) (*pushes.Result, error) {
		return a.service.NamespaceService.TriggerNamespaceReload(models.DefaultNamespace, initiatedBy(c), only...)
	})
	if !ok {
		return
	}
	pushAccepted(c, res)
}

// Helper functions

// serializeEdge converts an EdgeInstance model to API response format (CE: namespace always "default")
func serializeEdge(edge *models.EdgeInstance) EdgeResponse {
	namespace := edge.Namespace
	if namespace == "" {
		namespace = "default"
	}
	return EdgeResponse{
		Type: "edges",
		ID:   strconv.FormatUint(uint64(edge.ID), 10),
		Attributes: struct {
			EdgeID         string                 `json:"edge_id"`
			Namespace      string                 `json:"namespace"`
			Version        string                 `json:"version"`
			BuildHash      string                 `json:"build_hash"`
			Metadata       map[string]interface{} `json:"metadata"`
			LastHeartbeat  *time.Time             `json:"last_heartbeat"`
			Status         string                 `json:"status"`
			SessionID      string                 `json:"session_id"`
			SyncStatus     string                 `json:"sync_status"`
			LoadedChecksum string                 `json:"loaded_checksum"`
			LoadedVersion  string                 `json:"loaded_version"`
			LastSyncAck    *time.Time             `json:"last_sync_ack"`
			CreatedAt      time.Time              `json:"created_at"`
			UpdatedAt      time.Time              `json:"updated_at"`
			EdgeOwner
			EdgeFIPS
			EdgeLicence
		}{
			EdgeID:         edge.EdgeID,
			Namespace:      namespace,
			Version:        edge.Version,
			BuildHash:      edge.BuildHash,
			Metadata:       edge.Metadata,
			LastHeartbeat:  edge.LastHeartbeat,
			Status:         edge.Status,
			SessionID:      edge.SessionID,
			SyncStatus:     edge.SyncStatus,
			LoadedChecksum: edge.LoadedChecksum,
			LoadedVersion:  edge.LoadedVersion,
			LastSyncAck:    edge.LastSyncAck,
			CreatedAt:      edge.CreatedAt,
			UpdatedAt:      edge.UpdatedAt,
			EdgeOwner:      EdgeOwner{OwnerNodeID: edge.OwnerNodeID},
			EdgeFIPS:       EdgeFIPS{FIPS: edge.FIPS},
		},
	}
}

// serializeEdgeWithHealth converts an EdgeInstanceWithHealth to API response format (CE: namespace always "default")
func serializeEdgeWithHealth(edge *services.EdgeInstanceWithHealth) EdgeResponse {
	namespace := edge.EdgeInstance.Namespace
	if namespace == "" {
		namespace = "default"
	}
	return EdgeResponse{
		Type: "edges",
		ID:   strconv.FormatUint(uint64(edge.EdgeInstance.ID), 10),
		Attributes: struct {
			EdgeID         string                 `json:"edge_id"`
			Namespace      string                 `json:"namespace"`
			Version        string                 `json:"version"`
			BuildHash      string                 `json:"build_hash"`
			Metadata       map[string]interface{} `json:"metadata"`
			LastHeartbeat  *time.Time             `json:"last_heartbeat"`
			Status         string                 `json:"status"`
			SessionID      string                 `json:"session_id"`
			SyncStatus     string                 `json:"sync_status"`
			LoadedChecksum string                 `json:"loaded_checksum"`
			LoadedVersion  string                 `json:"loaded_version"`
			LastSyncAck    *time.Time             `json:"last_sync_ack"`
			CreatedAt      time.Time              `json:"created_at"`
			UpdatedAt      time.Time              `json:"updated_at"`
			EdgeOwner
			EdgeFIPS
			EdgeLicence
		}{
			EdgeID:         edge.EdgeInstance.EdgeID,
			Namespace:      namespace,
			Version:        edge.EdgeInstance.Version,
			BuildHash:      edge.EdgeInstance.BuildHash,
			Metadata:       edge.EdgeInstance.Metadata,
			LastHeartbeat:  edge.EdgeInstance.LastHeartbeat,
			Status:         edge.EdgeInstance.Status,
			SessionID:      edge.EdgeInstance.SessionID,
			SyncStatus:     edge.EdgeInstance.SyncStatus,
			LoadedChecksum: edge.EdgeInstance.LoadedChecksum,
			LoadedVersion:  edge.EdgeInstance.LoadedVersion,
			LastSyncAck:    edge.EdgeInstance.LastSyncAck,
			CreatedAt:      edge.EdgeInstance.CreatedAt,
			UpdatedAt:      edge.EdgeInstance.UpdatedAt,
			EdgeOwner:      EdgeOwner{OwnerNodeID: edge.EdgeInstance.OwnerNodeID},
			EdgeFIPS:       EdgeFIPS{FIPS: edge.EdgeInstance.FIPS},
		},
	}
}
