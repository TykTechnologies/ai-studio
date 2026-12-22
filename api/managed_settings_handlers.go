package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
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
// @Failure 500 {object} OAuthErrorResponse
// @Router /x/{agentType}/managed/settings [get]
func (a *API) handleManagedSettings(c *gin.Context) {
	c.Header("Cache-Control", "private, no-cache")
	client := c.MustGet(ctxSignInClient).(*models.OAuthClient)
	if client.AgentType != models.AgentTypeClaudeCode {
		// Only Claude Code asks for this, so one that does so here has the
		// wrong sign-in URL.
		c.JSON(http.StatusForbidden, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Managed settings are for Claude Code. Its sign-in URL ends in " + signInPath(models.AgentTypeClaudeCode, "") + "."})
		return
	}
	fail := func(err error) {
		if !errors.Is(err, services.ErrPolicyNotServable) { // logged already
			slog.Error("managed settings: the policy could not be served, so Claude Code does not start", "error", err)
		}
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "The policy could not be loaded."})
	}
	token, err := a.signInToken(c.GetHeader("Authorization"), client.AgentType)
	if errors.Is(err, errInvalidSignInToken) {
		c.Header("WWW-Authenticate", `Bearer error="invalid_token"`)
		c.JSON(http.StatusUnauthorized, OAuthErrorResponse{Error: "invalid_token", ErrorDescription: "The access token is not valid here. Sign in again."})
		return
	}
	if err != nil {
		fail(err)
		return
	}

	appConf := config.Get("")
	studio, err := a.publicURL(appConf.AuthServerURL, "")
	if err != nil {
		fail(err)
		return
	}
	signIn, err := a.publicURL(appConf.AuthServerURL, signInPath(client.AgentType, ""))
	if err != nil {
		fail(err)
		return
	}
	settings, err := a.managedSettingsService().ForClaudeCode(token.ProjectID, studio.String(), signIn.String())
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(err)
		return
	}
	// This is what was served. The token has what was assigned when it was
	// issued, which can be older.
	projectID := uint(0)
	if token.ProjectID != nil {
		projectID = *token.ProjectID
	}
	slog.Info("managed settings served", "agent_type", client.AgentType, "pack_id", settings.PackID, "pack_version", settings.PackVersion,
		"checksum", settings.Checksum, "user_id", token.UserID, "project_id", projectID, "token_id", token.ID)
	etag := `"` + settings.Checksum + `"`
	c.Header("ETag", etag)
	if matchesETag(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.PureJSON(http.StatusOK, ManagedSettingsResponse{UUID: settings.Checksum, Checksum: settings.Checksum, Settings: settings.Settings})
}

var errInvalidSignInToken = errors.New("not a valid sign-in token")

// signInToken returns the access token in an Authorization header if the
// sign-in client of agentType issued it, it is valid and its user is active.
// Otherwise the error is errInvalidSignInToken, or why that is not known.
func (a *API) signInToken(authorization, agentType string) (*models.AccessToken, error) {
	scheme, value, _ := strings.Cut(authorization, " ")
	if value = strings.TrimSpace(value); !strings.EqualFold(scheme, "Bearer") || value == "" {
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
	return token, err
}

// matchesETag reports whether an If-None-Match header names etag.
func matchesETag(header, etag string) bool {
	for _, tag := range strings.Split(header, ",") {
		if tag = strings.TrimSpace(tag); tag == "*" || strings.TrimPrefix(tag, "W/") == etag {
			return true
		}
	}
	return false
}
