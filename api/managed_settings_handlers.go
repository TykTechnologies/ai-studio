package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/codex"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// ManagedSettingsResponse is the settings object with its checksum, in the
// form Claude Code reads.
type ManagedSettingsResponse struct {
	UUID     string          `json:"uuid"`
	Checksum string          `json:"checksum"`
	Settings json.RawMessage `json:"settings" swaggertype:"object"`
}

func (a *API) managedSettingsService() *services.ManagedSettingsService {
	a.managedSettingsOnce.Do(func() {
		a.managedSettings = services.NewManagedSettingsService(a.config.DB)
	})
	return a.managedSettings
}

// handleManagedSettings serves the policy in force to a signed-in Claude
// Code, which asks at every start and about once an hour.
//
// The status decides whether the client is governed. On 404 and 204
// it drops the policy it has and runs without one, so 204 is only for a
// lookup that found no assignment. On 401, 403 and 5xx it does not start a
// session, so every doubt ends there.
//
// @Summary Managed settings for Claude Code
// @Description The settings of the policy pack in force for the project and agent type of the sign-in token (Enterprise). 204 when none is assigned.
// @Tags oauth
// @Produce json
// @Param agentType path string true "claude-code"
// @Param If-None-Match header string false "ETag of the settings the client has"
// @Success 200 {object} ManagedSettingsResponse
// @Success 204 "No policy is assigned"
// @Success 304 "The client has the current settings"
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 403 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 500 {object} OAuthErrorResponse
// @Router /x/{agentType}/managed/settings [get]
func (a *API) handleManagedSettings(c *gin.Context) {
	c.Header("Cache-Control", "private, no-cache")
	r, ok := a.managedSettingsRequest(c, models.AgentTypeClaudeCode, "Managed settings are for Claude Code.")
	if !ok {
		return
	}
	settings, err := a.managedSettingsService().ForClaudeCode(r.token.ProjectID, r.studioURL, r.signInURL)
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		managedSettingsFailed(c, models.AgentTypeClaudeCode, err)
		return
	}
	r.logServed(settings)
	etag := `"` + settings.Checksum + `"`
	c.Header("ETag", etag)
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.PureJSON(http.StatusOK, ManagedSettingsResponse{UUID: settings.Checksum, Checksum: settings.Checksum, Settings: settings.Settings})
}

// handleCodexConfigBundle serves the policy in force to a signed-in Codex,
// which asks at a start without a fresh copy and in the background.
//
// Without a valid copy, a failed request is an error in Codex, not a start
// without the policy. So an empty bundle is the answer for a lookup that found
// no assignment, and only for that. There is no ETag.
// https://learn.chatgpt.com/docs/enterprise/managed-configuration
//
// @Summary Configuration bundle for Codex
// @Description The settings of the policy pack in force for the project and agent type of the sign-in token (Enterprise). The bundle is empty when none is assigned.
// @Tags oauth
// @Produce json
// @Param agentType path string true "codex"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 403 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 500 {object} OAuthErrorResponse
// @Router /x/{agentType}/codex/config/bundle [get]
func (a *API) handleCodexConfigBundle(c *gin.Context) {
	c.Header("Cache-Control", "private, no-store")
	r, ok := a.managedSettingsRequest(c, models.AgentTypeCodex, "The configuration bundle is for Codex.")
	if !ok {
		return
	}
	settings, err := a.managedSettingsService().ForCodex(r.token.ProjectID, r.studioURL, r.signInURL)
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		empty, err := codex.Bundle("", "", nil)
		if err != nil {
			managedSettingsFailed(c, models.AgentTypeCodex, err)
			return
		}
		c.Data(http.StatusOK, gin.MIMEJSON, empty)
		return
	}
	if err != nil {
		managedSettingsFailed(c, models.AgentTypeCodex, err)
		return
	}
	r.logServed(settings)
	c.Data(http.StatusOK, gin.MIMEJSON, settings.Settings)
}

