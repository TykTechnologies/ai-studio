package api

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/services/tokenauth"
	"github.com/gin-gonic/gin"
)

// Registering, suspending and resuming agents in the portal (znqr.70,
// TAS-132): a portal user registers an agent of their own, or one in a
// project they lead, and its owner or its project's Lead suspends and
// resumes it. A registered agent serves nothing until an administrator
// approves it (services.RegisterPortalAgent).

// PortalAgentKey is an agent's generated key, returned once, when it is
// registered, and never again.
type PortalAgentKey struct {
	KeyID  string `json:"key_id"`
	Secret string `json:"secret"`
}

// PortalAgentRegisteredBody is the body of POST /common/agent-identities.
type PortalAgentRegisteredBody struct {
	Data PortalAgent `json:"data"`
	// Key is the generated key of an agent registered with one: shown
	// once, here; nothing returns it again.
	Key *PortalAgentKey `json:"key,omitempty"`
	// AwaitingApproval: the agent serves nothing until an administrator
	// approves it.
	AwaitingApproval bool `json:"awaiting_approval"`
	SpendTracked     bool `json:"spend_tracked"`
}

// @Summary Register an agent
// @Description Registers an agent the caller owns (no project_id) or, in Enterprise, an agent member of a project the caller leads (project_id; a Project Lead in force, else 403). Its identity is a generated key (identity.kind key: the key is in this response once and never returned again) or, in Enterprise, an identity provider client (idp_client: issuer_id, tenant_id, client_id) or a workload's SPIFFE ID (spiffe: spiffe_id); 409 when the client or SPIFFE ID is bound to any App. min_assurance needs Enterprise token authentication (402), and is 409, listing them in edges, while a connected Microgateway cannot enforce it. The agent serves nothing until an administrator approves it: the key of a standalone agent registered with one is switched on, every other agent is approved in the token approvals. A standalone agent has no LLMs, tools or datasources until an administrator grants them; a project's agent has the project's.
// @Tags portal
// @Accept json
// @Produce json
// @Param body body services.PortalAgentRegistration true "Agent"
// @Success 201 {object} PortalAgentRegisteredBody
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/agent-identities [post]
// @Security BearerAuth
func (a *API) registerMyAgent(c *gin.Context) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	var in services.PortalAgentRegistration
	if err := c.ShouldBindJSON(&in); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	// Only a project's Lead (in force) adds its agents here. A project the
	// caller holds no role on is refused the same way, whether it exists or
	// not.
	if in.ProjectID != nil && *in.ProjectID != 0 && !portalAgentLeads(c, *in.ProjectID) {
		simpleError(c, http.StatusForbidden, "Forbidden", "you can register an agent only in a project you lead")
		return
	}
	// As on every other write of an agent's minimum assurance. An agent
	// registered here has no namespace: every edge gets it.
	if !a.checkAgentMinAssuranceWrite(c, &in.MinAssurance, nil, "") {
		return
	}
	vis, err := a.portalAgentProjects(c, user)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your projects failed")
		return
	}
	reg, err := a.service.RegisterPortalAgent(c.Request.Context(), user, in, a.portalAgentIssuer())
	if err != nil {
		writePortalAgentError(c, err)
		return
	}
	// The agent exists now, and its key is only in this response: a failed
	// read leaves out the details, never the key.
	v, spendTracked, err := a.portalAgentDetail(c, user, *reg.App, vis)
	if err != nil {
		logger.Error(fmt.Sprintf("App %d: the agent was registered, but reading its details failed: %v", reg.App.ID, err))
		v = portalAgentBasics(user, reg.App)
		v.CanManage, v.AwaitingApproval = true, reg.AwaitingApproval
	}
	body := PortalAgentRegisteredBody{Data: v, AwaitingApproval: reg.AwaitingApproval, SpendTracked: spendTracked}
	if reg.Key != nil {
		body.Key = &PortalAgentKey{KeyID: reg.Key.KeyID, Secret: reg.Key.Secret}
	}
	c.Header("Cache-Control", "no-store") // the key
	c.JSON(http.StatusCreated, body)
}

