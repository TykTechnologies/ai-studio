package api

import (
	"log/slog"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// AgentSetupsBody is how coding agents are set up for one of the caller's
// projects.
type AgentSetupsBody struct {
	Data []services.AgentSetup `json:"data"`
}

// @Summary Set up coding agents for one of my projects
// @Description The caller's own settings files for Claude Code and Codex, and the command that signs the agent in. They follow the policy assigned to the project; without one, they only send the agent to the project's model provider and name the project. If several providers fit, the files come once provider_id names one. An agent that cannot be set up has the reason in unavailable. The files hold no key. The setup is not enforced: show each notice to the user. Someone else's project answers 404, a suspended membership or an archived project 403. Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Project ID"
// @Param provider_id query int false "The model provider to use, one of providers"
// @Success 200 {object} AgentSetupsBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/projects/{id}/agent-setup [get]
// @Security BearerAuth
func (a *API) getMyProjectAgentSetup(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	provider := uint64(0)
	if raw := c.Query("provider_id"); raw != "" {
		var err error
		if provider, err = strconv.ParseUint(raw, 10, 32); err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", "provider_id must be a number")
			return
		}
	}
	mp, err := a.service.ProjectsService().MyProject(c.Request.Context(), user, id)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	if mp.Status != models.ProjectMemberActive || mp.Project.Status != models.ProjectStatusActive {
		simpleError(c, http.StatusForbidden, "Forbidden", "your membership and the project must be active")
		return
	}
	in := services.AgentSetupInput{
		ProjectID: mp.Project.ID, ProjectCode: mp.Project.BudgetCode, ProviderID: uint(provider),
		GatewayURL: config.Get("").ProxyURL,
	}
	for _, asset := range mp.Assets {
		if asset.Type != models.ProjectAssetLLM || asset.LeftOut != "" {
			continue
		}
		if id, err := projects.AssetUintID(asset); err == nil {
			in.ProviderIDs = append(in.ProviderIDs, id)
		}
	}
	setups, err := a.agentSetups(in)
	if err != nil {
		slog.Error("the setup of coding agents for a project failed", "project_id", mp.Project.ID, "error", err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return
	}
	c.JSON(http.StatusOK, AgentSetupsBody{Data: setups})
}

// agentSetups is services.AgentSetups with this Studio's URLs.
func (a *API) agentSetups(in services.AgentSetupInput) ([]services.AgentSetup, error) {
	var err error
	if in.StudioURL, in.SignInURL, err = a.policyURLs(); err != nil {
		return nil, err
	}
	return services.AgentSetups(a.service.DB, in)
}
