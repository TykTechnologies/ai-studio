package api

import (
	"errors"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// Project invites (Enterprise; Community Edition answers 402). Invite only
// (D4): a user or an email address, never a team. Administrators manage
// them with projects write in the project's Workspace (Leads and
// Coordinators once project roles reach the evaluator,
// midsommar-clean-uise.40); the portal routes act only on the caller's own
// invites. Expiry is lazy: an invite past expires_at is closed as expired
// the next time anything reads or changes invites, so no sweep runs.

// maxInviteDays bounds an invite's expires_in_days.
const maxInviteDays = 90

// ProjectInviteInput is the body of POST /projects/:id/invites: user_id or
// email (one of them), an optional allocation override and expiry.
type ProjectInviteInput struct {
	UserID     *uint    `json:"user_id"`
	Email      string   `json:"email"`
	Allocation *float64 `json:"allocation"`
	// ExpiresInDays defaults to 14; 1 to 90.
	ExpiresInDays *int `json:"expires_in_days"`
}

// ProjectInviteInputBody wraps ProjectInviteInput.
type ProjectInviteInputBody struct {
	Data ProjectInviteInput `json:"data"`
}

// ProjectInviteView is an invite with the names the admin and portal views
// show.
type ProjectInviteView struct {
	models.ProjectInvite
	ProjectName   string `json:"project_name"`
	BudgetCode    string `json:"budget_code"`
	InvitedByName string `json:"invited_by_name"`
	// UserName and UserEmail name the invited account (admin views).
	UserName  string `json:"user_name,omitempty"`
	UserEmail string `json:"user_email,omitempty"`
}

// ProjectInboxInvite is an invite in the invitee's portal inbox, with what
// joining gives: the project's assets, [] when it has none.
type ProjectInboxInvite struct {
	ProjectInviteView
	Assets []projects.Asset `json:"assets"`
}

// ProjectInboxBody is the invitee's inbox.
type ProjectInboxBody struct {
	Data []ProjectInboxInvite `json:"data"`
}

// ProjectInviteBody is one invite.
type ProjectInviteBody struct {
	Data ProjectInviteView `json:"data"`
}

// ProjectInvitesBody is a list of invites.
type ProjectInvitesBody struct {
	Data []ProjectInviteView `json:"data"`
}

// inviteViews adds project, inviter and invitee names to invites.
func (a *API) inviteViews(invites []models.ProjectInvite) ([]ProjectInviteView, error) {
	out := make([]ProjectInviteView, 0, len(invites))
	if len(invites) == 0 {
		return out, nil
	}
	projectIDs := map[uint]bool{}
	userIDs := map[uint]bool{}
	for _, inv := range invites {
		projectIDs[inv.ProjectID] = true
		if inv.InvitedBy != 0 {
			userIDs[inv.InvitedBy] = true
		}
		if inv.UserID != nil {
			userIDs[*inv.UserID] = true
		}
	}
	var ps []models.Project
	if err := a.service.DB.Unscoped().Select("id", "name", "budget_code").Where("id IN ?", inviteIDList(projectIDs)).Find(&ps).Error; err != nil {
		return nil, err
	}
	pByID := make(map[uint]models.Project, len(ps))
	for _, p := range ps {
		pByID[p.ID] = p
	}
	var us []models.User
	if len(userIDs) > 0 {
		if err := a.service.DB.Unscoped().Select("id", "name", "email").Where("id IN ?", inviteIDList(userIDs)).Find(&us).Error; err != nil {
			return nil, err
		}
	}
	uByID := make(map[uint]models.User, len(us))
	for _, u := range us {
		uByID[u.ID] = u
	}
	for _, inv := range invites {
		v := ProjectInviteView{ProjectInvite: inv}
		v.ProjectName = pByID[inv.ProjectID].Name
		v.BudgetCode = pByID[inv.ProjectID].BudgetCode
		v.InvitedByName = uByID[inv.InvitedBy].Name
		if inv.UserID != nil {
			v.UserName = uByID[*inv.UserID].Name
			v.UserEmail = uByID[*inv.UserID].Email
		}
		out = append(out, v)
	}
	return out, nil
}

func inviteIDList(m map[uint]bool) []uint {
	out := make([]uint, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// loadInviteProject reads invite :id and its project, answering 404 when
// either is missing or the project is hidden from the caller, then requires
// perm in the project's Workspace (403), or a Coordinator or Lead role on
// the project.
func (a *API) loadInviteProject(c *gin.Context, perm authz.Permission) (*models.ProjectInvite, bool) {
	id, ok := parseUintParam(c, "id")
	if !ok {
		return nil, false
	}
	if !a.service.ProjectsService().Enabled() {
		writeProjectError(c, projects.ErrEnterpriseFeature)
		return nil, false
	}
	var inv models.ProjectInvite
	if err := a.service.DB.WithContext(c.Request.Context()).First(&inv, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			writeProjectError(c, projects.ErrInviteNotFound)
			return nil, false
		}
		writeProjectError(c, err)
		return nil, false
	}
	p, err := a.service.ProjectsService().Get(c.Request.Context(), actingUser(c), inv.ProjectID)
	if err != nil {
		if errors.Is(err, projects.ErrNotFound) {
			writeProjectError(c, projects.ErrInviteNotFound)
			return nil, false
		}
		writeProjectError(c, err)
		return nil, false
	}
	// A Coordinator or Lead of the project may resend and revoke its
	// invites (DESIGN section 10), as loadProjectFor admits them.
	if held := authz.ProjectRoleOf(c, p.ID); held != "" {
		full := a.visibleIn(c, "projects", p.WorkspaceID) && a.holdsIn(c, p.WorkspaceID, perm)
		switch {
		case c.IsAborted():
			return nil, false
		case full || authz.ProjectRoleSatisfies(held, authz.ProjectCoordinator):
			return &inv, true
		}
		c.AbortWithStatusJSON(http.StatusForbidden, authz.Denied(perm))
		return nil, false
	}
	if !a.requireVisible(c, "projects", p.WorkspaceID, func(c *gin.Context) { writeProjectError(c, projects.ErrInviteNotFound) }) {
		return nil, false
	}
	if !a.requireInWorkspace(c, perm, p.WorkspaceID) {
		return nil, false
	}
	return &inv, true
}

func (a *API) writeInvite(c *gin.Context, status int, inv *models.ProjectInvite) {
	views, err := a.inviteViews([]models.ProjectInvite{*inv})
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(status, ProjectInviteBody{Data: views[0]})
}

// @Summary List a project's invites
// @Description Newest first; status filters (pending, accepted, declined, revoked, expired). Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Project ID"
// @Param status query string false "Invite status"
// @Success 200 {object} ProjectInvitesBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/invites [get]
// @Security BearerAuth
func (a *API) listProjectInvites(c *gin.Context) {
	p, _, ok := a.loadProjectFor(c, authz.Read("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	invites, err := a.service.ProjectsService().ListInvites(c.Request.Context(), actingUser(c), p.ID, c.Query("status"))
	if err != nil {
		writeProjectError(c, err)
		return
	}
	views, err := a.inviteViews(invites)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, ProjectInvitesBody{Data: views})
}

// @Summary Invite a user or an email address to a project
// @Description One of user_id or email. An email that belongs to an account Studio trusts invites that account; otherwise the invite waits for that address's first trusted sign-in. Email and in-app notification. An existing member, or someone with a pending invite, is refused (409). Archived projects take no invites (409). Enterprise.
// @Tags projects
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body ProjectInviteInputBody true "Invite"
// @Success 201 {object} ProjectInviteBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /projects/{id}/invites [post]
// @Security BearerAuth
func (a *API) createProjectInvite(c *gin.Context) {
	p, full, ok := a.loadProjectFor(c, authz.Write("projects"), authz.ProjectCoordinator)
	if !ok {
		return
	}
	var body ProjectInviteInputBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	// A member's own allocation is a Lead's (DESIGN section 10): a
	// Coordinator invites at the project's default allocation.
	if !full && body.Data.Allocation != nil && !authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, p.ID), authz.ProjectLead) {
		projectRoleLimit(c, "a Project Coordinator invites at the project's default allocation; an allocation of the invitee's own needs a Project Lead or projects write")
		return
	}
	in := projects.InviteInput{UserID: body.Data.UserID, Email: body.Data.Email, Allocation: body.Data.Allocation}
	if d := body.Data.ExpiresInDays; d != nil {
		if *d < 1 || *d > maxInviteDays {
			simpleError(c, http.StatusBadRequest, "Bad Request", "expires_in_days must be between 1 and 90")
			return
		}
		in.ExpiresIn = time.Duration(*d) * 24 * time.Hour
	}
	inv, err := a.service.ProjectsService().Invite(c.Request.Context(), actingUser(c), p.ID, in)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	a.writeInvite(c, http.StatusCreated, inv)
}

// @Summary Resend a pending project invite
// @Description Sends the email and in-app notification again and restarts the expiry (14 days). A closed invite is refused (409). Enterprise.
// @Tags projects
// @Produce json
// @Param id path int true "Invite ID"
// @Success 200 {object} ProjectInviteBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /project-invites/{id}/resend [post]
// @Security BearerAuth
func (a *API) resendProjectInvite(c *gin.Context) {
	inv, ok := a.loadInviteProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	out, err := a.service.ProjectsService().ResendInvite(c.Request.Context(), actingUser(c), inv.ID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	a.writeInvite(c, http.StatusOK, out)
}

// @Summary Revoke a pending project invite
// @Description The invitee no longer sees it. A closed invite is refused (409). Enterprise.
// @Tags projects
// @Param id path int true "Invite ID"
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /project-invites/{id} [delete]
// @Security BearerAuth
func (a *API) revokeProjectInvite(c *gin.Context) {
	inv, ok := a.loadInviteProject(c, authz.Write("projects"))
	if !ok {
		return
	}
	if err := a.service.ProjectsService().RevokeInvite(c.Request.Context(), actingUser(c), inv.ID); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// @Summary My pending project invites
// @Description The caller's open invites with the project, budget code, inviter, assets, allocation and expiry. Enterprise.
// @Tags portal
// @Produce json
// @Success 200 {object} ProjectInboxBody
// @Failure 402 {object} ErrorResponse
// @Router /common/project-invites [get]
// @Security BearerAuth
func (a *API) listMyProjectInvites(c *gin.Context) {
	user, ok := currentUser(c)
	if !ok || user == nil {
		simpleError(c, http.StatusUnauthorized, "Unauthorized", "sign in first")
		return
	}
	svc := a.service.ProjectsService()
	invites, err := svc.MyInvites(c.Request.Context(), user)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	views, err := a.inviteViews(invites)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	// What joining gives, for every invite's project in one read.
	pids := make([]uint, 0, len(views))
	for i := range views {
		pids = append(pids, views[i].ProjectID)
	}
	assets, err := projects.ReadAssets(a.service.DB.WithContext(c.Request.Context()), pids)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	out := make([]ProjectInboxInvite, 0, len(views))
	for _, v := range views {
		// The portal shows the inviter, not the invitee's own account.
		v.UserName, v.UserEmail = "", ""
		in := ProjectInboxInvite{ProjectInviteView: v, Assets: assets[v.ProjectID]}
		if in.Assets == nil {
			in.Assets = []projects.Asset{}
		}
		out = append(out, in)
	}
	c.JSON(http.StatusOK, ProjectInboxBody{Data: out})
}

// @Summary Decline one of my project invites
// @Description Closes the invite; the project's Leads and Coordinators are notified. A closed invite is refused (409). Enterprise.
// @Tags portal
// @Param id path int true "Invite ID"
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/project-invites/{id}/decline [post]
// @Security BearerAuth
func (a *API) declineMyProjectInvite(c *gin.Context) {
	user, ok := currentUser(c)
	if !ok || user == nil {
		simpleError(c, http.StatusUnauthorized, "Unauthorized", "sign in first")
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	if err := a.service.ProjectsService().DeclineInvite(c.Request.Context(), user, id); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
