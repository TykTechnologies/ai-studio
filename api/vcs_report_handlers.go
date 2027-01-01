package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
	"github.com/gin-gonic/gin"
)

// maxVCSReportBody fits an address and a session id of any length that counts.
const maxVCSReportBody = 16 << 10

// VCSReportInput is the working copy a coding agent's session is in.
type VCSReportInput struct {
	// SessionID is the agent's id of the session, as in its calls.
	SessionID string `json:"session_id"`
	// Type is git, jj, hg, svn or unknown.
	Type string `json:"type"`
	// Repository is its address on a server, empty for none.
	Repository string `json:"repository"`
	Revision   string `json:"revision"`
}

// handleVCSReport stores on what a session works (TAS-114, Enterprise), for its
// calls that do not say it themselves. It can come before the first of them.
//
// @Summary Report the working copy of a session
// @Description The repository and revision a coding agent's session works on (Enterprise). For tyk-ai. It counts for the calls of the session that have no X-Tyk-Vcs headers, from now on. A report without a repository removes the one before. Whose session it is comes from the sign-in token.
// @Tags oauth
// @Accept json
// @Produce json
// @Param agentType path string true "The agent's name in its sign-in URL, such as claude-code"
// @Param report body VCSReportInput true "The working copy"
// @Success 204 "Stored"
// @Failure 400 {object} OAuthErrorResponse
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 413 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} OAuthErrorResponse
// @Router /x/{agentType}/vcs-report [post]
func (a *API) handleVCSReport(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	agentType := c.MustGet(ctxSignInClient).(*models.OAuthClient).AgentType
	token, err := a.signInToken(c.GetHeader("Authorization"), agentType)
	if errors.Is(err, errInvalidSignInToken) && !a.authThrottle.allow(c, throttleCheck{limitReportsPerIP, throttleIPKey(c)}) {
		return
	}
	if err != nil {
		refuseSignInToken(c, agentType, err, vcsReportFailed)
		return
	}
	if wait, ok := a.uploads.take(token.UserID, uploadReports, 1); !ok {
		refuseUpload(c, wait, "reports")
		return
	}
	refuse := func(status int, why string) {
		c.JSON(status, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: why})
	}
	var in VCSReportInput
	err = json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, maxVCSReportBody)).Decode(&in)
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		refuse(http.StatusRequestEntityTooLarge, "The report is too large.")
		return
	}
	session, ok := authidentity.SessionID(in.SessionID)
	if err != nil || !ok {
		refuse(http.StatusBadRequest, "The body has to be a JSON object with the session_id that the agent sends.")
		return
	}
	// What is refused can have a credential: the answer does not repeat it.
	ref, invalid := vcsref.Clean(in.Type, in.Repository, in.Revision)
	if len(invalid) > 0 {
		refuse(http.StatusBadRequest, "The repository has to be an address on a server, and the revision a short text.")
		return
	}
	if token.AppID != nil && *token.AppID != 0 { // else no session has its calls
		report := models.VCSReport{AppID: *token.AppID, UserID: token.UserID, SessionID: session, Type: ref.Type, Repository: ref.Repository, Revision: ref.Revision}
		if err := models.SaveVCSReport(a.config.DB.WithContext(c.Request.Context()), report, time.Now()); err != nil {
			a.uploads.giveBack(token.UserID, uploadReports, 1)
			vcsReportFailed(c, agentType, err)
			return
		}
	}
	c.Status(http.StatusNoContent)
}

func vcsReportFailed(c *gin.Context, agentType string, err error) {
	slog.Error("working copy: a report could not be stored", "agent_type", agentType, "error", err)
	c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The report could not be stored. Try again."})
}
