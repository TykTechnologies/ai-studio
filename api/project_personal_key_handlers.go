package api

import (
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/gin-gonic/gin"
)

// Personal keys (Enterprise; Community Edition answers 402). A user with
// the setting on (Settings > Projects) and at least two active project
// memberships may hold one personal key: a gateway credential that
// charges the project named by X-Tyk-Project, or their default project.
// It is never the management API key and does not open the management
// API. The routes act only on the caller's own key.

// PersonalKeyBody is the caller's personal key. Without a key the key
// fields are empty; eligible says whether one can be created now.
type PersonalKeyBody struct {
	Data projects.PersonalKey `json:"data"`
}

// PersonalKeyCreateBody is the body of POST /common/personal-key.
type PersonalKeyCreateBody struct {
	Data struct {
		DefaultProjectID uint `json:"default_project_id" binding:"required"`
	} `json:"data"`
}

// DefaultProjectBody is the body of PUT /common/personal-key/default-project
// (null: no default).
type DefaultProjectBody struct {
	Data struct {
		DefaultProjectID *uint `json:"default_project_id"`
	} `json:"data"`
}

// @Summary My personal key
// @Description The caller's personal key (shown again, as App keys are), default project and eligibility. Without a key the key fields are empty. A suspended key carries suspended_reason (personal_keys_disabled or too_few_memberships) and resumes by itself. Enterprise.
// @Tags portal
// @Produce json
// @Success 200 {object} PersonalKeyBody
// @Failure 402 {object} ErrorResponse
// @Router /common/personal-key [get]
// @Security BearerAuth
func (a *API) getMyPersonalKey(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	k, err := a.service.ProjectsService().GetPersonalKey(c.Request.Context(), user)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, PersonalKeyBody{Data: *k})
}

// @Summary Create my personal key
// @Description Needs personal keys on and active membership of at least two projects (403 otherwise), and a default project among them (400). One per user (409). Enterprise.
// @Tags portal
// @Accept json
// @Produce json
// @Param body body PersonalKeyCreateBody true "Default project"
// @Success 201 {object} PersonalKeyBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Router /common/personal-key [post]
// @Security BearerAuth
func (a *API) createMyPersonalKey(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	var body PersonalKeyCreateBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "data.default_project_id is required")
		return
	}
	k, err := a.service.ProjectsService().CreatePersonalKey(c.Request.Context(), user, body.Data.DefaultProjectID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusCreated, PersonalKeyBody{Data: *k})
}

// @Summary Rotate my personal key
// @Description A new secret; the old key stops working at once on every replica and edge. Enterprise.
// @Tags portal
// @Produce json
// @Success 200 {object} PersonalKeyBody
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/personal-key/rotate [post]
// @Security BearerAuth
func (a *API) rotateMyPersonalKey(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	k, err := a.service.ProjectsService().RotatePersonalKey(c.Request.Context(), user)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, PersonalKeyBody{Data: *k})
}

// @Summary Revoke my personal key
// @Description The key stops working at once. Enterprise.
// @Tags portal
// @Success 204 "No Content"
// @Failure 402 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/personal-key [delete]
// @Security BearerAuth
func (a *API) revokeMyPersonalKey(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	if err := a.service.ProjectsService().RevokePersonalKey(c.Request.Context(), user); err != nil {
		writeProjectError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// @Summary Set my default project
// @Description The project a personal key charges when a request has no X-Tyk-Project: one of the caller's active projects (400 otherwise), or null for none (such requests are then refused with project_required). Leaving the default project clears it. Enterprise.
// @Tags portal
// @Accept json
// @Produce json
// @Param body body DefaultProjectBody true "Default project"
// @Success 200 {object} PersonalKeyBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Router /common/personal-key/default-project [put]
// @Security BearerAuth
func (a *API) setMyDefaultProject(c *gin.Context) {
	user, ok := portalProjectUser(c)
	if !ok {
		return
	}
	var body DefaultProjectBody
	if err := c.ShouldBindJSON(&body); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	k, err := a.service.ProjectsService().SetDefaultProject(c.Request.Context(), user, body.Data.DefaultProjectID)
	if err != nil {
		writeProjectError(c, err)
		return
	}
	c.JSON(http.StatusOK, PersonalKeyBody{Data: *k})
}
