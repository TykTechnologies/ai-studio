package api

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// The portal's My agents pages (znqr.69, TAS-132): the agents a portal user
// can see, which are the agent Apps they own and the agents in their
// projects (owned by the project, or one of its agent members), read-only
// unless they own it or lead its project. Another user's agent that is only
// charged to a project the caller shares is not in it and is never shown;
// and no binding carries a secret (a binding is an identifier).

// PortalAgent is one agent as the portal shows it.
type PortalAgent struct {
	ID           uint   `json:"id"`
	Name         string `json:"name"`
	Description  string `json:"description"`
	AgentType    string `json:"agent_type"`
	AgentStatus  string `json:"agent_status"`
	MinAssurance string `json:"min_assurance"`
	// AppActive is whether the agent's App is switched on (App.IsActive): the
	// gateways refuse every call of an agent whose App is off, whatever
	// identifies it.
	AppActive bool `json:"app_active"`
	// KeyActive is whether the agent's own key is switched on
	// (Credential.Active); false without a key. While it is off the gateways
	// refuse every call of the agent, by its other identities too. Both
	// switches are apart from its status.
	KeyActive bool `json:"key_active"`
	// AwaitingApproval: the agent serves nothing until an administrator
	// approves it (models.AgentsAwaitingApproval).
	AwaitingApproval bool `json:"awaiting_approval"`
	// SuspendedByAdmin: an administrator suspended the agent, so only an
	// administrator resumes it.
	SuspendedByAdmin bool `json:"suspended_by_admin"`
	// OwnerType is user or project (ProjectID owns it). Mine is whether the
	// caller owns it; a user-owned agent that is not theirs is another
	// user's agent member of one of their projects, whose owner is not named.
	OwnerType string `json:"owner_type"`
	Mine      bool   `json:"mine"`
	// ProjectID is the project the agent's spend is charged to: on another
	// user's agent, only when it is one of the caller's projects.
	ProjectID   *uint  `json:"project_id"`
	ProjectName string `json:"project_name,omitempty"`
	// CanManage: the caller owns the agent or leads its project; anyone
	// else sees it read-only.
	CanManage bool      `json:"can_manage"`
	CreatedAt time.Time `json:"created_at"`
	// LastSeenAt is the agent's latest recorded LLM call (through AI
	// Studio's own gateway or a Microgateway) or MCP call through a Tyk
	// Gateway in the last 90 days, as the admin Agents list shows it (nil:
	// none). Calls to AI Studio's tools and data sources do not count.
	LastSeenAt *time.Time `json:"last_seen_at"`
	// Usage is spend this period against the agent's allocation (its
	// budget) and 30-day LLM requests, from its analytics records.
	Usage *AppUsageSummary `json:"usage"`
	// Bindings are the identities that resolve to the agent (detail only).
	// The agent's own key is one, switched off or not; it has id 0 unless a
	// key binding is stored for it.
	Bindings []AppBindingOutput `json:"bindings,omitempty"`
	// Access is what the agent can reach through the gateways (detail
	// only; nil when it could not be read).
	Access *services.AgentAccess `json:"access,omitempty"`
	// SuspendIn says where the agent is suspended (detail only): studio, or
	// idp when all it reaches is MCP servers whose access an identity
	// provider alone governs, so that suspending it in AI Studio would stop
	// nothing. It is unknown when what it reaches could not be read.
	SuspendIn string `json:"suspend_in,omitempty"`
}

