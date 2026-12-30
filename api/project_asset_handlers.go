package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// Asset change preview (DESIGN section 6).

// ProjectAssetImpactBody is the response of POST /projects/{id}/assets/impact.
type ProjectAssetImpactBody struct {
	Data *projects.AssetImpact `json:"data"`
}

// @Summary Preview a change to a project's assets
// @Description What PUT /projects/{id}/assets with this set would change, without changing anything: the assets added and removed, the member Apps it updates (active and suspended members), and those of them that reach edges, with the edge namespaces (edges get the change within minutes, without a push). An added asset member Apps do not get carries left_out with the reason (chat_only: a tool with REST and MCP access off). Enterprise.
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
	p, full, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	var body ProjectAssetsBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	// A role holder previews what they could apply: the Lead's limit on
	// additions, as on the PUT (a Coordinator's PUT is refused anyway).
	if !full && !a.leadMayAddAssets(c, p.ID, body.Data) {
		return
	}
	impact, err := a.service.ProjectsService().PreviewAssets(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	if impact != nil {
		if err := projects.MarkLeftOut(a.service.DB.WithContext(c.Request.Context()), impact.Added, impact.Removed); err != nil {
			writeProjectError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, ProjectAssetImpactBody{Data: impact})
}

// registerProjectAssetRoutes adds the asset preview route.
func (a *API) registerProjectAssetRoutes(ws *permRouter) {
	// Reads, also open to the project's Coordinators and Leads (DESIGN
	// section 10): a Lead previews the change they may make.
	coordinator := ws.ProjectRole(authz.ProjectCoordinator)
	coordinator.POST("/projects/:id/assets/impact", authz.Read("projects"), a.previewProjectAssets)
}
