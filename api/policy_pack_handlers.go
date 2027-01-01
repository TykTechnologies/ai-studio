package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/mdmpack"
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

// PolicyConfirmation names the agent types for which the admin accepts that
// they do not enforce all that the policy locks, let the user loosen it, or may
// not work with the policy.
// Without one that is needed, the answer is a 409 with a
// PolicyConfirmationResponse.
type PolicyConfirmation struct {
	Confirmed []string `json:"confirmed_agent_types"`
}

// PolicyConfirmationResponse says which agent types have to be confirmed, and
// what they do not enforce or when they may not work.
type PolicyConfirmationResponse struct {
	ErrorResponse
	NeedsConfirmation []services.AgentPolicyReport `json:"needs_confirmation"`
}

// PolicyPublishInput is a policy to publish.
type PolicyPublishInput struct {
	PolicyDocumentInput
	PolicyConfirmation
}

// PolicyPreviewInput is a draft, or a published version, to show as the
// settings of the agents. With neither, it is the current version.
type PolicyPreviewInput struct {
	Policy  json.RawMessage `json:"policy" swaggertype:"object"`
	Version string          `json:"version"`
	// ProjectID is the project that the settings are for.
	ProjectID *uint `json:"project_id"`
	// AgentTypes are the ones to show, by default all with settings.
	AgentTypes []string `json:"agent_types"`
	// Delivery is "machine", "served" or "user", by default how each agent
	// type gets a policy that is assigned to it.
	Delivery string `json:"delivery"`
}

// PolicyMDMPackInput says what machines a pack is for.
type PolicyMDMPackInput struct {
	// AgentType is an id in the agent type catalog, such as "claude_code".
	AgentType string           `json:"agent_type"`
	Platform  mdmpack.Platform `json:"platform" swaggertype:"string" enums:"macos,windows,linux"`
	// Delivery is "machine" for settings that are complete on the machine, or
	// "served" for what the machine needs where Studio serves the rest. By
	// default it is how the agent type gets an assigned policy.
	Delivery string `json:"delivery" enums:"machine,served"`
	// ProjectID is the project that the settings are for.
	ProjectID *uint `json:"project_id"`
	PolicyConfirmation
}

// PolicyRollbackInput names the version to make current.
type PolicyRollbackInput struct {
	Version string `json:"version"`
	PolicyConfirmation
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
	// Agents is what becomes of the policy in the agent types that the pack
	// is assigned to. Only publishing and rolling back answer with it.
	Agents []services.AgentPolicyReport `json:"agents,omitempty"`
	// Note says which agent types get nothing from the pack, if it is
	// assigned to a whole project. It comes with Agents.
	Note string `json:"note,omitempty"`
	// EndedRollout is the rollout that rolling back ended.
	EndedRollout *PolicyRolloutResponse `json:"ended_rollout,omitempty"`
}

// PolicyAssignmentInput assigns a pack to an agent type Studio-wide (no
// project_id), to a project (no agent_type), or to an agent type in a
// project.
type PolicyAssignmentInput struct {
	AgentType string `json:"agent_type"`
	ProjectID *uint  `json:"project_id"`
	PackID    string `json:"pack_id"`
	PolicyConfirmation
}