// PortalAgentsMeta pages GET /common/agent-identities.
type PortalAgentsMeta struct {
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"page_size"`
}

// PortalAgentsBody is the body of GET /common/agent-identities.
type PortalAgentsBody struct {
	Data []PortalAgent    `json:"data"`
	Meta PortalAgentsMeta `json:"meta"`
	// SpendTracked is false in Community Edition, where spending is not
	// recorded and current_spend is always zero.
	SpendTracked bool `json:"spend_tracked"`
}

// PortalAgentBody is the body of GET /common/agent-identities/{id}.
type PortalAgentBody struct {
	Data         PortalAgent `json:"data"`
	SpendTracked bool        `json:"spend_tracked"`
	// Warnings, after a suspend, name the agent's Tyk keys that Tyk has not
	// confirmed to be off.
	Warnings []string `json:"warnings,omitempty"`
}

const (
	portalAgentsDefaultPageSize = 50
	portalAgentsMaxPageSize     = 100
)

// portalAgentProjects is the projects whose agents the caller sees
// (projects.VisibleAgentProjects, with the request's project roles).
func (a *API) portalAgentProjects(c *gin.Context, user *models.User) (projects.AgentProjects, error) {
	roleIDs, err := authz.ProjectRoleIDs(c)
	if err != nil {
		return projects.AgentProjects{}, err
	}
	return projects.VisibleAgentProjects(c.Request.Context(), a.service.ProjectsService(), user, roleIDs)
}

// portalAgentFilter reads the list filters: scope (own, project), project_id,
// status and agent_type.
func portalAgentFilter(c *gin.Context) (models.PortalAgentFilter, bool) {
	var f models.PortalAgentFilter
	switch f.Scope = models.PortalAgentScope(c.Query("scope")); f.Scope {
	case "", models.PortalAgentsOwn, models.PortalAgentsInProjects:
	default:
		simpleError(c, http.StatusBadRequest, "Bad Request", "scope must be own or project")
		return f, false
	}
	if v := c.Query("project_id"); v != "" {
		id, err := strconv.ParseUint(v, 10, 32)
		if err != nil || id == 0 {
			simpleError(c, http.StatusBadRequest, "Bad Request", "project_id must be a project id")
			return f, false
		}
		f.ProjectID = uint(id)
	}
	if f.Status = c.Query("status"); f.Status != "" {
		if err := models.ValidateShownAgentStatus(f.Status); err != nil {
			simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
			return f, false
		}
	}
	f.AgentType = strings.TrimSpace(c.Query("agent_type"))
	if len(f.AgentType) > 64 {
		simpleError(c, http.StatusBadRequest, "Bad Request", "agent_type is at most 64 bytes")
		return f, false
	}
	return f, true
}

// portalPage reads page (from 1) and page_size.
func portalPage(c *gin.Context) (page, size int, ok bool) {
	page, size = 1, portalAgentsDefaultPageSize
	if v := c.Query("page"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			simpleError(c, http.StatusBadRequest, "Bad Request", "page must be 1 or more")
			return 0, 0, false
		}
		page = n
	}
	if v := c.Query("page_size"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > portalAgentsMaxPageSize {
			simpleError(c, http.StatusBadRequest, "Bad Request", "page_size must be between 1 and 100")
			return 0, 0, false
		}
		size = n
	}
	return page, size, true
}

// portalAgentViews turns apps into what the portal shows, with their usage
// and last seen (grouped queries for the whole page) and the names of their
// projects.
func (a *API) portalAgentViews(c *gin.Context, user *models.User, apps []models.App, vis projects.AgentProjects) ([]PortalAgent, bool, error) {
	db := a.service.DB.WithContext(c.Request.Context())
	visible := make(map[uint]bool, len(vis.IDs))
	for _, id := range vis.IDs {
		visible[id] = true
	}
	names := make(map[uint]string, len(vis.Names))
	for id, n := range vis.Names {
		names[id] = n
	}
	now := time.Now()
	usage, spendTracked, err := a.appUsageSummaries(apps, now)
	if err != nil {
		return nil, false, err
	}
	ids := make([]uint, 0, len(apps))
	for _, app := range apps {
		ids = append(ids, app.ID)
	}
	// Last seen as the admin Agents list counts it, in the same window.
	lastSeen, err := analytics.GetAppsLastSeen(db, ids, lastSeenSince(now))
	if err != nil {
		return nil, false, err
	}
	memberOf, err := models.AgentMemberProjects(db, ids)
	if err != nil {
		return nil, false, err
	}
	awaiting, err := models.AgentsAwaitingApproval(db, apps)
	if err != nil {
		return nil, false, err
	}
	keyOn, err := activeAppKeys(db, apps)
	if err != nil {
		return nil, false, err
	}
	// A project the caller's own agent is charged to may be one they are
	// not in; its name is still theirs to see. Another user's agent names
	// only the caller's own projects (projectIDs): any other project's id
	// and name are left out.
	var missing []uint
	for _, app := range apps {
		if app.ProjectID != nil && (app.OwnedBy(user.ID) || visible[*app.ProjectID]) {
			if _, ok := names[*app.ProjectID]; !ok {
				missing = append(missing, *app.ProjectID)
			}
		}
	}
	if len(missing) > 0 {
		found, err := models.ProjectNames(db, missing)
		if err != nil {
			return nil, false, err
		}
		for id, n := range found {
			names[id] = n
		}
	}
	out := make([]PortalAgent, 0, len(apps))
	for i := range apps {
		app := &apps[i]
		v := portalAgentBasics(user, app)
		v.AwaitingApproval = awaiting[app.ID]
		v.KeyActive = keyOn[app.CredentialID]
		if app.ProjectID != nil && (app.OwnedBy(user.ID) || visible[*app.ProjectID]) {
			v.ProjectID = app.ProjectID
			v.ProjectName = names[*app.ProjectID]
		}
		v.CanManage = portalAgentManagedBy(c, user, app, memberOf[app.ID], visible)
		if t, ok := lastSeen[app.ID]; ok {
			t := t
			v.LastSeenAt = &t
		}
		if u, ok := usage[uintID(app.ID)]; ok {
			u := u
			v.Usage = &u
		}
		out = append(out, v)
	}
	return out, spendTracked, nil
}

// portalAgentBasics is what the App's own row says of an agent.
func portalAgentBasics(user *models.User, app *models.App) PortalAgent {
	return PortalAgent{
		ID:               app.ID,
		Name:             app.Name,
		Description:      app.Description,
		AgentType:        app.AgentType,
		AgentStatus:      app.AgentStatus,
		MinAssurance:     app.MinAssurance,
		AppActive:        app.IsActive,
		SuspendedByAdmin: services.AgentUnderAdminHold(app),
		OwnerType:        app.OwnerType,
		CreatedAt:        app.CreatedAt,
		Mine:             app.OwnedBy(user.ID),
	}
}

// activeAppKeys is the set of credential ids among the Apps' own that are
// switched on.
func activeAppKeys(db *gorm.DB, apps []models.App) (map[uint]bool, error) {
	ids := make([]uint, 0, len(apps))
	for _, app := range apps {
		if app.CredentialID != 0 {
			ids = append(ids, app.CredentialID)
		}
	}
	on := map[uint]bool{}
	if len(ids) == 0 {
		return on, nil
	}
	var active []uint
	if err := db.Model(&models.Credential{}).Where("id IN ? AND active = ?", ids, true).Pluck("id", &active).Error; err != nil {
		return nil, err
	}
	for _, id := range active {
		on[id] = true
	}
	return on, nil
}

// portalAgentManagedBy decides who manages an agent, for can_manage and for
// suspend and resume alike. A project's agent member (ManagedByProject):
// the Leads of that project. Any other agent: its owner, and the Leads of
// the project that owns it and of those it is an agent member of
// (memberOf). A Lead counts while their membership is active (visible).
func portalAgentManagedBy(c *gin.Context, user *models.User, app *models.App, memberOf []uint, visible map[uint]bool) bool {
	leads := func(pid uint) bool {
		return visible[pid] && authz.ProjectRoleSatisfies(authz.ProjectRoleOf(c, pid), authz.ProjectLead)
	}
	if app.ManagedByProject {
		return app.ProjectID != nil && leads(*app.ProjectID)
	}
	return app.OwnedBy(user.ID) || slices.ContainsFunc(memberOf, leads) ||
		(app.OwnerType == models.AppOwnerProject && app.ProjectID != nil && leads(*app.ProjectID))
}

// @Summary My agents
// @Description The agents the caller can see: the agent Apps they own, and the agents in the projects they are an active member of or hold a role on (owned by the project, or one of its agent members). Never another user's agent that is only charged to a shared project. Filters: scope (own, project), project_id, status (active, suspended, revoked, or awaiting_approval for an agent that waits for an administrator, which none of the others lists) and agent_type. Each agent carries its spend this period against its allocation and 30-day requests, and last_seen_at, its latest LLM call (through AI Studio's own gateway or a Microgateway) or MCP call through a Tyk Gateway in the last 90 days (calls to AI Studio's tools and data sources do not count); can_manage is true for its owner and its project's Leads. Newest first, paged by page and page_size (at most 100).
// @Tags portal
// @Produce json
// @Param scope query string false "own or project"
// @Param project_id query int false "Project ID"
// @Param status query string false "active, suspended, revoked or awaiting_approval"
// @Param agent_type query string false "Agent type"
// @Param page query int false "Page, from 1"
// @Param page_size query int false "Page size, 1 to 100 (default 50)"
// @Success 200 {object} PortalAgentsBody
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/agent-identities [get]
// @Security BearerAuth
func (a *API) listMyAgents(c *gin.Context) {
	user, ok := portalUser(c)
	if !ok {
		return
	}
	f, ok := portalAgentFilter(c)
	if !ok {
		return
	}
	page, size, ok := portalPage(c)
	if !ok {
		return
	}
	vis, err := a.portalAgentProjects(c, user)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your projects failed")
		return
	}
	apps, total, err := models.PortalAgentApps(a.service.DB.WithContext(c.Request.Context()), user.ID, vis.IDs, f, (page-1)*size, size)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your agents failed")
		return
	}
	views, spendTracked, err := a.portalAgentViews(c, user, apps, vis)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading your agents' usage failed")
		return
	}
	c.JSON(http.StatusOK, PortalAgentsBody{
		Data:         views,
		Meta:         PortalAgentsMeta{Total: total, Page: page, PageSize: size},
		SpendTracked: spendTracked,
	})
}

// @Summary One of my agents
// @Description An agent the caller can see (as GET /common/agent-identities lists them) with its identity bindings (identifiers only, never a secret) and what it can reach: the models, tools, datasources and MCP servers the gateways serve to its App, each MCP server with who governs access to it. suspend_in is idp when an identity provider alone governs everything it reaches, so suspending it in AI Studio would stop nothing, and unknown when what it reaches could not be read (access is then left out). last_seen_at counts the same calls as in the list. Any other App answers 404.
// @Tags portal
// @Produce json
// @Param id path int true "Agent App ID"
// @Success 200 {object} PortalAgentBody
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /common/agent-identities/{id} [get]
// @Security BearerAuth
func (a *API) getMyAgent(c *gin.Context) {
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
	// The list's own query decides what the caller sees.
	apps, _, err := models.PortalAgentApps(a.service.DB.WithContext(c.Request.Context()), user.ID, vis.IDs, models.PortalAgentFilter{ID: id}, 0, 1)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent failed")
		return
	}
	if len(apps) == 0 {
		simpleError(c, http.StatusNotFound, "Not Found", "No such agent is visible to you")
		return
	}
	v, spendTracked, err := a.portalAgentDetail(c, user, apps[0], vis)
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the agent failed")
		return
	}
	c.JSON(http.StatusOK, PortalAgentBody{Data: v, SpendTracked: spendTracked})
}
