//go:build !enterprise
// +build !enterprise

package api

import (
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// registerCatalogueExternalIDRoutes registers the by-external-id routes of
// the three catalogue types with the Enterprise build's permissions; in
// the Community Edition they answer 402, as the other catalogue routes do.
func (a *API) registerCatalogueExternalIDRoutes(r *permRouter) {
	for resource, what := range map[string]string{
		"catalogues":      "LLM catalogue",
		"data-catalogues": "Data catalogue",
		"tool-catalogues": "Tool catalogue",
	} {
		paymentRequired := func(c *gin.Context) {
			helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError(what+" management requires Enterprise Edition"))
		}
		path := "/" + resource + "/by-external-id/*" + externalIDParam
		r.PUT(path, authz.Write(resource), paymentRequired)
		r.GET(path, authz.Read(resource), paymentRequired)
		r.DELETE(path, authz.Delete(resource), paymentRequired)
	}
}