// portalAgentIssuer reads an IdP client's issuer through the token auth
// service (nil in the Community Edition, where none can be read).
func (a *API) portalAgentIssuer() services.IssuerLookup {
	if a.tokenAuth == nil {
		return nil
	}
	return func(id uint) (*models.TokenIssuer, error) {
		iss, err := a.tokenAuth.GetIssuer(id)
		if errors.Is(err, tokenauth.ErrNotFound) {
			return nil, nil
		}
		return iss, err
	}
}

// writePortalAgentError answers a registration or status change failure.
func writePortalAgentError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, services.ErrPortalAgentInvalid):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, models.ErrBindingTaken):
		// Which App holds it is not said.
		simpleError(c, http.StatusConflict, "Conflict", "this identity is already bound to an App")
	case writeAgentError(c, err):
	case writeProjectErrorIfKnown(c, err):
	default:
		if he, ok := asHelperError(err); ok {
			helpers.SendErrorResponse(c, he)
			return
		}
		detail := "the request could not be completed"
		var se *services.AgentStatusError
		if errors.As(err, &se) {
			detail = se.Outcome
		}
		logger.Errorf("portal: %s %s: %v", c.Request.Method, c.FullPath(), err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", detail)
	}
}

// portalAgentDetail is an agent as GET /common/agent-identities/{id}
// shows it, with its bindings and what it can reach, and whether spend is
// tracked.
func (a *API) portalAgentDetail(c *gin.Context, user *models.User, app models.App, vis projects.AgentProjects) (PortalAgent, bool, error) {
	views, spendTracked, err := a.portalAgentViews(c, user, []models.App{app}, vis)
	if err != nil {
		return PortalAgent{}, false, err
	}
	bs, err := models.ListAppBindings(a.service.DB, app.ID)
	if err != nil {
		return PortalAgent{}, false, err
	}
	v := views[0]
	v.Bindings = make([]AppBindingOutput, 0, len(bs))
	for _, b := range bs {
		v.Bindings = append(v.Bindings, bindingOutput(b))
	}
	v.Bindings = withAppKey(v.Bindings, &app, v.KeyActive)
	v.SuspendIn = services.AgentSuspendInUnknown
	if access, err := services.AgentAccessOf(a.service.DB.WithContext(c.Request.Context()), app.ID); err != nil {
		logger.Errorf("portal: reading what agent App %d can reach: %v", app.ID, err)
	} else {
		v.Access, v.SuspendIn = access, access.SuspendIn
	}
	return v, spendTracked, nil
}

// withAppKey adds the App's own key to its bindings, first and by its
// credential id only: it identifies the App without a stored binding. A
// stored key binding for it is that entry already. keyOn is its switch; a
// key that is off names no approval, since one never approved reads the same
// as one switched off later.
func withAppKey(out []AppBindingOutput, app *models.App, keyOn bool) []AppBindingOutput {
	if app.CredentialID == 0 {
		return out
	}
	value := strconv.FormatUint(uint64(app.CredentialID), 10)
	i := slices.IndexFunc(out, func(b AppBindingOutput) bool { return b.Kind == models.AppBindingKey && b.Value == value })
	if i < 0 {
		i = 0
		key := AppBindingOutput{Kind: models.AppBindingKey, Value: value, AssuranceLevels: assuranceLevels(models.AppBindingKey)}
		if keyOn {
			key.ApprovalStatus = models.TokenBindingApproved
		}
		out = append([]AppBindingOutput{key}, out...)
	}
	out[i].SwitchedOff = !keyOn
	return out
}

// PortalAgentIssuer is an identity provider an agent can be registered
// with: its id and name only.
type PortalAgentIssuer struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// PortalAgentIssuersBody is the body of GET /common/agent-identity-issuers.
type PortalAgentIssuersBody struct {
	Data []PortalAgentIssuer `json:"data"`
}

