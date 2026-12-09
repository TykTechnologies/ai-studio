package api

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
)

// requireFullAdmin refuses the request unless the caller is a full
// administrator (Owner or Administrator: the wildcard). users:write alone
// must not make someone a full admin: setting is_admin binds Administrator,
// and setting the password, disabling, or rolling or revoking the API key of
// an administrator account takes it over or locks it out. Writes the 403 and
// returns false when refused.
func requireFullAdmin(c *gin.Context) bool {
	if authz.Can(c, authz.FullAdmin) {
		return true
	}
	c.JSON(http.StatusForbidden, authz.Denied(authz.FullAdmin))
	return false
}
