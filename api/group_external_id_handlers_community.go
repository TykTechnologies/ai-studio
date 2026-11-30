//go:build !enterprise
// +build !enterprise

package api

import (
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// registerGroupExternalIDRoutes registers the by-external-id routes of
// groups with the Enterprise build's permissions; in the Community Edition
// they answer 402, as the other group management routes do.
func (a *API) registerGroupExternalIDRoutes(r *permRouter) {
	paymentRequired := func(c *gin.Context) {
		helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Group management requires Enterprise Edition"))
	}
	path := "/groups/by-external-id/*" + externalIDParam
	r.PUT(path, authz.Write("groups"), paymentRequired)
	r.GET(path, authz.Read("groups"), paymentRequired)
	r.DELETE(path, authz.Delete("groups"), paymentRequired)
}
