package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/gin-gonic/gin"
)

// The staged rollouts of policy packs (TAS-113). Starting one needs the
// Enterprise Edition. The Community Edition still lists, completes and cancels
// one that it finds, because it is in force there too.

// PolicyRolloutInput is a policy that some teams get first.
type PolicyRolloutInput struct {
	Policy json.RawMessage `json:"policy" swaggertype:"object"`
	// GroupIDs are the teams.
	GroupIDs []uint `json:"group_ids"`
	PolicyConfirmation
}

// PolicyRolloutResponse is a rollout. The names of the users who started and
// ended it need users:read.
type PolicyRolloutResponse struct {
	models.PolicyRollout
	CreatedByName string `json:"created_by_name,omitempty"`
	EndedByName   string `json:"ended_by_name,omitempty"`
}

// PolicyRolloutConflictResponse says which rollout is in the way.
type PolicyRolloutConflictResponse struct {
	ErrorResponse
	Rollout *PolicyRolloutResponse `json:"rollout"`
}

func (a *API) policyRolloutResponses(c *gin.Context, rollouts ...models.PolicyRollout) []PolicyRolloutResponse {
	names := map[uint]string{}
	if a.holds(c, authz.Read("users")) {
		var ids []uint
		for _, r := range rollouts {
			ids = append(ids, r.CreatedBy, r.EndedBy)
		}
		var users []models.User
		if err := a.config.DB.Unscoped().Select("id", "name", "email").Where("id IN ?", ids).Find(&users).Error; err != nil {
			// The ids say it too.
			slog.Error("the users of policy rollouts could not be read", "error", err)
		}
		for _, u := range users {
			if names[u.ID] = u.Name; u.Name == "" {
				names[u.ID] = u.Email
			}
		}
	}
	out := make([]PolicyRolloutResponse, 0, len(rollouts))
	for _, r := range rollouts {
		out = append(out, PolicyRolloutResponse{PolicyRollout: r, CreatedByName: names[r.CreatedBy], EndedByName: names[r.EndedBy]})
	}
	return out
}

// respondActiveRollout answers a *services.PolicyRolloutActiveError and reports
// whether err is one.
func (a *API) respondActiveRollout(c *gin.Context, err error) bool {
	var active *services.PolicyRolloutActiveError
	if !errors.As(err, &active) {
		return false
	}
	// Who may publish may also read the pack.
	out := PolicyRolloutConflictResponse{Rollout: &a.policyRolloutResponses(c, active.Rollout)[0]}
	by := ""
	if name := out.Rollout.CreatedByName; name != "" {
		by = " by " + name
	}
	out.ErrorResponse = createErrorResponse("Conflict", fmt.Sprintf("Version %s of this policy pack is being rolled out, started%s on %s. Complete or cancel that rollout first.",
		active.Rollout.Version, by, active.Rollout.CreatedAt.UTC().Format("2006-01-02 15:04 MST")))
	c.JSON(http.StatusConflict, out)
	return true
}

// @Summary List the rollouts of a policy pack
// @Description Newest first. While one is active, the members of its teams get its version wherever the pack applies to them, and everyone else the current one. The names of users need users:read.
// @Tags policy-packs
// @Produce json
// @Param id path string true "Pack ID"
// @Success 200 {object} map[string][]PolicyRolloutResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/rollouts [get]
// @Security BearerAuth
func (a *API) listPolicyRollouts(c *gin.Context) {
	rollouts, err := a.policyPacks().Rollouts(c.Param("id"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": a.policyRolloutResponses(c, rollouts...)})
}

// @Summary Publish a version of a policy pack to some teams first
// @Description Stores the policy as the next version and gives it to the members of the teams, wherever the pack applies to them (Enterprise). Everyone else stays on the current version until the rollout is completed. The checks and confirmed_agent_types are as for POST /policy-packs/{id}/versions, for every assignment of the pack. The pack needs a current version. While a rollout is active the answer is a 409 with that rollout.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyRolloutInput true "Policy document and teams"
// @Success 201 {object} map[string]PolicyRolloutResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyRolloutConflictResponse
// @Router /policy-packs/{id}/rollouts [post]
// @Security BearerAuth
func (a *API) startPolicyRollout(c *gin.Context) {
	if !config.IsEnterprise() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired("Publishing a policy to some teams first needs the Enterprise Edition"))
		return
	}
	var in PolicyRolloutInput
	if !bindPolicyInput(c, &in) {
		return
	}
	r, err := a.policyPacks().StartRollout(c.Param("id"), in.Policy, in.GroupIDs, currentUserID(c), in.Confirmed...)
	if a.respondActiveRollout(c, err) {
		return
	}
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportRollout(c, nil, r, in.Confirmed)
	c.JSON(http.StatusCreated, gin.H{"data": a.policyRolloutResponses(c, *r)[0]})
}

// @Summary Complete a rollout of a policy pack
// @Description Makes its version current, for everyone. The checks and confirmed_agent_types are as for POST /policy-packs/{id}/versions.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param rollout path int true "Rollout ID"
// @Param input body PolicyConfirmation true "Confirmed agent types"
// @Success 200 {object} map[string]PolicyRolloutResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /policy-packs/{id}/rollouts/{rollout}/complete [post]
// @Security BearerAuth
func (a *API) completePolicyRollout(c *gin.Context) {
	var in PolicyConfirmation
	if !bindPolicyInput(c, &in) {
		return
	}
	a.endPolicyRollout(c, in.Confirmed, func(s *services.PolicyPackService, id string, rollout, by uint) (before, after *models.PolicyRollout, err error) {
		return s.CompleteRollout(id, rollout, by, in.Confirmed...)
	})
}

// @Summary Cancel a rollout of a policy pack
// @Description Its teams go back to the current version. The version of the rollout stays in the pack's history.
// @Tags policy-packs
// @Produce json
// @Param id path string true "Pack ID"
// @Param rollout path int true "Rollout ID"
// @Success 200 {object} map[string]PolicyRolloutResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-packs/{id}/rollouts/{rollout}/cancel [post]
// @Security BearerAuth
func (a *API) cancelPolicyRollout(c *gin.Context) {
	a.endPolicyRollout(c, nil, (*services.PolicyPackService).CancelRollout)
}

func (a *API) endPolicyRollout(c *gin.Context, confirmed []string, end func(s *services.PolicyPackService, id string, rollout, by uint) (before, after *models.PolicyRollout, err error)) {
	rollout, err := strconv.ParseUint(c.Param("rollout"), 10, 32)
	if err != nil {
		respondPolicyPackError(c, services.ErrPolicyRolloutNotFound)
		return
	}
	before, after, err := end(a.policyPacks(), c.Param("id"), uint(rollout), currentUserID(c))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportRollout(c, before, after, confirmed)
	c.JSON(http.StatusOK, gin.H{"data": a.policyRolloutResponses(c, *after)[0]})
}

// reportRollout puts a changed rollout on the audit record. before is nil for a
// new one.
func reportRollout(c *gin.Context, before, after *models.PolicyRollout, confirmed []string) {
	change := audit.Change{ID: strconv.FormatUint(uint64(after.ID), 10), New: after, Confirmed: confirmed}
	if before != nil {
		change.Old = before
	}
	audit.ReportChange(c, change)
}
