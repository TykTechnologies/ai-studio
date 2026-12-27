package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// Project membership (Enterprise; Community Edition answers 402). Joining
// (accepting an invite) creates the member's member App: approved, with
// the project's assets and the member's allocation as its budget (D5). The
// admin routes list, suspend, reactivate and remove members and set their
// allocations; the portal routes act only on the caller's own memberships.
// Membership is not a Workspace grant: it adds no role binding and no
// Workspace visibility (DESIGN sections 6 and 10).

// ProjectMembersBody is a project's members.
type ProjectMembersBody struct {
	Data []projects.Member `json:"data"`
}

// ProjectMemberBody is one member.
type ProjectMemberBody struct {
	Data projects.Member `json:"data"`
}

// ProjectMemberUpdateBody is the body of PATCH /projects/:id/members/:user_id.
type ProjectMemberUpdateBody struct {
	Data projects.MemberUpdate `json:"data"`
}

// MyProjectView is a membership as the member sees it in the portal: the
// project as the admin API serializes it (serializeProject), not the raw
// model, plus the membership. A member without a project role does not
// get the project's budget figures (MyProjectAttributes).
type MyProjectView struct {
	Project  MyProjectResponse      `json:"project"`
	Status   string                 `json:"status"`
	AppID    *uint                  `json:"app_id"`
	Assets   []projects.Asset       `json:"assets"`
	Usage    *projects.MemberBudget `json:"usage,omitempty"`
	JoinedAt time.Time              `json:"joined_at"`
	Role     string                 `json:"role,omitempty"`
}

// MyProjectResponse is a project as a member sees it, JSON:API shaped like
// ProjectResponse.
type MyProjectResponse struct {
	Type       string              `json:"type"`
	ID         string              `json:"id"`
	Attributes MyProjectAttributes `json:"attributes"`
}

