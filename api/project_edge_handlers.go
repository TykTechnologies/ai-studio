package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// OlderProjectEdgesBody lists edges serving project Apps that refuse
// personal project keys (released before projects_v1).
type OlderProjectEdgesBody struct {
	Data []services.OlderProjectEdge `json:"data"`
}

// @Summary List older edges serving project Apps
// @Description Edges (other than disconnected ones) in a namespace that serves an App charged to any project, which did not report the projects_v1 capability. They refuse personal project keys and X-Tyk-Project resolution until upgraded. Empty when no App is charged to a project.
// @Tags projects
// @Produce json
// @Success 200 {object} OlderProjectEdgesBody
// @Router /project-settings/older-edges [get]
// @Security BearerAuth
func (a *API) listOlderProjectEdges(c *gin.Context) {
	a.writeOlderProjectEdges(c, 0)
}

// @Summary List older edges serving a project's Apps
// @Description As /project-settings/older-edges, for the namespaces serving this project's member and pinned Apps.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} OlderProjectEdgesBody
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/older-edges [get]
// @Security BearerAuth
func (a *API) listProjectOlderEdges(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	a.writeOlderProjectEdges(c, p.ID)
}

func (a *API) writeOlderProjectEdges(c *gin.Context, projectID uint) {
	edges, err := a.service.EdgeService.OlderProjectEdges(projectID)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "could not list edges")
		return
	}
	c.JSON(http.StatusOK, OlderProjectEdgesBody{Data: edges})
}
