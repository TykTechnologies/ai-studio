package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/gin-gonic/gin"
)

// SessionCap is what one coding session may spend (Enterprise).
type SessionCap struct {
	// Amount is above 0. Like a budget, it has no currency.
	Amount float64 `json:"amount"`
	// AutonomyClass is empty for every session, or autonomous for those that the
	// agent says run without a person. The lower cap applies.
	AutonomyClass string `json:"autonomy_class,omitempty" enums:"autonomous"`
}

// SessionCapsBody is every cap of a project or agent type: at most one for every
// session, and one for autonomous ones.
type SessionCapsBody struct {
	Caps []SessionCap `json:"caps" binding:"required"`
}

// SessionCapsView is every cap of a project or agent type, and whether they are
// enforced.
type SessionCapsView struct {
	Caps []SessionCap `json:"caps"`
	// SomeEdgesWithoutSessionCaps says that a connected Microgateway does not
	// enforce caps, or not the one for autonomous sessions if there is one,
	// because it predates them or is a Community Edition build; null when it
	// could not be checked.
	SomeEdgesWithoutSessionCaps *bool `json:"some_edges_without_session_caps" extensions:"x-nullable"`
	// EdgesWithoutSessionCaps lists those Microgateways, only for callers who
	// may list Microgateways (edges:read, as GET /edges).
	EdgesWithoutSessionCaps []services.OlderProjectEdge `json:"edges_without_session_caps,omitempty"`
}

// SessionCapsResponse is the answer of the session cap routes.
type SessionCapsResponse struct {
	Data SessionCapsView `json:"data"`
}

// projectSessionCapsRole is the least project role that reads a project's caps
// without projects read.
const projectSessionCapsRole = authz.ProjectCoordinator

func (a *API) registerSessionCapRoutes(v1 *permRouter) {
	ws := v1.InWorkspace()
	ws.ProjectRole(projectSessionCapsRole).GET("/projects/:id/session-caps", authz.Read("projects"), a.getProjectSessionCaps)
	ws.PUT("/projects/:id/session-caps", authz.Write("projects"), a.setProjectSessionCaps)
	v1.GET("/agent-types/:id/session-caps", authz.Read("agent-types"), a.getAgentTypeSessionCaps)
	v1.PUT("/agent-types/:id/session-caps", authz.Write("agent-types"), a.setAgentTypeSessionCaps)
}

// sessionCapsLicensed answers 402 in the Community Edition.
func sessionCapsLicensed(c *gin.Context) bool {
	if budget.IsEnterpriseAvailable() {
		return true
	}
	helpers.SendErrorResponse(c, helpers.NewPaymentRequiredError("Session spend caps are an Enterprise feature"))
	return false
}

func sessionCapsError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, models.ErrSessionCap):
		simpleError(c, http.StatusBadRequest, "Bad Request", err.Error())
	case errors.Is(err, services.ErrSessionCapTarget):
		simpleError(c, http.StatusNotFound, "Not Found", err.Error())
	default:
		logger.Errorf("session caps: %s: %v", c.FullPath(), err)
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the session caps")
	}
}

func (a *API) writeSessionCaps(c *gin.Context, caps []models.SessionCap) {
	out := SessionCapsView{Caps: make([]SessionCap, len(caps))}
	edgesWithout := a.service.EdgeService.EdgesWithoutSessionCaps
	for i, r := range caps {
		out.Caps[i] = SessionCap{Amount: r.Amount, AutonomyClass: string(r.AutonomyClass)}
		if r.AutonomyClass != "" {
			edgesWithout = a.service.EdgeService.EdgesWithoutSessionClassCaps
		}
	}
	edges, err := edgesWithout(c.Request.Context())
	if err != nil {
		logger.Errorf("session caps: listing Microgateways: %v", err)
	} else {
		some := len(edges) > 0
		out.SomeEdgesWithoutSessionCaps = &some
		if a.holds(c, authz.Read("edges")) {
			out.EdgesWithoutSessionCaps = edges
		}
	}
	c.JSON(http.StatusOK, SessionCapsResponse{Data: out})
}

func (a *API) showSessionCaps(c *gin.Context, scope, id string) {
	caps, err := a.service.SessionCaps(c.Request.Context(), scope, id)
	if err != nil {
		sessionCapsError(c, err)
		return
	}
	a.writeSessionCaps(c, caps)
}