// @Summary Identity providers for registering an agent
// @Description The enabled token issuers an agent can be registered with (identity.kind idp_client): id and name only. Empty in Community Edition.
// @Tags portal
// @Produce json
// @Success 200 {object} PortalAgentIssuersBody
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/agent-identity-issuers [get]
// @Security BearerAuth
func (a *API) listMyAgentIssuers(c *gin.Context) {
	if _, ok := portalUser(c); !ok {
		return
	}
	out := []PortalAgentIssuer{}
	// The register route's own conditions: the bindings' edition, and the
	// token auth service it reads the issuer through.
	if services.EnterpriseBindingsAvailable() && a.tokenAuth != nil {
		issuers, err := a.tokenAuth.ListIssuers()
		if err != nil {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the identity providers failed")
			return
		}
		for _, iss := range issuers {
			if iss.Enabled {
				out = append(out, PortalAgentIssuer{ID: iss.ID, Name: iss.Name})
			}
		}
		slices.SortFunc(out, func(x, y PortalAgentIssuer) int {
			return cmp.Or(strings.Compare(x.Name, y.Name), cmp.Compare(x.ID, y.ID))
		})
	}
	c.JSON(http.StatusOK, PortalAgentIssuersBody{Data: out})
}

// PortalAgentProject is a project the caller can register an agent in.
type PortalAgentProject struct {
	ID   uint   `json:"id"`
	Name string `json:"name"`
}

// PortalAgentProjectsBody is the body of GET /common/agent-identity-projects.
type PortalAgentProjectsBody struct {
	Data []PortalAgentProject `json:"data"`
}

// @Summary Projects I can register an agent in
// @Description The active projects where the caller is a Project Lead in force, the same rule POST /common/agent-identities applies (a Lead by role without a membership row included): id and name only. Empty without projects (Community Edition).
// @Tags portal
// @Produce json
// @Success 200 {object} PortalAgentProjectsBody
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/agent-identity-projects [get]
// @Security BearerAuth
func (a *API) listMyAgentProjects(c *gin.Context) {
	if _, ok := portalUser(c); !ok {
		return
	}
	ids, err := authz.ProjectRoleIDs(c)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your projects failed")
		return
	}
	led := make([]uint, 0, len(ids))
	for _, id := range ids {
		// The register route's own check.
		if portalAgentLeads(c, id) {
			led = append(led, id)
		}
	}
	out := []PortalAgentProject{}
	if len(led) > 0 {
		if err := a.service.DB.WithContext(c.Request.Context()).Model(&models.Project{}).Select("id", "name").
			Where("id IN ? AND status = ?", led, models.ProjectStatusActive).Order("name, id").Scan(&out).Error; err != nil {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your projects failed")
			return
		}
	}
	c.JSON(http.StatusOK, PortalAgentProjectsBody{Data: out})
}

// portalAgentLeads reports whether the caller may register an agent in the
// project: a Project Lead in force (the request's project roles).
func portalAgentLeads(c *gin.Context, projectID uint) bool {
	return authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, projectID), authz.ProjectLead)
}

// @Summary Suspend one of my agents
// @Description Suspends an agent the caller owns, or one in a project the caller leads: its status becomes suspended and its key stops working. An agent member is suspended through its membership. warnings names the agent's Tyk keys that Tyk has not confirmed to be off. 403 for an agent the caller only sees; 404 for one they do not; 409 for a revoked agent (a project's too), and for an agent member awaiting approval.
// @Tags portal
// @Produce json
// @Param id path int true "Agent App ID"
// @Success 200 {object} PortalAgentBody
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/agent-identities/{id}/suspend [post]
// @Security BearerAuth
func (a *API) suspendMyAgent(c *gin.Context) {
	a.setMyAgentStatus(c, models.AgentStatusSuspended)
}

// @Summary Resume one of my agents
// @Description Reactivates a suspended agent the caller owns, or one in a project the caller leads; a key an administrator switched off, or one never approved, stays off. 403 for an agent the caller only sees; 404 for one they do not; 409 for an agent an administrator suspended (suspended_by_admin: only an administrator resumes it), a revoked one, and an agent member awaiting approval.
// @Tags portal
// @Produce json
// @Param id path int true "Agent App ID"
// @Success 200 {object} PortalAgentBody
// @Failure 401 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/agent-identities/{id}/resume [post]
// @Security BearerAuth
func (a *API) resumeMyAgent(c *gin.Context) {
	a.setMyAgentStatus(c, models.AgentStatusActive)
}