// PolicyAssignmentResponse is an assignment that was just made.
type PolicyAssignmentResponse struct {
	models.AgentPolicyAssignment
	// Note says which agent types get nothing from the pack, if it is
	// assigned to a whole project.
	Note string `json:"note,omitempty"`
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
	if respondPolicyConfirmation(c, err) {
		return
	}
	switch {
	case errors.Is(err, services.ErrPolicyPackNotFound), errors.Is(err, services.ErrPolicyPackVersionNotFound), errors.Is(err, services.ErrPolicyAssignmentNotFound),
		errors.Is(err, services.ErrPolicyRolloutNotFound):
		jsonError(c, http.StatusNotFound, "Not Found", err.Error())
	case errors.Is(err, services.ErrPolicyPackExists), errors.Is(err, services.ErrPolicyPackIDUsed), errors.Is(err, services.ErrPolicyPackAssigned), errors.Is(err, services.ErrPolicyAssignmentConflict),
		errors.Is(err, services.ErrPolicyRolloutEnded):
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

// respondPolicyConfirmation answers a *services.PolicyConfirmationError and
// reports whether err is one.
func respondPolicyConfirmation(c *gin.Context, err error) bool {
	var confirm *services.PolicyConfirmationError
	if !errors.As(err, &confirm) {
		return false
	}
	c.JSON(http.StatusConflict, PolicyConfirmationResponse{
		ErrorResponse:     createErrorResponse("Confirmation needed", confirm.Error()),
		NeedsConfirmation: confirm.Reports,
	})
	return true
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
// @Description Refused while it is assigned. An active rollout of it is cancelled. If it had versions, its id cannot be used again.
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

// @Summary Preview a policy
// @Description Shows a draft, a published version, or the current version as the settings of each agent type, with what the agent does differently, and the changes from the current version as the agent reads them. An agent type with needs_confirmation has to be in confirmed_agent_types to assign the policy to it, and to publish the policy or roll back to it if the pack is assigned to it; this is set for every agent type shown, assigned or not. One with refused gets no settings; if Studio serves them and the reason is in the policy, the policy cannot be published while the pack is assigned to it. project_id needs read access to that project. Nothing is stored.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyPreviewInput true "What to show"
// @Success 200 {object} map[string]services.PolicyPreview
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /policy-packs/{id}/preview [post]
// @Security BearerAuth
func (a *API) previewPolicyPack(c *gin.Context) {
	var in PolicyPreviewInput
	if !bindPolicyInput(c, &in) {
		return
	}
	if !a.policyProjectVisible(c, in.ProjectID) {
		return
	}
	out, err := a.previewPolicy(c.Param("id"), services.PolicyPreviewInput{
		Policy: in.Policy, Version: in.Version, ProjectID: in.ProjectID,
		AgentTypes: in.AgentTypes, Delivery: emit.Delivery(in.Delivery),
	})
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// policyProjectVisible is false, with an answer written, when the caller may
// not read the project that settings are asked for. nil is no project.
func (a *API) policyProjectVisible(c *gin.Context, id *uint) bool {
	return id == nil || a.requireVisibleObject(c, "projects", &models.Project{}, *id, authz.Read("projects"), projectNotFound)
}

// previewPolicy is PolicyPackService.Preview with this Studio's URLs.
func (a *API) previewPolicy(id string, in services.PolicyPreviewInput) (*services.PolicyPreview, error) {
	var err error
	if in.StudioURL, in.SignInURL, err = a.policyURLs(); err != nil {
		return nil, err
	}
	return a.policyPacks().Preview(id, in)
}

// policyURLs returns this Studio's base URL and the ones that agent types
// sign in at.
func (a *API) policyURLs() (studioURL string, signInURL func(agentType string) string, err error) {
	base := config.Get("").AuthServerURL
	studio, err := a.publicURL(base, "")
	if err != nil {
		return "", nil, err
	}
	return studio.String(), func(agentType string) string {
		u, err := a.publicURL(base, signInPath(agentType, ""))
		if err != nil { // the same base URL as above
			return ""
		}
		return u.String()
	}, nil
}

// policyInForceResponse is v, which was just put in force, with what becomes
// of it in the agent types that its pack is assigned to.
func (a *API) policyInForceResponse(v models.PolicyPackVersion) PolicyPackVersionResponse {
	out := policyPackVersionResponse(v, true)
	preview, err := a.previewPolicy(v.PackID, services.PolicyPreviewInput{Version: v.Version})
	if err != nil {
		// It is in force all the same.
		slog.Error("the agents' settings for a published policy could not be checked", "pack_id", v.PackID, "pack_version", v.Version, "error", agentpolicy.LogError(err))
		return out
	}
	out.Note = preview.Note
	for _, agent := range preview.Agents {
		if agent.Assigned {
			out.Agents = append(out.Agents, agent.AgentPolicyReport)
		}
	}
	return out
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

// @Summary Download a version of a policy pack for managed machines
// @Description A zip archive with what puts the version in force on the machines of one platform: a configuration profile for macOS, registry and Group Policy files for Windows, or root-owned files with an install script for Linux. Every file carries the pack's id, version and checksum, or has them next to it. If the agent type does not enforce all that the policy locks, or may not work with it, the answer is a 409 that says why, until confirmed_agent_types names the agent type. project_id needs read access to that project. Enterprise Edition (402).
// @Tags policy-packs
// @Accept json
// @Produce application/zip
// @Param id path string true "Pack ID"
// @Param version path string true "Version"
// @Param input body PolicyMDMPackInput true "Agent type, platform and project"
// @Success 200 {file} file
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Failure 500 {object} ErrorResponse
// @Router /policy-packs/{id}/versions/{version}/mdm-pack [post]
// @Security BearerAuth
func (a *API) downloadPolicyMDMPack(c *gin.Context) {
	if !mdmpack.IsEnterpriseAvailable() {
		c.JSON(http.StatusPaymentRequired, authz.EnterpriseRequired(mdmpack.ErrEnterpriseFeature.Error()))
		return
	}
	var body PolicyMDMPackInput
	if !bindPolicyInput(c, &body) || !a.policyProjectVisible(c, body.ProjectID) {
		return
	}
	in := services.PolicyMDMPackInput{
		Version: c.Param("version"), AgentType: body.AgentType, Platform: body.Platform,
		Delivery: emit.Delivery(body.Delivery), ProjectID: body.ProjectID, Confirmed: body.Confirmed,
	}
	var err error
	if in.StudioURL, in.SignInURL, err = a.policyURLs(); err != nil {
		respondPolicyPackError(c, err)
		return
	}
	conf := config.Get("")
	packs := mdmpack.NewService(mdmpack.Signing{CertPath: conf.MDMSigningCertPath, KeyPath: conf.MDMSigningKeyPath})
	pack, err := a.policyPacks().MDMPack(packs, c.Param("id"), in)
	if errors.Is(err, mdmpack.ErrSigning) {
		slog.Error("a policy pack's configuration profile could not be signed", "error", err)
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", mdmpack.ErrSigning.Error())
		return
	}
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{Confirmed: in.Confirmed})
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=%q", pack.Name))
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/zip", pack.Content)
}

// @Summary Publish a version of a policy pack
// @Description Stores the policy as the next version and makes it current, which also applies it wherever the pack is assigned. A policy that an agent type there cannot use is refused (400). If an agent type there does not enforce all that the policy locks, or may not work with it, the answer is a 409 that says why, until confirmed_agent_types names the agent type. A version never changes. Policies that lock settings need the Enterprise Edition (402). While a rollout of the pack is active the answer is a 409 with that rollout.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyPublishInput true "Policy document"
// @Success 201 {object} map[string]PolicyPackVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /policy-packs/{id}/versions [post]
// @Security BearerAuth
func (a *API) publishPolicyPackVersion(c *gin.Context) {
	var in PolicyPublishInput
	if !bindPolicyInput(c, &in) {
		return
	}
	v, err := a.policyPacks().Publish(c.Param("id"), in.Policy, currentUserID(c), in.Confirmed...)
	if a.respondActiveRollout(c, err) {
		return
	}
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{Confirmed: in.Confirmed})
	c.JSON(http.StatusCreated, gin.H{"data": a.policyInForceResponse(*v)})
}

// @Summary Roll back a policy pack
// @Description Makes an existing version current again, wherever the pack is assigned and for everyone: an active rollout ends, and is in ended_rollout. A policy that an agent type there cannot use is refused (400). If an agent type there does not enforce all that the policy locks, or may not work with it, the answer is a 409 that says why, until confirmed_agent_types names the agent type.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param id path string true "Pack ID"
// @Param input body PolicyRollbackInput true "Version"
// @Success 200 {object} map[string]PolicyPackVersionResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /policy-packs/{id}/rollback [post]
// @Security BearerAuth
func (a *API) rollbackPolicyPack(c *gin.Context) {
	var in PolicyRollbackInput
	if !bindPolicyInput(c, &in) {
		return
	}
	v, ended, err := a.policyPacks().Rollback(c.Param("id"), in.Version, currentUserID(c), in.Confirmed...)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{Confirmed: in.Confirmed})
	out := a.policyInForceResponse(*v)
	if ended != nil {
		out.EndedRollout = &a.policyRolloutResponses(c, *ended)[0]
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// @Summary List policy pack assignments
// @Description Those of teams are at /policy-team-assignments.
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
// @Description To an agent type Studio-wide, to a project, or to an agent type in a project, replacing the pack assigned there. The most specific assignment applies: agent type in the project, then the project, then the agent type for one of the user's teams (PUT /policy-team-assignments), then the agent type Studio-wide. It follows the pack's current version. A policy that the agent type cannot use is refused (400). If an agent type there does not enforce all that the policy locks, or may not work with it, the answer is a 409 that says why, until confirmed_agent_types names the agent type.
// @Tags policy-packs
// @Accept json
// @Produce json
// @Param input body PolicyAssignmentInput true "Assignment"
// @Success 200 {object} map[string]PolicyAssignmentResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 409 {object} PolicyConfirmationResponse
// @Router /policy-assignments [put]
// @Security BearerAuth
func (a *API) assignPolicyPack(c *gin.Context) {
	var in PolicyAssignmentInput
	if !bindPolicyInput(c, &in) {
		return
	}
	change, err := a.policyPacks().Replace(in.AgentType, in.ProjectID, in.PackID, nil, in.Confirmed...)
	if err != nil {
		respondPolicyPackError(c, err)
		return
	}
	reportPolicyChange(c, change, in.Confirmed)
	out := PolicyAssignmentResponse{AgentPolicyAssignment: *change.New}
	if in.AgentType == "" {
		out.Note = services.WholeProjectNote
	}
	c.JSON(http.StatusOK, gin.H{"data": out})
}

// reportPolicyChange puts a changed assignment on the audit record. Only the
// transaction that changed it knows which pack was in force before.
func reportPolicyChange(c *gin.Context, change services.PolicyAssignmentChange, confirmed []string) {
	out := audit.Change{Confirmed: confirmed}
	if change.Old != nil {
		out.ID, out.Old = strconv.FormatUint(uint64(change.Old.ID), 10), policyAssignmentRow(change.Old)
	}
	if change.New != nil {
		out.ID, out.New = strconv.FormatUint(uint64(change.New.ID), 10), policyAssignmentRow(change.New)
	}
	audit.ReportChange(c, out)
}

// policyAssignmentRow is a's database row, which for a team's is one of
// another table.
func policyAssignmentRow(a *models.AgentPolicyAssignment) any {
	if a.GroupID == nil {
		return a
	}
	return &models.AgentPolicyGroupAssignment{ID: a.ID, GroupID: *a.GroupID, AgentType: a.AgentType, Priority: a.Priority,
		PackID: a.PackID, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt}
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
	reportPolicyChange(c, services.PolicyAssignmentChange{Old: removed}, nil)
	c.Status(http.StatusNoContent)
}
