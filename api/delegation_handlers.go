package api

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// EffectivePermissionsResponse is the delegation preview of an App.
type EffectivePermissionsResponse struct {
	Data services.EffectivePermissions `json:"data"`
}

// getAppEffectivePermissions previews the delegation policy (TAS-84
// znqr.25, contract section 5) for an App acting for a user.
//
// @Summary Preview what an agent may reach for a user
// @Description What an agent of the App, acting for the user, may reach at the gateway: each LLM, router, data source, tool and MCP server the App is granted, whether the user is entitled to it through their groups' catalogues, and whether it is effective (both). The gateway enforces the same rule: a request for a resource that is not effective is refused with 403 subject_not_entitled. When the agent uses a token whose client is bound to another App, the request is also held to that App's grants, which can only reduce what is listed here. A router both hold reaches its LLMs, and an LLM both may use reaches its failover rungs. In the Community Edition there is no group filtering, and an admin is entitled to everything (admin); either way the user is unrestricted and the App's grants apply as they are. linked is false when the user has no token identity, or the App's namespace is not licensed (its edges are sent no token identities): a Microgateway then refuses agent tokens for the user, so nothing it serves is effective (reason subject_not_provisioned; MCP servers, which it does not serve, keep theirs). An agent that is suspended or revoked, or whose App, key or owner is switched off, has every call refused: agent_off says which (suspended, revoked, app_off, key_off, owner_disabled), and nothing is effective (reason agent_suspended). Agent Apps only: any other App is answered 400 app_not_agent (its tokens are served as the App, with its grants). Needs users:read as well as apps:read.
// @Tags apps
// @Produce json
// @Param id path int true "App ID"
// @Param user_id query int true "User ID"
// @Success 200 {object} EffectivePermissionsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /apps/{id}/effective-permissions [get]
// @Security BearerAuth
func (a *API) getAppEffectivePermissions(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "invalid App id")
		return
	}
	userID, err := strconv.ParseUint(c.Query("user_id"), 10, 32)
	if err != nil || userID == 0 {
		jsonError(c, http.StatusBadRequest, "Bad Request", "user_id is required")
		return
	}
	// A user's entitlements are the user's: reading them needs users:read.
	if !a.holds(c, authz.Read("users")) {
		c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(authz.Read("users")))
		return
	}
	app, err := a.service.GetAppByID(uint(id))
	if errors.Is(err, gorm.ErrRecordNotFound) {
		jsonError(c, http.StatusNotFound, "Not Found", "App not found")
		return
	}
	if err != nil {
		effectivePermissionsFailed(c, err)
		return
	}
	// Only an agent App acts for a user: a token bound to another App is
	// served as that App, with its grants, so there is nothing to preview.
	if app.Kind != models.AppKindAgent {
		jsonError(c, http.StatusBadRequest, "Bad Request", "app_not_agent: the delegation preview applies to agent Apps only")
		return
	}
	if _, err := a.service.GetUserByID(uint(userID)); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			jsonError(c, http.StatusNotFound, "Not Found", "User not found")
			return
		}
		effectivePermissionsFailed(c, err)
		return
	}
	out, err := a.service.AppEffectivePermissions(app, uint(userID))
	if err != nil {
		effectivePermissionsFailed(c, err)
		return
	}
	c.JSON(http.StatusOK, EffectivePermissionsResponse{Data: *out})
}

// effectivePermissionsFailed answers 500 without the database's error,
// which is logged.
func effectivePermissionsFailed(c *gin.Context, err error) {
	logger.Errorf("Effective permissions preview: %v", err)
	jsonError(c, http.StatusInternalServerError, "Internal Server Error", "could not compute effective permissions")
}
