package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// AgentSetupsBody is how coding agents are set up for one of the caller's
// projects or Apps.
type AgentSetupsBody struct {
	Data []services.AgentSetup `json:"data"`
}

// @Summary Set up coding agents for one of my projects
// @Description The caller's own settings files for Claude Code, Codex, GitHub Copilot and Gemini CLI, and the command that signs the agent in. They follow the policy assigned to the project; without one, they send the agent to the project's model provider, name the project, and turn on Claude Code's hint headers. If several providers fit, the files come once provider_id names one. An agent that cannot be set up has the reason in unavailable. The files hold no key. The setup is not enforced: show each notice to the user. Someone else's project answers 404, a suspended membership or an archived project 403. Enterprise.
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
	provider, ok := setupProviderID(c)
	if !ok {
		simpleError(c, http.StatusBadRequest, "Bad Request", errSetupProviderID)
		return
	}
	setups, err := a.projectAgentSetups(c.Request.Context(), user, id, provider)
	if errors.Is(err, errSetupInactive) {
		simpleError(c, http.StatusForbidden, "Forbidden", err.Error())
		return
	}
	if err != nil {
		if !writeProjectErrorIfKnown(c, err) {
			slog.Error("the setup of coding agents for a project failed", "project_id", id, "error", err)
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		}
		return
	}
	c.JSON(http.StatusOK, AgentSetupsBody{Data: setups})
}

// getSignedInAgentSetup is getMyProjectAgentSetup for tyk-ai setup: the user,
// the project and the agent are those of the sign-in token.
//
// @Summary Set up the signed-in coding agent
// @Description The settings files for the user, project and agent type of the sign-in token, as GET /common/projects/{id}/agent-setup returns them (Enterprise). For tyk-ai setup. A sign-in without a project is refused.
// @Tags oauth
// @Produce json
// @Param agentType path string true "claude-code or codex"
// @Param provider_id query int false "The model provider to use, one of providers"
// @Success 200 {object} services.AgentSetup
// @Failure 400 {object} OAuthErrorResponse
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 403 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} OAuthErrorResponse
// @Router /x/{agentType}/setup [get]
func (a *API) getSignedInAgentSetup(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	agentType := c.MustGet(ctxSignInClient).(*models.OAuthClient).AgentType
	refuse := func(status int, code, why string) {
		c.JSON(status, OAuthErrorResponse{Error: code, ErrorDescription: why})
	}
	if !services.HasAgentSetup(agentType) {
		refuse(http.StatusForbidden, "invalid_request", "There is no setup for this agent type.")
		return
	}
	r, ok := a.managedSettingsRequest(c, agentType, "", setupUnavailable)
	if !ok {
		return
	}
	provider, ok := setupProviderID(c)
	if !ok {
		refuse(http.StatusBadRequest, "invalid_request", errSetupProviderID)
		return
	}
	if r.token.ProjectID == nil {
		refuse(http.StatusForbidden, "project_required", "This sign-in is not for a project. Sign in again and choose the project to set up.")
		return
	}
	user, err := a.service.GetUserByID(r.token.UserID)
	if err != nil {
		setupUnavailable(c, agentType, err)
		return
	}
	setups, err := a.projectAgentSetups(c.Request.Context(), user, *r.token.ProjectID, provider)
	if errors.Is(err, errSetupInactive) || errors.Is(err, projects.ErrNotFound) {
		refuse(http.StatusForbidden, "access_denied", errSetupInactive.Error())
		return
	}
	i := slices.IndexFunc(setups, func(s services.AgentSetup) bool { return s.AgentType == agentType })
	if err == nil && i < 0 {
		err = errors.New("the agent type has no setup")
	}
	if err != nil {
		setupUnavailable(c, agentType, err)
		return
	}
	c.JSON(http.StatusOK, setups[i])
}

func setupUnavailable(c *gin.Context, agentType string, err error) {
	slog.Error("the setup of a signed-in coding agent failed", "agent_type", agentType, "error", err)
	c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The setup could not be loaded. Try again."})
}

const errSetupProviderID = "provider_id must be a number"

// setupProviderID is the provider the user picked, 0 for none.
func setupProviderID(c *gin.Context) (uint, bool) {
	raw := c.Query("provider_id")
	if raw == "" {
		return 0, true
	}
	id, err := strconv.ParseUint(raw, 10, 32)
	return uint(id), err == nil
}

var errSetupInactive = errors.New("your membership and the project must be active")

// projectAgentSetups returns the setups for user in the project. The error is
// errSetupInactive or the projects service's, or one about Studio.
func (a *API) projectAgentSetups(ctx context.Context, user *models.User, projectID, provider uint) ([]services.AgentSetup, error) {
	mp, err := a.service.ProjectsService().MyProject(ctx, user, projectID)
	if err != nil {
		return nil, err
	}
	if mp.Status != models.ProjectMemberActive || mp.Project.Status != models.ProjectStatusActive {
		return nil, errSetupInactive
	}
	in := services.AgentSetupInput{
		ProjectID: mp.Project.ID, ProjectCode: mp.Project.BudgetCode, UserID: user.ID, ProviderID: provider,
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
	return a.agentSetups(in)
}

// agentSetups is services.AgentSetups with this Studio's URLs.
func (a *API) agentSetups(in services.AgentSetupInput) ([]services.AgentSetup, error) {
	var err error
	if in.StudioURL, in.SignInURL, err = a.policyURLs(); err != nil {
		return nil, err
	}
	return services.AgentSetups(a.service.DB, in)
}
