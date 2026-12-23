package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// OlderProjectEdgesBody lists edges serving project Apps that refuse
// personal project keys: in data, edges released before projects_v1; in
// without_personal_keys, edges with projects_v1 that run without full
// credential sync (no personal_keys_v1). without_agent_types lists the edges
// that ignore a project's expected agent types (no expected_agent_types_v1):
// they neither flag nor refuse a request for its agent type.
type OlderProjectEdgesBody struct {
	Data                []services.OlderProjectEdge `json:"data"`
	WithoutPersonalKeys []services.OlderProjectEdge `json:"without_personal_keys"`
	WithoutAgentTypes   []services.OlderProjectEdge `json:"without_agent_types"`
}

// @Summary List older edges serving project Apps
// @Description Edges (other than disconnected ones) in a namespace that serves an App charged to any project, which did not report the projects_v1 capability. They refuse personal project keys and X-Tyk-Project resolution until upgraded. without_personal_keys lists the edges that did report projects_v1 but not personal_keys_v1: they run without full credential sync (EDGE_CREDENTIAL_SYNC=full) and refuse personal keys with 403 personal_keys_unavailable. without_agent_types lists the edges without expected_agent_types_v1: they neither flag nor refuse a request for its agent type. All are empty when no App is charged to a project.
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
	edges, noPersonal, err := a.service.EdgeService.ProjectEdgesRefusingPersonalKeys(projectID)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "could not list edges")
		return
	}
	noTypes, err := a.service.EdgeService.ProjectEdgesWithoutAgentTypes(projectID)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "could not list edges")
		return
	}
	c.JSON(http.StatusOK, OlderProjectEdgesBody{Data: edges, WithoutPersonalKeys: noPersonal, WithoutAgentTypes: noTypes})
}