// setMyAgentStatus suspends or resumes an agent the caller manages: its
// owner, or a Lead of a project it is in (as can_manage says). An agent
// member's status follows its membership, so it is changed there.
func (a *API) setMyAgentStatus(c *gin.Context, status string) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	id, ok := parseUintParam(c, "id")
	if !ok {
		return
	}
	vis, err := a.portalAgentProjects(c, user)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your projects failed")
		return
	}
	db := a.service.DB.WithContext(c.Request.Context())
	apps, _, err := models.PortalAgentApps(db, user.ID, vis.IDs, models.PortalAgentFilter{ID: id}, 0, 1)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent failed")
		return
	}
	if len(apps) == 0 {
		simpleError(c, http.StatusNotFound, "Not Found", "No such agent is visible to you")
		return
	}
	app := apps[0]
	memberOf, err := models.AgentMemberProjects(db, []uint{app.ID})
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent's projects failed")
		return
	}
	visible := make(map[uint]bool, len(vis.IDs))
	for _, pid := range vis.IDs {
		visible[pid] = true
	}
	if !portalAgentManagedBy(c, user, &app, memberOf[app.ID], visible) {
		detail := "only the agent's owner or a Lead of its project can suspend or resume it"
		if app.ManagedByProject {
			detail = "only a Lead of the agent's project can suspend or resume it"
		}
		simpleError(c, http.StatusForbidden, "Forbidden", detail)
		return
	}
	if app.AgentStatus == models.AgentStatusRevoked {
		// For a project's agent too, which has no membership left to change.
		writePortalAgentError(c, models.ErrAgentRevoked)
		return
	}
	if app.ManagedByProject {
		// An agent member: its project's Lead changes its membership. Its
		// user (who registered it) does not own it; the project does.
		// One awaiting approval moves only through approve and reject. The
		// Enterprise service refuses it too; a service without pending
		// agents has none, and any other failure to find it refuses.
		pm, err := projects.PendingAgentMembersOf(a.service.ProjectsService())
		if err != nil && !errors.Is(err, projects.ErrEnterpriseFeature) {
			logger.Errorf("portal: reading the approval of agent App %d: %v", app.ID, err)
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent's approval failed")
			return
		}
		if err == nil {
			pending, err := pm.PendingAgentApp(c.Request.Context(), app.ID)
			if err != nil {
				logger.Errorf("portal: reading the approval of agent App %d: %v", app.ID, err)
				simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent's approval failed")
				return
			}
			if pending {
				simpleError(c, http.StatusConflict, "Conflict", "the agent awaits an administrator's approval")
				return
			}
		}
		am, err := projects.AgentMembersOf(a.service.ProjectsService())
		if err != nil {
			writeProjectError(c, err)
			return
		}
		ms := models.ProjectMemberSuspended
		if status == models.AgentStatusActive {
			ms = models.ProjectMemberActive
		}
		if _, err := am.UpdateAgentMember(audit.WithActingUser(c.Request.Context(), user.ID), user, *app.ProjectID, app.ID, projects.MemberUpdate{Status: &ms}); err != nil {
			writePortalAgentError(c, err)
			return
		}
	} else {
		if _, err := a.service.SetOwnAgentStatus(app.ID, status, user.ID); err != nil {
			writePortalAgentError(c, err)
			return
		}
	}
	stored, err := a.service.GetAppByID(app.ID)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent failed")
		return
	}
	v, spendTracked, err := a.portalAgentDetail(c, user, *stored, vis)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent failed")
		return
	}
	out := PortalAgentBody{Data: v, SpendTracked: spendTracked}
	if status != models.AgentStatusActive {
		out.Warnings = a.service.MCPKeyWarnings(c.Request.Context(), app.ID, false)
	}
	c.JSON(http.StatusOK, out)
}
