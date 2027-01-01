package api

import (
	"log/slog"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// @Summary Set up coding agents with one of my Apps
// @Description The caller's own settings files for Claude Code, Codex, GitHub Copilot and Gemini CLI, for use with the App's key. They follow the policy assigned for the whole Studio; without one, they send the agent to the App's model provider and turn on Claude Code's hint headers. If several providers fit, the files come once provider_id names one. An agent that cannot be set up has the reason in unavailable. Neither the files nor the answer hold the key: key_env names the environment variable for it. The setup is not enforced: show each notice to the user. Community Edition only: the Enterprise Edition answers 404 and has GET /common/projects/{id}/agent-setup.
// @Tags common
// @Produce json
// @Param id path int true "App ID"
// @Param provider_id query int false "The model provider to use, one of providers"
// @Success 200 {object} AgentSetupsBody
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/apps/{id}/agent-setup [get]
// @Security BearerAuth
func (a *API) getMyAppAgentSetup(c *gin.Context) {
	if config.IsEnterprise() {
		simpleError(c, http.StatusNotFound, "Not Found", "not available in the Enterprise Edition; projects have the setup of coding agents")
		return
	}
	app, ok := a.ownApp(c)
	if !ok {
		return
	}
	provider, ok := setupProviderID(c)
	if !ok {
		simpleError(c, http.StatusBadRequest, "Bad Request", errSetupProviderID)
		return
	}
	in := services.AgentSetupInput{UserID: app.UserID, ProviderID: provider, GatewayURL: config.Get("").ProxyURL, NoSignIn: true}
	for _, llm := range app.LLMs {
		in.ProviderIDs = append(in.ProviderIDs, llm.ID)
	}
	setups, err := a.agentSetups(in)
	if err != nil {
		slog.Error("the setup of coding agents for an App failed", "app_id", app.ID, "error", err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
		return
	}
	c.JSON(http.StatusOK, AgentSetupsBody{Data: setups})
}
