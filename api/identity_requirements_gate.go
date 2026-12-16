package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// checkIdentityRequirementsWrite checks an LLM's or datasource's identity
// requirements on a write (TAS-123): nil leaves them as stored. Bad values
// are 400. Setting or changing them is Enterprise, with token
// authentication: without it (Community Edition) the write is 402, though
// clearing them, or writing back the stored ones, is allowed. It writes the
// response and returns false when the write is refused.
func (a *API) checkIdentityRequirementsWrite(c *gin.Context, next *models.IdentityRequirements, stored models.IdentityRequirements) bool {
	if next == nil {
		return true
	}
	if err := next.ValidateIdentityRequirements(); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return false
	}
	n := models.NormalizeIdentityRequirements(*next)
	if a.tokenAuth == nil && !n.IsZeroIdentityRequirements() && n != models.NormalizeIdentityRequirements(stored) {
		c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired(
			"Identity requirements need the Enterprise Edition"))
		return false
	}
	return true
}
