package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// Asset change preview and the pending-push view (DESIGN D6, section 6).
// The push itself is the existing pending-changes push.

// ProjectAssetImpactBody is the response of POST /projects/{id}/assets/impact.
type ProjectAssetImpactBody struct {
	Data *projects.AssetImpact `json:"data"`
}

// ProjectPendingPushBody is the response of GET /projects/{id}/pending-push.
type ProjectPendingPushBody struct {
	Data *projects.PendingPush `json:"data"`
}

// @Summary Preview a change to a project's assets
// @Description What PUT /projects/{id}/assets with this set would change, without changing anything: the assets added and removed, the member Apps it updates (active and suspended members), and those of them that reach edges, with the edge namespaces that will show Pending until an administrator pushes. Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectAssetsBody true "The new asset set"
// @Success 200 {object} ProjectAssetImpactBody
// @Failure 400 {object} ErrorResponse
// @Router /projects/{id}/assets/impact [post]
// @Security BearerAuth
func (a *API) previewProjectAssets(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Read("projects"))
	if !ok {
		return
	}
	var body ProjectAssetsBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	impact, err := a.service.ProjectsService().PreviewAssets(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAssetImpactBody{Data: impact})
}

// @Summary List a project's Apps waiting for a push
// @Description The project's member Apps and pinned Apps (deleted ones included) changed since the last push of an edge namespace they reach, with the change and the namespaces. Push with the pending-changes push, limited to the project's Workspace. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectPendingPushBody
// @Router /projects/{id}/pending-push [get]
// @Security BearerAuth
func (a *API) getProjectPendingPush(c *gin.Context) {
	p, ok := a.loadVisibleProject(c, authz.Read("projects"))
	if !ok {
		return
	}
	pending, err := a.service.ProjectsService().PendingPush(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectPendingPushBody{Data: pending})
}

// registerProjectAssetRoutes adds the asset preview and pending-push routes.
func (a *API) registerProjectAssetRoutes(ws *permRouter) {
	ws.POST("/projects/:id/assets/impact", authz.Read("projects"), a.previewProjectAssets)
	ws.GET("/projects/:id/pending-push", authz.Read("projects"), a.getProjectPendingPush)
}
