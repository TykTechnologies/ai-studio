package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/gin-gonic/gin"
)

// Admin API of the policy packs of coding agents (TAS-100): packs, their
// published versions, and what they are assigned to. Both editions have it;
// the Community Edition refuses policies that lock settings.

// policyAssignPermission is what assigning a pack or removing an assignment
// takes, on /policy-assignments and on /sign-in-clients alike.
const policyAssignPermission = authz.FullAdmin

// PolicyPackCreateInput creates a pack. The id is fixed afterwards.
type PolicyPackCreateInput struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// PolicyPackUpdateInput replaces a pack's name and description.
type PolicyPackUpdateInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// PolicyDocumentInput carries a policy document (pkg/agentpolicy, schema
// policy_v1.schema.json).
type PolicyDocumentInput struct {
	Policy json.RawMessage `json:"policy" swaggertype:"object"`
}

// PolicyRollbackInput names the version to make current.
type PolicyRollbackInput struct {
	Version string `json:"version"`
}

// PolicyValidationResponse is a valid policy in its canonical form.
type PolicyValidationResponse struct {
	Policy   json.RawMessage `json:"policy" swaggertype:"object"`
	Checksum string          `json:"checksum"`
}

// PolicyPackVersionResponse is one published version; lists leave out the
// policy.
type PolicyPackVersionResponse struct {
	PackID      string          `json:"pack_id"`
	Version     string          `json:"version"`
	Checksum    string          `json:"checksum"`
	PublishedBy uint            `json:"published_by"`
	PublishedAt time.Time       `json:"published_at"`
	Policy      json.RawMessage `json:"policy,omitempty" swaggertype:"object"`
}

// PolicyAssignmentInput assigns a pack to an agent type Studio-wide (no
// project_id), to a project (no agent_type), or to an agent type in a
// project.
type PolicyAssignmentInput struct {
	AgentType string `json:"agent_type"`
	ProjectID *uint  `json:"project_id"`
	PackID    string `json:"pack_id"`
}

func policyPackVersionResponse(v models.PolicyPackVersion, withPolicy bool) PolicyPackVersionResponse {
	out := PolicyPackVersionResponse{PackID: v.PackID, Version: v.Version, Checksum: v.Checksum, PublishedBy: v.PublishedBy, PublishedAt: v.PublishedAt}
	if withPolicy {
		out.Policy = json.RawMessage(v.Content)
	}
	return out
}

func respondPolicyPackError(c *gin.Context, err error) {
	var input *services.PolicyPackInputError
	var invalid *agentpolicy.ValidationError
	var locked *services.PolicyLockError
	switch {
	case errors.Is(err, services.ErrPolicyPackNotFound), errors.Is(err, services.ErrPolicyPackVersionNotFound), errors.Is(err, services.ErrPolicyAssignmentNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, services.ErrPolicyPackExists), errors.Is(err, services.ErrPolicyPackIDUsed), errors.Is(err, services.ErrPolicyPackAssigned), errors.Is(err, services.ErrPolicyAssignmentConflict):
		jsonError(c, http.StatusConflict, "Conflict", err.Error())
	case errors.As(err, &input):
		jsonError(c, http.StatusBadRequest, "Bad Request", input.Msg)
	case errors.As(err, &invalid):
		// One error per problem, so that an editor can list them.
		var out ErrorResponse
		for _, p := range invalid.Problems {
			out.Errors = append(out.Errors, createErrorResponse("Invalid policy", p).Errors...)
		}
		c.JSON(http.StatusBadRequest, out)
	case errors.As(err, &locked):
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired(locked.Error()))
	default:
		slog.Error("policy pack request failed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the policy pack")
	}
}

// bindPolicyInput reads the request body; false when it answered 400.
func bindPolicyInput(c *gin.Context, in any) bool {
	// A policy document has its own limit; this bounds what is read.
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 2*agentpolicy.MaxSize)
	if err := c.ShouldBindJSON(in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return false
	}
	return true
}