func (a *API) replaceSessionCaps(c *gin.Context, scope, id string) {
	var in SessionCapsBody
	d := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10))
	d.DisallowUnknownFields() // a setting that is not known here must not seem to be saved
	if err := d.Decode(&in); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	if in.Caps == nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "caps is required; an empty list removes them all")
		return
	}
	caps := make([]models.SessionCap, len(in.Caps))
	for i, r := range in.Caps {
		caps[i] = models.SessionCap{Amount: r.Amount, AutonomyClass: models.Autonomy(r.AutonomyClass)}
	}
	before, after, err := a.service.SetSessionCaps(c.Request.Context(), scope, id, caps)
	if err != nil {
		sessionCapsError(c, err)
		return
	}
	audit.ReportChange(c, audit.Change{ID: id, Old: models.NewSessionCapSet(before), New: models.NewSessionCapSet(after)})
	a.writeSessionCaps(c, after)
}

// @Summary Get a project's session spend caps
// @Description What one coding session in the project may spend, as protection against runaway sessions. Projects read, or a Lead or Coordinator role on the project. Enterprise.
// @Tags session-caps
// @Produce json
// @Param id path int true "Project ID"
// @Success 200 {object} SessionCapsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/session-caps [get]
// @Security BearerAuth
func (a *API) getProjectSessionCaps(c *gin.Context) {
	if !sessionCapsLicensed(c) {
		return
	}
	if p, _, ok := a.loadProjectFor(c, authz.Read("projects"), projectSessionCapsRole); ok {
		a.showSessionCaps(c, models.SessionCapProject, strconv.FormatUint(uint64(p.ID), 10))
	}
}

// @Summary Set a project's session spend caps
// @Description Replaces every cap of the project; an empty list removes them. A session is what the coding agent names one, within its App and its verified user. Hub-managed Enterprise Microgateways refuse its next request once it has spent the cap; Studio's embedded gateway does not enforce caps. A request without a session or a verified user is not capped. If the project and the agent type have a cap, the lower one applies. A cap with the autonomy_class autonomous counts for sessions that the agent says run without a person, such as claude -p and codex exec, beside the one for every session: the lower one applies. The agent says so itself, so a hard limit for CI needs an App or agent identity of its own, with a budget. A cap is no budget: a client that starts another session gets a new count. Needs projects write. Enterprise.
// @Tags session-caps
// @Accept json
// @Produce json
// @Param id path int true "Project ID"
// @Param body body SessionCapsBody true "Caps"
// @Success 200 {object} SessionCapsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /projects/{id}/session-caps [put]
// @Security BearerAuth
func (a *API) setProjectSessionCaps(c *gin.Context) {
	if !sessionCapsLicensed(c) {
		return
	}
	if p, ok := a.loadVisibleProject(c, authz.Write("projects")); ok {
		a.replaceSessionCaps(c, models.SessionCapProject, strconv.FormatUint(uint64(p.ID), 10))
	}
}

// @Summary Get an agent type's session spend caps
// @Description What one session of the agent type may spend, in any project or none. Enterprise.
// @Tags session-caps
// @Produce json
// @Param id path string true "Agent type ID"
// @Success 200 {object} SessionCapsResponse
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /agent-types/{id}/session-caps [get]
// @Security BearerAuth
func (a *API) getAgentTypeSessionCaps(c *gin.Context) {
	if !sessionCapsLicensed(c) {
		return
	}
	t, err := a.agentTypes().Get(c.Param("id"))
	if err != nil {
		respondAgentTypeError(c, err)
		return
	}
	a.showSessionCaps(c, models.SessionCapAgentType, t.ID)
}

// @Summary Set an agent type's session spend caps
// @Description Replaces every cap of the agent type; an empty list removes them. As PUT /projects/{id}/session-caps. The type may be one the client only declares or the gateway detected, so a client that hides its type is not capped by it. A discovered type with a cap stays in the catalog. Needs agent-types write. Enterprise.
// @Tags session-caps
// @Accept json
// @Produce json
// @Param id path string true "Agent type ID"
// @Param body body SessionCapsBody true "Caps"
// @Success 200 {object} SessionCapsResponse
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /agent-types/{id}/session-caps [put]
// @Security BearerAuth
func (a *API) setAgentTypeSessionCaps(c *gin.Context) {
	if sessionCapsLicensed(c) {
		a.replaceSessionCaps(c, models.SessionCapAgentType, c.Param("id"))
	}
}
