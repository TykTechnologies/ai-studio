package api

import (
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
)

// The assignments of policy packs to teams (TAS-110). Making one needs the
// Enterprise Edition. The Community Edition still lists and removes those that
// it finds, because they are in force there too.

// TeamPolicyAssignmentInput assigns a pack to an agent type for the members of
// a team.
type TeamPolicyAssignmentInput struct {
	AgentType string `json:"agent_type"`
	GroupID   uint   `json:"group_id"`
	PackID    string `json:"pack_id"`
	// Priority decides for someone in several teams: the lowest wins. One that
	// another team has is refused. Without one the team keeps its priority, and
	// a new one comes last.
	Priority *int `json:"priority"`
	PolicyConfirmation
}

// @Summary List the policy pack assignments of teams
// @Description By agent type and priority. For someone in several teams the lowest priority wins.
// @Tags policy-packs
// @Produce json
// @Param pack_id query string false "Only this pack's"
// @Success 200 {object} map[string][]models.AgentPolicyAssignment
// @Router /policy-team-assignments [get]
// @Security BearerAuth
func (a *API) listTeamPolicyAssignments(c *gin.Context) {
	out, err := a.policyPacks().TeamAssignments(c.Query("pack_id"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Assign a policy pack to a team
// @Description To an agent type for the members of a team, replacing the pack assigned there (Enterprise). It applies where the project has no assignment, and before the Studio-wide one. Refusals and confirmed_agent_types are as for PUT /policy-assignments.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param input body TeamPolicyAssignmentInput true "Assignment"
// @Success 200 {object} map[string]models.AgentPolicyAssignment
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /policy-team-assignments [put]
// @Security BearerAuth
func (a *API) assignTeamPolicyPack(c *gin.Context) {
	if !config.IsEnterprise() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired("Assigning a policy pack to a team needs the Enterprise Edition"))
		return
	}
	var in TeamPolicyAssignmentInput
	if !bindPolicyInput(c, &in) {
		return
	}
	change, err := a.policyPacks().AssignTeam(services.TeamPolicyInput{
		AgentType: in.AgentType, GroupID: in.GroupID, PackID: in.PackID, Priority: in.Priority, Confirmed: in.Confirmed,
	})
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportPolicyChange(c, change, in.Confirmed)
	c.JSON(http.StatusOK, gin.H{"data": change.New})
}

// @Summary Remove a team's policy pack assignment
// @Description The next assignment in the order then applies to its members: another team's, the Studio-wide one, or none.
// @Tags policy-packs
// @Param id path int true "Assignment ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Router /policy-team-assignments/{id} [delete]
// @Security BearerAuth
func (a *API) removeTeamPolicyAssignment(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		respondPolicyPackError(c, services.ErrPolicyAssignmentNotFound)
		return
	}
	removed, err := a.policyPacks().UnassignTeam(uint(id))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportPolicyChange(c, services.PolicyAssignmentChange{Old: removed}, nil)
	c.Status(http.StatusNoContent)
}