// MyProjectAttributes are ProjectResponseAttributes without the budget
// figures, which come only with a project role (Lead or Coordinator,
// ProjectBudgetAttributes). A plain member sees their own allocation and
// spend (GET /common/projects/{id}/usage) and the ceiling as a percentage,
// never the project's budget: with it they could work out the project's
// spend, and from that the other members' (DESIGN section 11). The keys are
// absent, not null, since a null budget means "no limit".
type MyProjectAttributes struct {
	WorkspaceID uint      `json:"workspace_id"`
	Name        string    `json:"name"`
	BudgetCode  string    `json:"budget_code"`
	Description string    `json:"description"`
	Status      string    `json:"status"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	ExternalRefAttributes
	*ProjectBudgetAttributes
}

// ProjectBudgetAttributes are a project's budget figures, as in
// ProjectResponseAttributes.
type ProjectBudgetAttributes struct {
	MonthlyBudget           *float64   `json:"monthly_budget"`
	BudgetPeriod            string     `json:"budget_period"`
	BudgetStartDate         *time.Time `json:"budget_start_date"`
	Enforcement             string     `json:"enforcement"`
	DefaultMemberAllocation *float64   `json:"default_member_allocation"`
}

// memberSeesBudget reports whether the member's project role shows them
// the project's budget figures.
func memberSeesBudget(role string) bool {
	return role == models.ProjectRoleLead || role == models.ProjectRoleCoordinator
}

func myProjectView(mp *projects.MyProject) MyProjectView {
	// A suspended membership voids the caller's role on the project
	// (models.ProjectRoleInForce): no role, so no budget figures. A removed
	// one is not listed.
	role := mp.Role
	if !models.MembershipKeepsRole(mp.Status) {
		role = ""
	}
	full := serializeProject(&mp.Project)
	a := full.Attributes
	attrs := MyProjectAttributes{
		WorkspaceID: a.WorkspaceID, Name: a.Name, BudgetCode: a.BudgetCode, Description: a.Description,
		Status: a.Status, CreatedAt: a.CreatedAt, UpdatedAt: a.UpdatedAt, ExternalRefAttributes: a.ExternalRefAttributes,
	}
	if memberSeesBudget(role) {
		attrs.ProjectBudgetAttributes = &ProjectBudgetAttributes{
			MonthlyBudget: a.MonthlyBudget, BudgetPeriod: a.BudgetPeriod, BudgetStartDate: a.BudgetStartDate,
			Enforcement: a.Enforcement, DefaultMemberAllocation: a.DefaultMemberAllocation,
		}
	}
	return MyProjectView{
		Project: MyProjectResponse{Type: full.Type, ID: full.ID, Attributes: attrs},
		Status:  mp.Status, AppID: mp.AppID, Assets: mp.Assets, Usage: mp.Usage, JoinedAt: mp.JoinedAt, Role: role,
	}
}

// MyProjectsBody is the caller's memberships.
type MyProjectsBody struct {
	Data []MyProjectView `json:"data"`
}

// MyProjectBody is one of the caller's memberships.
type MyProjectBody struct {
	Data MyProjectView `json:"data"`
}

// ProjectKeyBody is the caller's key for a project.
type ProjectKeyBody struct {
	Data projects.Key `json:"data"`
}

// checkMemberAppUpdate refuses (409 managed_by_project), before anything
// is written, an App update that would move a member App to another
// Workspace, switch it on or off, or change its MCP servers or plugin
// resources. Its name,
// owner, budget, period and other assets are refused by the service
// (UpdateApp). It writes the response and returns false when refused.
func (a *API) checkMemberAppUpdate(c *gin.Context, stored *models.App, moveTo *uint, input *AppInput, plugins []services.PluginResourceSelection) bool {
	if !stored.ManagedByProject {
		return true
	}
	if moveTo != nil && *moveTo != stored.WorkspaceID {
		writeProjectRefusal(c, projects.ErrManagedByProject.WithMessage(
			"this App is managed by its project, so it stays in the project's Workspace"))
		return false
	}
	if active := input.Data.Attributes.IsActive; active != nil && *active != stored.IsActive {
		writeProjectRefusal(c, projects.ErrManagedByProject.WithMessage(
			"this App is managed by its project, so it is not switched on or off here: suspend, reactivate or remove the member instead"))
		return false
	}
	err := a.service.CheckMemberAppResources(stored.ID, input.Data.Attributes.MCPServerIDs, plugins)
	if err == nil {
		return true
	}
	if !writeProjectRefusal(c, err) {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "the request could not be completed")
	}
	return false
}

// @Summary List a project's members
// @Description Every user membership (active, suspended, removed; agents are listed by GET /projects/{id}/members/agents) with the effective allocation, whether it is the project's default, and when the member's key was last used. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectMembersBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members [get]
// @Security BearerAuth
func (a *API) listProjectMembers(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	members, err := a.service.ProjectsService().ListMembers(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectMembersBody{Data: members})
}

// @Summary Change a project member
// @Description status suspends (active to suspended: the member's key stops working) or reactivates a member; allocation sets the member's own allocation and use_default drops it (back to the project's default). The allocation is the member App's budget. Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param user_id path int true "User ID"
// @Param body body ProjectMemberUpdateBody true "Change"
// @Success 200 {object} ProjectMemberBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id}/members/{user_id} [patch]
// @Security BearerAuth
func (a *API) updateProjectMember(c *gin.Context) {
	p, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	userID, ok := parseUintParam(c, "user_id")
	if !ok {
		return
	}
	var body ProjectMemberUpdateBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	// A member's own allocation is a Lead's; a Coordinator suspends and
	// reactivates (DESIGN section 10).
	if !full && (body.Data.Allocation != nil || body.Data.UseDefault) &&
		!authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, p.ID), authz.ProjectLead) {
		projectRoleLimit(c, "a Project Coordinator suspends and reactivates members; a member's allocation needs a Project Lead or projects write")
		return
	}
	m, err := a.service.ProjectsService().UpdateMember(c.Request.Context(), actingUser(c), p.ID, userID, body.Data)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectMemberBody{Data: *m})
}

// @Summary Remove a project member
// @Description The member App is deactivated and kept for history and reports; rejoining needs a new invite. Enterprise.
// @Tags projects
// @Param id path int true "Project ID"
// @Param user_id path int true "User ID"
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/{user_id} [delete]
// @Security BearerAuth
func (a *API) removeProjectMember(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	userID, ok := parseUintParam(c, "user_id")
	if !ok {
		return
	}
	if err := a.service.ProjectsService().RemoveMember(c.Request.Context(), actingUser(c), p.ID, userID); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ProjectAgentMembersBody is a project's agent members.
type ProjectAgentMembersBody struct {
	Data []projects.AgentMember `json:"data"`
}

// ProjectAgentMemberBody is one agent member.
type ProjectAgentMemberBody struct {
	Data projects.AgentMember `json:"data"`
}

// ProjectAgentMemberInputBody is the body of POST
// /projects/:id/members/agents.
type ProjectAgentMemberInputBody struct {
	Data projects.AgentMemberInput `json:"data"`
}

// agentMembers is the projects service's AgentMembers, or a 402.
func (a *API) agentMembers(c *gin.Context) (projects.AgentMembers, bool) {
	am, err := projects.AgentMembersOf(a.service.ProjectsService())
	if err != nil {
		writeProjectError(c, err)
		return nil, false
	}
	return am, true
}

// @Summary List a project's agent members
// @Description Every agent membership (active, suspended, removed): the agent App (app_id, name, agent_type, agent_status), the effective allocation and whether it is the project's default. Users are listed by GET /projects/{id}/members. Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectAgentMembersBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/agents [get]
// @Security BearerAuth
func (a *API) listProjectAgentMembers(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	am, ok := a.agentMembers(c)
	if !ok {
		return
	}
	members, err := am.ListAgentMembers(c.Request.Context(), actingUser(c), p.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAgentMembersBody{Data: members})
}

// @Summary Add an agent member to a project
// @Description Creates an agent App (kind agent, owned by the project) with the project's assets, the allocation (or the project's default) as its budget and the project's period, and makes it a member. Add identity bindings with POST /apps/{app_id}/bindings. An allocation needs a Project Lead or projects write. Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectAgentMemberInputBody true "Agent"
// @Success 201 {object} ProjectAgentMemberBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} IdentityRequirementsEdgesError "A conflict; for min_assurance, edges lists the Microgateways that would receive the App and cannot enforce it"
// @Router /projects/{id}/members/agents [post]
// @Security BearerAuth
func (a *API) addProjectAgentMember(c *gin.Context) {
	p, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	var body ProjectAgentMemberInputBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	if !full && body.Data.Allocation != nil && !authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, p.ID), authz.ProjectLead) {
		projectRoleLimit(c, "a Project Coordinator adds agents on the project's default allocation; an allocation of its own needs a Project Lead or projects write")
		return
	}
	am, ok := a.agentMembers(c)
	if !ok {
		return
	}
	// A member App has no namespace: every edge gets it.
	if !a.checkAgentMinAssuranceWrite(c, &body.Data.MinAssurance, nil, "") {
		return
	}
	m, err := am.AddAgentMember(c.Request.Context(), actingUser(c), p.ID, body.Data)
	if writeAgentError(c, err) {
		return
	}
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusCreated, ProjectAgentMemberBody{Data: *m})
}

// @Summary Change a project's agent member
// @Description status suspends (the agent's status becomes suspended and its key stops working) or reactivates an agent member; one suspended with projects write (an administrator) is reactivated only with projects write (409 for a project role); allocation sets its own allocation and use_default drops it. A member's allocation needs a Project Lead or projects write. Setting an agent that awaits approval active approves it: this needs the publish permission on apps, and an administrator to approve a SPIFFE ID (403 otherwise). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param app_id path int true "Agent App ID"
// @Param body body ProjectMemberUpdateBody true "Change"
// @Success 200 {object} ProjectAgentMemberBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id}/members/agents/{app_id} [patch]
// @Security BearerAuth
func (a *API) updateProjectAgentMember(c *gin.Context) {
	p, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	appID, ok := parseUintParam(c, "app_id")
	if !ok {
		return
	}
	var body ProjectMemberUpdateBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	if !full && (body.Data.Allocation != nil || body.Data.UseDefault) &&
		!authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, p.ID), authz.ProjectLead) {
		projectRoleLimit(c, "a Project Coordinator suspends and reactivates members; a member's allocation needs a Project Lead or projects write")
		return
	}
	am, ok := a.agentMembers(c)
	if !ok {
		return
	}
	if !a.approvePendingAgentByPatch(c, am, p, appID, &body.Data) {
		return
	}
	// Projects write makes this an administrator's change: a suspension then
	// holds the agent, and only such a change lifts it. A project role alone
	// does not, whatever route its holder takes.
	ctx := audit.WithActingUser(c.Request.Context(), currentUserID(c))
	suspend := full && body.Data.Status != nil && *body.Data.Status == models.ProjectMemberSuspended
	if suspend {
		ctx = services.WithAgentStatusByAdmin(ctx, models.AgentStatusSuspended)
	} else if full && body.Data.Status != nil && *body.Data.Status == models.ProjectMemberActive {
		ctx = services.WithAgentStatusByAdmin(ctx, models.AgentStatusActive)
	}
	m, err := am.UpdateAgentMember(ctx, actingUser(c), p.ID, appID, body.Data)
	if err == nil && suspend {
		// Also when it was suspended already (by the Lead, say).
		err = a.service.HoldAgentMember(ctx, appID)
	}
	if writeAgentError(c, err) {
		return
	}
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectAgentMemberBody{Data: *m})
}

// @Summary Remove a project's agent member
// @Description The agent App is revoked (final) and its key switched off; the App and its history stay for reports. Enterprise.
// @Tags projects
// @Param id path int true "Project ID"
// @Param app_id path int true "Agent App ID"
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/members/agents/{app_id} [delete]
// @Security BearerAuth
func (a *API) removeProjectAgentMember(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	appID, ok := parseUintParam(c, "app_id")
	if !ok {
		return
	}
	am, ok := a.agentMembers(c)
	if !ok {
		return
	}
	// Removing an agent awaiting approval rejects its identity, as the
	// approvals list does: the App is revoked, its binding kept rejected,
	// its awaiting-approval flag cleared and the edges told. That needs
	// what rejecting a token client needs (delete on apps in the project's
	// Workspace); a project role is not enough.
	if pending, ok := a.pendingAgentOf(c, p, appID); !ok {
		return
	} else if pending {
		if !a.holdsIn(c, p.WorkspaceID, authz.Delete("apps")) {
			if !c.IsAborted() {
				projectRoleLimit(c, "this agent awaits approval: rejecting it needs the delete permission on apps; a project role is not enough")
			}
			return
		}
		if err := a.service.RejectTokenBinding(appID, currentUserID(c)); err != nil {
			respondTokenBindingApprovalError(c, err)
			return
		}
		c.Status(http.StatusNoContent)
		return
	}
	if err := am.RemoveAgentMember(audit.WithActingUser(c.Request.Context(), currentUserID(c)), actingUser(c), p.ID, appID); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// projectAppOf reports whether appID is an App of project p; false with ok
// for a missing App or another project's (the caller answers 404 for it).
// Any other read error is answered (ok false): a pending agent is never
// taken for an ordinary member because its App could not be read.
func (a *API) projectAppOf(c *gin.Context, p *models.Project, appID uint) (mine, ok bool) {
	app, err := a.service.GetAppByID(appID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, true
	}
	if err != nil {
		writeProjectError(c, err)
		return false, false
	}
	return app.ProjectID != nil && *app.ProjectID == p.ID, true
}

// pendingAgentOf reports whether appID is an agent of project p awaiting
// approval; false with ok for any other App (the caller answers for it).
// ok is false once a response was written.
func (a *API) pendingAgentOf(c *gin.Context, p *models.Project, appID uint) (pending, ok bool) {
	if mine, ok := a.projectAppOf(c, p, appID); !mine || !ok {
		return false, ok
	}
	pm, err := projects.PendingAgentMembersOf(a.service.ProjectsService())
	if err != nil {
		writeProjectError(c, err)
		return false, false
	}
	pending, err = pm.PendingAgentApp(c.Request.Context(), appID)
	if err != nil {
		writeProjectError(c, err)
		return false, false
	}
	return pending, true
}

// portalProjectUser is the signed-in portal user, or a 401.
func portalProjectUser(c *gin.Context) (*models.User, bool) {
	user, ok := currentUser(c)
	if !ok || user == nil {
		simpleError(c, http.StatusUnauthorized, "Unauthorized", "sign in first")
		return nil, false
	}
	return user, true
}

// @Summary Join a project (accept one of my invites)
// @Description Creates the caller's member App, ready to use: the project's assets, the caller's allocation as its budget, an active key. Accepting an invite already accepted answers the same membership. A closed invite is refused (409); a license limit refuses the join (409) and leaves the invite pending. The project's budget figures (monthly_budget, budget_period, budget_start_date, enforcement, default_member_allocation) are sent only to its Leads and Coordinators. Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Invite ID"
// @Success 200 {object} MyProjectBody
// @Failure 400 {object} ErrorResponse "The caller's team has no budget left for the allocation; the invite stays pending"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/project-invites/{id}/accept [post]
// @Security BearerAuth
func (a *API) acceptMyProjectInvite(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	mp, err := a.service.ProjectsService().AcceptInvite(c.Request.Context(), user, id)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, MyProjectBody{Data: myProjectView(mp)})
}

// @Summary My projects
// @Description The caller's memberships (active and suspended) with their status. The project's budget figures (monthly_budget, budget_period, budget_start_date, enforcement, default_member_allocation) are sent only to its Leads and Coordinators. Enterprise.
// @Tags portal
// @Produce json
// @Success 200 {object} MyProjectsBody
// @Failure 402 {object} ErrorResponse
// @Router /common/projects [get]
// @Security BearerAuth
func (a *API) listMyProjects(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().MyProjects(c.Request.Context(), user)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	views := make([]MyProjectView, 0, len(out))
	for i := range out {
		views = append(views, myProjectView(&out[i]))
	}
	c.JSON(http.StatusOK, MyProjectsBody{Data: views})
}

// @Summary One of my projects
// @Description The project, its assets and the caller's membership. Someone else's project answers 404. The project's budget figures (monthly_budget, budget_period, budget_start_date, enforcement, default_member_allocation) are sent only to its Leads and Coordinators. Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} MyProjectBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/projects/{id} [get]
// @Security BearerAuth
func (a *API) getMyProject(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	mp, err := a.service.ProjectsService().MyProject(c.Request.Context(), user, id)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, MyProjectBody{Data: myProjectView(mp)})
}

// @Summary Leave a project
// @Description The caller's key for the project stops working; spend history stays. Rejoining needs a new invite. Enterprise.
// @Tags portal
// @Param id path int true "Project ID"
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/projects/{id}/leave [post]
// @Security BearerAuth
func (a *API) leaveMyProject(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if err := a.service.ProjectsService().Leave(c.Request.Context(), user, id); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// MyProjectUsage is the caller's own usage in one of their projects: their
// key's figures (spend this period against their allocation, last use,
// requests in 30 days; the App usage summary of their member App) and how
// far the whole project is through its ceiling, as a percentage only.
// Nothing in it names or counts another member.
type MyProjectUsage struct {
	ProjectID uint `json:"project_id"`
	// Usage is nil while the membership has no member App.
	Usage        *AppUsageSummary `json:"usage"`
	SpendTracked bool             `json:"spend_tracked"`
	// CeilingPercentage is the project's spend this period as a percent of
	// its budget ceiling: nil without a ceiling, when spend is not tracked,
	// or when the period mixes currencies (CeilingMixedCurrency).
	CeilingPercentage    *float64 `json:"ceiling_percentage"`
	CeilingMixedCurrency bool     `json:"ceiling_mixed_currency,omitempty"`
}

// MyProjectUsageBody is the body of GET /common/projects/{id}/usage.
type MyProjectUsageBody struct {
	Data MyProjectUsage `json:"data"`
}

// @Summary My usage in a project
// @Description The caller's own spend this period against their allocation, last use and 30-day requests, and the project's ceiling as a percentage. Never another member's spend. Someone else's project answers 404. Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} MyProjectUsageBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/projects/{id}/usage [get]
// @Security BearerAuth
func (a *API) getMyProjectUsage(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	// The membership read is the access check: only the caller's own
	// projects answer.
	mp, err := a.service.ProjectsService().MyProject(c.Request.Context(), user, id)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	now := time.Now()
	out := MyProjectUsage{ProjectID: mp.Project.ID, SpendTracked: budget.IsEnterpriseAvailable()}
	if mp.AppID != nil {
		app, err := a.service.GetAppByID(*mp.AppID)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your usage failed")
			return
		}
		// Only the caller's own member App of this project is read.
		if err == nil && app.OwnedBy(user.ID) && app.ProjectID != nil && *app.ProjectID == mp.Project.ID {
			data, _, err := a.appUsageSummaries([]models.App{*app}, now)
			if err != nil {
				simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your usage failed")
				return
			}
			if u, ok := data[uintID(app.ID)]; ok {
				out.Usage = &u
			}
		}
	}
	p := &mp.Project
	if sp, ok := a.service.Budget.(budget.ProjectSpender); ok && out.SpendTracked && p.IsManaged() {
		// The project's period as its budget report counts it.
		start, _ := budget.SyncPeriod(budget.PeriodKind(p.BudgetPeriod), p.BudgetStartDate, now)
		_, byCurrency, err := sp.ProjectPeriodSpend(p.ID, start.UTC())
		if err != nil {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the project's budget failed")
			return
		}
		_, spent, mixed := budget.SplitCurrency(byCurrency)
		if mixed != nil {
			out.CeilingMixedCurrency = true
		} else {
			pct := ceilingPercent(spent, *p.MonthlyBudget)
			out.CeilingPercentage = &pct
		}
	}
	c.JSON(http.StatusOK, MyProjectUsageBody{Data: out})
}

// ceilingPercent is spent as a percent of ceiling; a zero ceiling with
// any spend is 100 (the project budget report's rule).
func ceilingPercent(spent, ceiling float64) float64 {
	if ceiling <= 0 {
		if spent > 0 {
			return 100
		}
		return 0
	}
	return spent / ceiling * 100
}

// @Summary My key for a project
// @Description The key of the caller's membership, shown again as App keys are. Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectKeyBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/projects/{id}/key [get]
// @Security BearerAuth
func (a *API) getMyProjectKey(c *gin.Context) {
	a.myProjectKey(c, false)
}

// @Summary Rotate my key for a project
// @Description A new secret; the old key stops working at once. A suspended membership is refused (409). Enterprise.
// @Tags portal
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} ProjectKeyBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/projects/{id}/key/rotate [post]
// @Security BearerAuth
func (a *API) rotateMyProjectKey(c *gin.Context) {
	a.myProjectKey(c, true)
}

func (a *API) myProjectKey(c *gin.Context, rotate bool) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	svc := a.service.ProjectsService()
	var (
		k   *projects.Key
		err error
	)
	if rotate {
		k, err = svc.RotateMemberKey(c.Request.Context(), user, id)
	} else {
		k, err = svc.MemberKey(c.Request.Context(), user, id)
	}
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectKeyBody{Data: *k})
}

// registerProjectMemberRoutes adds the admin membership routes.
func (a *API) registerProjectMemberRoutes(ws *permRouter) {
	// Also open to the project's Coordinators and Leads (DESIGN section
	// 10): they list, suspend, reactivate and remove members; a member's
	// allocation needs a Lead (updateProjectMember).
	coordinator := ws.ProjectRole(authz.ProjectCoordinator)
	coordinator.GET("/projects/:id/members", authz.Read("projects"), a.listProjectMembers)
	coordinator.PATCH("/projects/:id/members/:user_id", authz.Write("projects"), a.updateProjectMember)
	coordinator.DELETE("/projects/:id/members/:user_id", authz.Write("projects"), a.removeProjectMember)
	// Agent members (D1 option D), named by their agent App.
	coordinator.GET("/projects/:id/members/agents", authz.Read("projects"), a.listProjectAgentMembers)
	coordinator.POST("/projects/:id/members/agents", authz.Write("projects"), a.addProjectAgentMember)
	coordinator.PATCH("/projects/:id/members/agents/:app_id", authz.Write("projects"), a.updateProjectAgentMember)
	coordinator.DELETE("/projects/:id/members/agents/:app_id", authz.Write("projects"), a.removeProjectAgentMember)
}

// approvePendingAgentByPatch handles a PATCH that sets an agent awaiting
// approval (znqr.15, .275) active: that approves its identity,
// so it needs what approving a token binding needs (publish on apps in the
// project's Workspace); a project role is not enough. An approval comes
// alone (no allocation in the same PATCH), and answers the request itself.
// True when the request is left to the ordinary update (not a pending
// agent of this project); false when it answered it.
func (a *API) approvePendingAgentByPatch(c *gin.Context, am projects.AgentMembers, p *models.Project, appID uint, in *projects.MemberUpdate) bool {
	if in.Status == nil || *in.Status != models.ProjectMemberActive {
		return true
	}
	// Fail closed (pendingAgentOf): without the pending-agent service, or
	// with the App unreadable, a pending agent could not be told from a
	// member.
	pending, ok := a.pendingAgentOf(c, p, appID)
	if !ok {
		return false
	}
	if !pending {
		return true // a member, or not this project's: the update answers
	}
	if !a.holdsIn(c, p.WorkspaceID, authz.Publish("apps")) {
		if !c.IsAborted() {
			projectRoleLimit(c, "this agent awaits approval: approving it needs the publish permission on apps; a project role is not enough")
		}
		return false
	}
	// Approval and an allocation change in one PATCH could not be undone
	// together: approve first, then set the allocation.
	if in.Allocation != nil || in.UseDefault {
		simpleError(c, http.StatusBadRequest, "Bad Request", "this agent awaits approval: approve it (status active) first, then set its allocation")
		return false
	}
	if _, err := a.service.ApproveTokenBinding(appID, currentUserID(c)); err != nil {
		respondTokenBindingApprovalError(c, err)
		return false
	}
	c.JSON(http.StatusOK, ProjectAgentMemberBody{Data: approvedAgentMember(c, am, p.ID, appID)})
	return false
}

// approvedAgentMember is the agent member just approved, read back. The
// approval is committed, so a failed read is not answered as an error: the
// member is then answered as approved (status active, app_id) without the
// rest.
func approvedAgentMember(c *gin.Context, am projects.AgentMembers, projectID, appID uint) projects.AgentMember {
	members, err := am.ListAgentMembers(c.Request.Context(), actingUser(c), projectID)
	if err == nil {
		for _, m := range members {
			if m.AppID != nil && *m.AppID == appID && m.Status != models.ProjectMemberRemoved {
				return m
			}
		}
		err = errors.New("not listed")
	}
	logger.Errorf("Project %d: agent App %d was approved, but reading its membership back failed: %v", projectID, appID, err)
	return projects.AgentMember{ProjectMember: models.ProjectMember{ProjectID: projectID, Kind: models.ProjectMemberKindAgent, AppID: &appID, Status: models.ProjectMemberActive}}
}