// managedSettingsRequest is a signed-in agent's request for its settings.
type managedSettingsRequest struct {
	token                *models.AccessToken
	studioURL, signInURL string
}

// managedSettingsRequest checks a request of an agent of agentType for its
// settings. If it is not ok, it has answered.
func (a *API) managedSettingsRequest(c *gin.Context, agentType, purpose string) (*managedSettingsRequest, bool) {
	client := c.MustGet(ctxSignInClient).(*models.OAuthClient)
	if client.AgentType != agentType {
		// Only that agent asks for this, so one that does so here has the
		// wrong sign-in URL.
		c.JSON(http.StatusForbidden, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: purpose + " Its sign-in URL ends in " + signInPath(agentType, "") + "."})
		return nil, false
	}
	token, err := a.signInToken(c.GetHeader("Authorization"), agentType)
	if errors.Is(err, errInvalidSignInToken) {
		c.Header("WWW-Authenticate", `Bearer error="invalid_token"`)
		c.JSON(http.StatusUnauthorized, OAuthErrorResponse{Error: "invalid_token", ErrorDescription: "The access token is not valid here. Sign in again."})
		return nil, false
	}
	if err != nil {
		managedSettingsFailed(c, agentType, err)
		return nil, false
	}
	appConf := config.Get("")
	studio, err := a.publicURL(appConf.AuthServerURL, "")
	if err != nil {
		managedSettingsFailed(c, agentType, err)
		return nil, false
	}
	signIn, err := a.publicURL(appConf.AuthServerURL, signInPath(agentType, ""))
	if err != nil {
		managedSettingsFailed(c, agentType, err)
		return nil, false
	}
	return &managedSettingsRequest{token, studio.String(), signIn.String()}, true
}

// managedSettingsFailed answers when a policy may be in force and cannot be
// served.
func managedSettingsFailed(c *gin.Context, agentType string, err error) {
	if !errors.Is(err, services.ErrPolicyNotServable) { // logged already
		slog.Error("managed settings: the policy could not be served, so the agent may not start", "agent_type", agentType, "error", err)
	}
	c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "The policy could not be loaded."})
}

// logServed records what was served. The token has what was assigned when it
// was issued, which can be older.
func (r *managedSettingsRequest) logServed(s *services.ManagedSettings) {
	projectID := uint(0)
	if r.token.ProjectID != nil {
		projectID = *r.token.ProjectID
	}
	slog.Info("managed settings served", "agent_type", r.token.AgentType, "pack_id", s.PackID, "pack_version", s.PackVersion,
		"checksum", s.Checksum, "user_id", r.token.UserID, "project_id", projectID, "token_id", r.token.ID)
}

var errInvalidSignInToken = errors.New("not a valid sign-in token")

// signInToken returns the access token in an Authorization header if the
// sign-in client of agentType issued it, it is valid, its user is active and,
// if it is for a project, still an active member there.
// Otherwise the error is errInvalidSignInToken, or why that is not known.
func (a *API) signInToken(authorization, agentType string) (*models.AccessToken, error) {
	value, ok := bearerToken(authorization)
	if !ok {
		return nil, errInvalidSignInToken
	}
	token, err := services.NewAccessTokenService(a.config.DB).GetValidAccessTokenByToken(value)
	if errors.Is(err, services.ErrAccessTokenNotFound) || errors.Is(err, services.ErrAccessTokenExpired) {
		return nil, errInvalidSignInToken
	}
	if err != nil {
		return nil, err
	}
	if token.AgentType != agentType {
		return nil, errInvalidSignInToken
	}
	var user models.User
	err = a.config.DB.Select("id", "disabled").Take(&user, token.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) || err == nil && user.Disabled {
		return nil, errInvalidSignInToken
	}
	if err != nil {
		return nil, err
	}
	if token.ProjectID != nil {
		member, err := models.IsSignInProjectMember(a.config.DB, token.UserID, *token.ProjectID)
		if err != nil {
			return nil, err
		}
		if !member {
			return nil, errInvalidSignInToken
		}
	}
	return token, nil
}
