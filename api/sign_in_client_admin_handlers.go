package api

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// Admin API of the sign-in clients of coding agents (znqr.32; Enterprise,
// full administrators): the seeded client of each agent type and the policy
// packs assigned to it.

// SignInClientResponse is one sign-in client.
type SignInClientResponse struct {
	AgentType string `json:"agent_type"`
	// Slug is the path segment: the client's gateway URL is
	// {studio}/x/{slug} (Claude Code's forceLoginGatewayUrl).
	Slug             string   `json:"slug"`
	GatewayURL       string   `json:"gateway_url"`
	ClientID         string   `json:"client_id"`
	ClientName       string   `json:"client_name"`
	RedirectURIs     []string `json:"redirect_uris"`
	Scope            string   `json:"scope"`
	GrantTypes       []string `json:"grant_types"`
	TokenTTLSeconds  int      `json:"token_ttl_seconds"`
	DefaultProjectID *uint    `json:"default_project_id"`
	// Policies are the pack assignments of the agent type: the
	// Studio-wide one (no project_id) and the per-project overrides. Those
	// of teams are only in EffectivePolicies.
	Policies []models.AgentPolicyAssignment `json:"policies"`
	// EffectivePolicies is what sign-in uses: the assignment in force for
	// projects in general (no project_id) and in each project with one of
	// its own. Before the general one come those of teams, by priority, which
	// apply to their members (assignment.group_id). It includes packs assigned to a project for every agent type
	// (assignment.agent_type ""), which are not in Policies.
	EffectivePolicies []models.EffectiveAgentPolicy `json:"effective_policies"`
}

// SignInClientUpdateInput changes a sign-in client; omitted fields are kept.
// default_project_id 0 clears the default project.
type SignInClientUpdateInput struct {
	ClientName       *string  `json:"client_name"`
	RedirectURIs     []string `json:"redirect_uris"`
	TokenTTLSeconds  *int     `json:"token_ttl_seconds"`
	DefaultProjectID *uint    `json:"default_project_id"`
}

// AgentPolicyInput assigns a policy pack to an agent type, Studio-wide
// (no project_id) or for one project.
type AgentPolicyInput struct {
	ProjectID   *uint  `json:"project_id"`
	PackID      string `json:"pack_id" binding:"required"`
	PackVersion string `json:"pack_version" binding:"required"`
	PolicyConfirmation
}

func (a *API) serializeSignInClient(c models.OAuthClient, policies []models.AgentPolicyAssignment) SignInClientResponse {
	gw := ""
	if u, err := a.publicURL(config.Get("").AuthServerURL, signInPath(c.AgentType, "")); err == nil {
		gw = u.String()
	}
	ttl := c.TokenTTLSeconds
	if ttl == 0 {
		ttl = models.DefaultSignInTokenTTLSeconds
	}
	out := SignInClientResponse{
		AgentType: c.AgentType, Slug: models.AgentTypeSlug(c.AgentType), GatewayURL: gw,
		ClientID: c.ClientID, ClientName: c.ClientName, RedirectURIs: strings.Split(c.RedirectURIs, ","),
		Scope: c.Scope, GrantTypes: strings.Fields(c.GrantTypes), TokenTTLSeconds: ttl,
		DefaultProjectID: c.DefaultProjectID, Policies: []models.AgentPolicyAssignment{},
		EffectivePolicies: models.EffectiveAgentPolicies(policies, c.AgentType),
	}
	for _, p := range policies {
		if p.AgentType == c.AgentType && p.GroupID == nil {
			out.Policies = append(out.Policies, p)
		}
	}
	return out
}

// signInAgentType is the :agentType of an admin route (the contract id or
// its slug); false when it names none (answered 404).
func signInAgentType(c *gin.Context) (string, bool) {
	raw := c.Param("agentType")
	if t, ok := models.AgentTypeFromSlug(models.AgentTypeSlug(raw)); ok {
		return t, true
	}
	jsonError(c, http.StatusNotFound, "Not Found", "Unknown agent type")
	return "", false
}

func respondSignInError(c *gin.Context, err error) {
	var invalid *services.SignInValidationError
	var policy *agentpolicy.ValidationError
	var locked *services.PolicyLockError
	if respondPolicyConfirmation(c, err) {
		return
	}
	switch {
	case errors.Is(err, services.ErrSignInClientNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, services.ErrPolicyAssignmentConflict):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.As(err, &invalid):
		jsonError(c, http.StatusBadRequest, "Bad Request", invalid.Msg)
	case errors.As(err, &policy), errors.As(err, &locked):
		respondPolicyPackError(c, err)
	default:
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the sign-in client")
	}
}