func (a *API) policyPacks() *services.PolicyPackService {
	return services.NewPolicyPackService(a.config.DB)
}

// @Summary List policy packs
// @Description Managed policies of coding agents.
// @Tags policy-packs
// @Produce json
// @Success 200 {object} map[string][]models.PolicyPack
// @Router /policy-packs [get]
// @Security BearerAuth
func (a *API) listPolicyPacks(c *gin.Context) {
	packs, err := a.policyPacks().List()
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": packs})
}

// @Summary Get a policy pack
// @Tags policy-packs
// @Produce json
// @Param id path string true "Pack ID"
// @Success 200 {object} map[string]models.PolicyPack
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id} [get]
// @Security BearerAuth
func (a *API) getPolicyPack(c *gin.Context) {
	pack, err := a.policyPacks().Get(c.Param("id"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": pack})
}

// @Summary Create a policy pack
// @Description The pack has no version yet; publish one before assigning it. The id cannot be changed, and that of a deleted pack that had versions cannot be used again.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param input body PolicyPackCreateInput true "Pack"
// @Success 201 {object} map[string]models.PolicyPack
// @Failure 400 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-packs [post]
// @Security BearerAuth
func (a *API) createPolicyPack(c *gin.Context) {
	var in PolicyPackCreateInput
	if !bindPolicyInput(c, &in) {
		return
	}
	pack, err := a.policyPacks().Create(in.ID, in.Name, in.Description)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": pack})
}

// @Summary Update a policy pack
// @Description Its name and description. The policy itself changes by publishing a version.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyPackUpdateInput true "Name and description"
// @Success 200 {object} map[string]models.PolicyPack
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id} [put]
// @Security BearerAuth
func (a *API) updatePolicyPack(c *gin.Context) {
	var in PolicyPackUpdateInput
	if !bindPolicyInput(c, &in) {
		return
	}
	pack, err := a.policyPacks().Update(c.Param("id"), in.Name, in.Description)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": pack})
}

// @Summary Delete a policy pack
// @Description Refused while it is assigned. If it had versions, its id cannot be used again.
// @Tags policy-packs
// @Param id path string true "Pack ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-packs/{id} [delete]
// @Security BearerAuth
func (a *API) deletePolicyPack(c *gin.Context) {
	if err := a.policyPacks().Delete(c.Param("id")); err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// @Summary Validate a policy
// @Description Checks the policy document alone, and returns its canonical form and checksum. Whether the agent types that a pack is assigned to can use it is checked when it is published or assigned. Nothing is stored.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param input body PolicyDocumentInput true "Policy document"
// @Success 200 {object} map[string]PolicyValidationResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Router /policy-packs/validate [post]
// @Security BearerAuth
func (a *API) validatePolicy(c *gin.Context) {
	var in PolicyDocumentInput
	if !bindPolicyInput(c, &in) {
		return
	}
	content, checksum, err := services.ValidatePolicy(in.Policy)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": PolicyValidationResponse{Policy: json.RawMessage(content), Checksum: checksum}})
}

// @Summary List the versions of a policy pack
// @Description Newest first, without the policy documents.
// @Tags policy-packs
// @Produce json
// @Param id path string true "Pack ID"
// @Success 200 {object} map[string][]PolicyPackVersionResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/versions [get]
// @Security BearerAuth
func (a *API) listPolicyPackVersions(c *gin.Context) {
	versions, err := a.policyPacks().Versions(c.Param("id"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	out := make([]PolicyPackVersionResponse, 0, len(versions))
	for _, v := range versions {
		out = append(out, policyPackVersionResponse(v, false))
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Get a version of a policy pack
// @Tags policy-packs
// @Produce json
// @Param id path string true "Pack ID"
// @Param version path string true "Version"
// @Success 200 {object} map[string]PolicyPackVersionResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/versions/{version} [get]
// @Security BearerAuth
func (a *API) getPolicyPackVersion(c *gin.Context) {
	v, err := a.policyPacks().Version(c.Param("id"), c.Param("version"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": policyPackVersionResponse(*v, true)})
}

// @Summary Publish a version of a policy pack
// @Description Stores the policy as the next version and makes it current, which also applies it wherever the pack is assigned. A policy that an agent type there cannot use is refused (400). A version never changes. Policies that lock settings need the Enterprise Edition (402).
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyDocumentInput true "Policy document"
// @Success 201 {object} map[string]PolicyPackVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/versions [post]
// @Security BearerAuth
func (a *API) publishPolicyPackVersion(c *gin.Context) {
	var in PolicyDocumentInput
	if !bindPolicyInput(c, &in) {
		return
	}
	v, err := a.policyPacks().Publish(c.Param("id"), in.Policy, currentUserID(c))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"data": policyPackVersionResponse(*v, true)})
}

// @Summary Roll back a policy pack
// @Description Makes an existing version current again, wherever the pack is assigned. A policy that an agent type there cannot use is refused (400).
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyRollbackInput true "Version"
// @Success 200 {object} map[string]PolicyPackVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/rollback [post]
// @Security BearerAuth
func (a *API) rollbackPolicyPack(c *gin.Context) {
	var in PolicyRollbackInput
	if !bindPolicyInput(c, &in) {
		return
	}
	v, err := a.policyPacks().Rollback(c.Param("id"), in.Version)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": policyPackVersionResponse(*v, true)})
}

// @Summary List policy pack assignments
// @Tags policy-packs
// @Produce json
// @Param pack_id query string false "Only this pack's"
// @Success 200 {object} map[string][]models.AgentPolicyAssignment
// @Router /policy-assignments [get]
// @Security BearerAuth
func (a *API) listPolicyAssignments(c *gin.Context) {
	out, err := a.policyPacks().Assignments(c.Query("pack_id"))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary Assign a policy pack
// @Description To an agent type Studio-wide, to a project, or to an agent type in a project, replacing the pack assigned there. The most specific assignment applies: agent type in the project, then the project, then the agent type Studio-wide. It follows the pack's current version. A policy that the agent type cannot use is refused (400).
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param input body PolicyAssignmentInput true "Assignment"
// @Success 200 {object} map[string]models.AgentPolicyAssignment
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /policy-assignments [put]
// @Security BearerAuth
func (a *API) assignPolicyPack(c *gin.Context) {
	var in PolicyAssignmentInput
	if !bindPolicyInput(c, &in) {
		return
	}
	change, err := a.policyPacks().Replace(in.AgentType, in.ProjectID, in.PackID, nil)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportPolicyChange(c, change)
	c.JSON(http.StatusOK, gin.H{"data": change.New})
}

// reportPolicyChange puts a changed assignment on the audit record. Only the
// transaction that changed it knows which pack was in force before.
func reportPolicyChange(c *gin.Context, change services.PolicyAssignmentChange) {
	var out audit.Change
	if change.Old != nil {
		out.ID, out.Old = strconv.FormatUint(uint64(change.Old.ID), 10), change.Old
	}
	if change.New != nil {
		out.ID, out.New = strconv.FormatUint(uint64(change.New.ID), 10), change.New
	}
	audit.ReportChange(c, out)
}

// @Summary Remove a policy pack assignment
// @Description Where no other assignment applies, agents that are signed in lose their managed policy.
// @Tags policy-packs
// @Param id path int true "Assignment ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @Router /policy-assignments/{id} [delete]
// @Security BearerAuth
func (a *API) removePolicyAssignment(c *gin.Context) {
	id, err := strconv.ParseUint(c.Param("id"), 10, 32)
	if err != nil {
		respondPolicyPackError(c, services.ErrPolicyAssignmentNotFound)
		return
	}
	removed, err := a.policyPacks().Unassign(uint(id))
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportPolicyChange(c, services.PolicyAssignmentChange{Old: removed})
	c.Status(http.StatusNoContent)
}
