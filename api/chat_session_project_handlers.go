package api

import (
	"errors"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// ChatSessionProjectInput selects the project a chat session's spend is
// charged to (DESIGN D14).
type ChatSessionProjectInput struct {
	// ProjectID is one of the caller's active memberships; null charges no
	// project.
	ProjectID *uint `json:"project_id"`
}

// ChatSessionProjectBody is a chat session's project.
type ChatSessionProjectBody struct {
	Data ChatSessionProjectView `json:"data"`
}

// ChatSessionProjectView is the project a chat session is charged to.
type ChatSessionProjectView struct {
	SessionID string `json:"session_id"`
	ProjectID *uint  `json:"project_id"`
}

// ownChatSession loads the caller's chat session record. Another user's
// session, or one with no record, answers 404.
func (a *API) ownChatSession(c *gin.Context) (*models.User, *models.ChatHistoryRecord, bool) {
	user, ok := portalProjectUser(c)
	if !ok {
		return nil, nil, false
	}
	sessionID := c.Param("session_id")
	if sessionID == "" {
		sessionID = c.Param("id") // GET: the GET tree uses :id under /chat-sessions
	}
	record, err := a.service.GetChatHistoryRecordBySessionID(sessionID)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && record.UserID != user.ID) {
		simpleError(c, http.StatusNotFound, "Not Found", "chat session not found")
		return nil, nil, false
	}
	if err != nil {
		simpleError(c, http.StatusInternalServerError, "Internal Server Error", "reading the chat session failed")
		return nil, nil, false
	}
	return user, record, true
}

// @Summary A chat session's project
// @Description The project the session's chat spend is charged to (null for none).
// @Tags chat
// @Produce json
// @Param session_id path string true "Chat session ID"
// @Success 200 {object} ChatSessionProjectBody
// @Failure 404 {object} ErrorResponse
// @Router /common/chat-sessions/{session_id}/project [get]
// @Security BearerAuth
func (a *API) getChatSessionProject(c *gin.Context) {
	_, record, ok := a.ownChatSession(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, ChatSessionProjectBody{Data: ChatSessionProjectView{SessionID: record.SessionID, ProjectID: record.ProjectID}})
}

// @Summary Charge a chat session to a project
// @Description Charges the session's chat spend from now on to one of the caller's projects (an active membership of an active project), or to none with project_id null. Chat is not budget-checked; the project only attributes the chat records. A project the caller is not a member of answers 403 project_not_allowed (also project_archived, membership_suspended). Enterprise for a project (402 in Community Edition); null is always accepted.
// @Tags chat
// @Accept json
// @Produce json
// @Param session_id path string true "Chat session ID"
// @Param input body ChatSessionProjectInput true "The project"
// @Success 200 {object} ChatSessionProjectBody
// @Failure 400 {object} ErrorResponse
// @Failure 402 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /common/chat-sessions/{session_id}/project [put]
// @Security BearerAuth
func (a *API) setChatSessionProject(c *gin.Context) {
	user, record, ok := a.ownChatSession(c)
	if !ok {
		return
	}
	var in ChatSessionProjectInput
	if err := c.ShouldBindJSON(&in); err != nil {
		simpleError(c, http.StatusBadRequest, "Bad Request", "malformed request body: "+err.Error())
		return
	}
	if err := a.service.SetChatSessionProject(c.Request.Context(), user, record, in.ProjectID); err != nil {
		if !writeProjectRefusal(c, err) {
			simpleError(c, http.StatusInternalServerError, "Internal Server Error", "setting the chat session's project failed")
		}
		return
	}
	c.JSON(http.StatusOK, ChatSessionProjectBody{Data: ChatSessionProjectView{SessionID: record.SessionID, ProjectID: record.ProjectID}})
}