// @Summary List the sign-in clients of coding agents
// @Description One public client per agent type, with its gateway URL and policy packs (Enterprise; full administrators).
// @Tags sign-in-clients
// @Produce json
// @Success 200 {object} map[string][]SignInClientResponse
// @Failure 402 {object} ErrorResponse
// @Router /sign-in-clients [get]
// @Security BearerAuth
func (a *API) listSignInClients(c *gin.Context) {
	svc := services.NewSignInClientService(a.config.DB)
	clients, err := svc.List()
	if err != nil {
		respondSignInError(c, err)
		return
	}
	policies, err := svc.Policies("")
	if err != nil {
		respondSignInError(c, err)
		return
	}
	out := make([]SignInClientResponse, 0, len(clients))
	for _, cl := range clients {
		out = append(out, a.serializeSignInClient(cl, policies))
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Get a sign-in client
// @Tags sign-in-clients
// @Produce json
// @Param agentType path string true "Agent type (claude_code or claude-code)"
// @Success 200 {object} map[string]SignInClientResponse
// @Failure 404 {object} ErrorResponse
// @Router /sign-in-clients/{agentType} [get]
// @Security BearerAuth
func (a *API) getSignInClient(c *gin.Context) {
	t, ok := signInAgentType(c)
	if !ok {
		return
	}
	a.respondSignInClient(c, t)
}

func (a *API) respondSignInClient(c *gin.Context, agentType string) {
	svc := services.NewSignInClientService(a.config.DB)
	cl, err := svc.Get(agentType)
	if err != nil {
		respondSignInError(c, err)
		return
	}
	policies, err := svc.Policies(agentType)
	if err != nil {
		respondSignInError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": a.serializeSignInClient(*cl, policies)})
}

// @Summary Update a sign-in client
// @Description Name, loopback redirect URIs, access token lifetime (300 to 86400 s) and default project. Its client_id, scope and grants are fixed.
// @Tags sign-in-clients
// @Accept json
// @Produce json
// @Param agentType path string true "Agent type"
// @Param input body SignInClientUpdateInput true "Changes"
// @Success 200 {object} map[string]SignInClientResponse
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /sign-in-clients/{agentType} [put]
// @Security BearerAuth
func (a *API) updateSignInClient(c *gin.Context) {
	t, ok := signInAgentType(c)
	if !ok {
		return
	}
	var in SignInClientUpdateInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return
	}
	_, err := services.NewSignInClientService(a.config.DB).Update(t, services.SignInClientUpdate{
		ClientName: in.ClientName, RedirectURIs: in.RedirectURIs, TokenTTLSeconds: in.TokenTTLSeconds, DefaultProjectID: in.DefaultProjectID,
	})
	if err != nil {
		respondSignInError(c, err)
		return
	}
	a.respondSignInClient(c, t)
}

// @Summary Assign a policy pack to an agent type
// @Description Studio-wide (no project_id) or for one project. In a project, the agent type's own assignment applies first, then the project's assignment for every agent type (PUT /policy-assignments), then the one of the user's team (PUT /policy-team-assignments), then the Studio-wide one. pack_version must be the pack's current version, which the assignment follows from then on; tokens issued afterwards carry it. If the agent type does not enforce all that the policy locks, or may not work with it, the answer is a 409 that says why, until confirmed_agent_types names the agent type.
// @Tags sign-in-clients
// @Accept json
// @Produce json
// @Param agentType path string true "Agent type"
// @Param input body AgentPolicyInput true "Assignment"
// @Success 200 {object} map[string]SignInClientResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /sign-in-clients/{agentType}/policies [put]
// @Security BearerAuth
func (a *API) assignSignInPolicy(c *gin.Context) {
	t, ok := signInAgentType(c)
	if !ok {
		return
	}
	var in AgentPolicyInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "pack_id and pack_version are required")
		return
	}
	change, err := services.NewSignInClientService(a.config.DB).AssignPolicy(t, in.ProjectID, in.PackID, in.PackVersion, in.Confirmed...)
	if err != nil {
		respondSignInError(c, err)
		return
	}
	reportPolicyChange(c, change, in.Confirmed)
	a.respondSignInClient(c, t)
}

// @Summary Remove a policy pack assignment
// @Description The Studio-wide one without project_id, else the one of this agent type in the project. A project's assignment for every agent type is removed with DELETE /policy-assignments/{id}.
// @Tags sign-in-clients
// @Param agentType path string true "Agent type"
// @Param project_id query int false "Project ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Router /sign-in-clients/{agentType}/policies [delete]
// @Security BearerAuth
func (a *API) removeSignInPolicy(c *gin.Context) {
	t, ok := signInAgentType(c)
	if !ok {
		return
	}
	var projectID *uint
	if raw := c.Query("project_id"); raw != "" {
		n, err := strconv.ParseUint(raw, 10, 32)
		if err != nil || n == 0 {
			jsonError(c, http.StatusBadRequest, "Bad Request", "project_id must be a positive integer")
			return
		}
		id := uint(n)
		projectID = &id
	}
	removed, err := services.NewSignInClientService(a.config.DB).RemovePolicy(t, projectID)
	if err != nil {
		respondSignInError(c, err)
		return
	}
	if removed == nil {
		jsonError(c, http.StatusNotFound, "Not Found", "No such assignment")
		return
	}
	reportPolicyChange(c, services.PolicyAssignmentChange{Old: removed}, nil)
	c.Status(http.StatusNoContent)
}

// requireSignInClients answers 402 outside the Enterprise Edition.
func (a *API) requireSignInClients(c *gin.Context) {
	if !requireDeviceGrant(c) {
		return
	}
	c.Next()
}
