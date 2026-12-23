//go:build !enterprise
// +build !enterprise

package api

import (
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/gin-gonic/gin"
)

// Namespace management endpoints - CE: All return 402 Payment Required

// Swagger: the Enterprise handler documents /namespaces [get].
func (a *API) listNamespaces(c *gin.Context) {
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Multi-tenant namespaces require Enterprise Edition"))
}

// Swagger: the Enterprise handler documents /namespaces/{namespace}/reload [post].
func (a *API) triggerNamespaceReload(c *gin.Context) {
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Namespace-based reload requires Enterprise Edition"))
}

// Swagger: the Enterprise handler documents /namespaces/{namespace}/edges [get].
func (a *API) getNamespaceEdges(c *gin.Context) {
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Multi-tenant namespaces require Enterprise Edition"))
}

// Swagger: the Enterprise handler documents /reload-operations/{operation_id}/status [get].
func (a *API) getReloadOperationStatus(c *gin.Context) {
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Namespace reload operations require Enterprise Edition"))
}
