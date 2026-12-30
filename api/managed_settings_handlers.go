package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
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
	r, ok := a.managedSettingsRequest(c, models.AgentTypeClaudeCode, "Managed settings are for Claude Code.", managedSettingsFailed)
	if !ok {
		return
	}
	settings, err := a.managedSettingsService().ForClaudeCode(r.token.ProjectID, r.token.UserID, r.studioURL, r.signInURL)
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		a.recordPolicyServed(c, r, nil, models.PolicyViaManagedSettings)
		c.Status(http.StatusNoContent)
		return
	}
	if err != nil {
		managedSettingsFailed(c, models.AgentTypeClaudeCode, err)
		return
	}
	r.logServed(settings, settings.Checksum)
	a.recordPolicyServed(c, r, settings, models.PolicyViaManagedSettings)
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
	r, ok := a.managedSettingsRequest(c, models.AgentTypeCodex, "The configuration bundle is for Codex.", managedSettingsFailed)
	if !ok {
		return
	}
	settings, err := a.managedSettingsService().ForCodex(r.token.ProjectID, r.token.UserID, r.studioURL, r.signInURL)
	if errors.Is(err, models.ErrAgentPolicyAssignmentNotFound) {
		empty, err := codex.Bundle("", "", nil)
		if err != nil {
			managedSettingsFailed(c, models.AgentTypeCodex, err)
			return
		}
		a.recordPolicyServed(c, r, nil, models.PolicyViaConfigBundle)
		c.Data(http.StatusOK, gin.MIMEJSON, empty)
		return
	}
	if err != nil {
		managedSettingsFailed(c, models.AgentTypeCodex, err)
		return
	}
	r.logServed(settings, settings.Checksum)
	a.recordPolicyServed(c, r, settings, models.PolicyViaConfigBundle)
	c.Data(http.StatusOK, gin.MIMEJSON, settings.Settings)
}

// PolicyHelperResponse is a policy as the settings of the machine's own file.
type PolicyHelperResponse struct {
	PackID      string          `json:"pack_id"`
	PackVersion string          `json:"pack_version"`
	Settings    json.RawMessage `json:"settings" swaggertype:"object"`
	Warnings    []emit.Warning  `json:"warnings,omitempty"`
}

// handlePolicyHelper serves the policy in force to tyk-ai policy, which runs
// as Claude Code's policy helper.
//
// The command uses its copy of the policy on a 5xx or 429, and on nothing
// else. So a policy that cannot be put in the settings is a 422: the copy is
// of another one.
//
// @Summary Policy for Claude Code's policy helper
// @Description The settings of the policy pack in force for the project of the sign-in token, as the machine's own settings (Enterprise). For tyk-ai policy. 204 when none is assigned.
// @Tags oauth
// @Produce json
// @Param agentType path string true "claude-code"
// @Param If-None-Match header string false "ETag of the copy the caller has"
// @Success 200 {object} PolicyHelperResponse
// @Success 204 "No policy is assigned"
// @Success 304 "The caller has the current policy"
// @Failure 401 {object} OAuthErrorResponse
// @Failure 402 {object} OAuthErrorResponse
// @Failure 403 {object} OAuthErrorResponse
// @Failure 422 {object} OAuthErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} OAuthErrorResponse
// @Router /x/{agentType}/policy [get]
func (a *API) handlePolicyHelper(c *gin.Context) {
	c.Header("Cache-Control", "private, no-cache")
	r, ok := a.managedSettingsRequest(c, models.AgentTypeClaudeCode, "This policy is for Claude Code.", policyUnavailable)
	if !ok {
		return
	}
	settings, err := a.managedSettingsService().ForClaudeCodeHelper(r.token.ProjectID, r.token.UserID, r.studioURL, r.signInURL)
	switch {
	case errors.Is(err, models.ErrAgentPolicyAssignmentNotFound):
		a.recordPolicyServed(c, r, nil, models.PolicyViaPolicyHelper)
		c.Status(http.StatusNoContent)
		return
	case errors.Is(err, services.ErrPolicyNotServable): // logged already
		c.JSON(http.StatusUnprocessableEntity, OAuthErrorResponse{Error: "policy_not_servable", ErrorDescription: "Your organization's policy cannot be used on this machine. Ask your administrator."})
		return
	case err != nil:
		policyUnavailable(c, models.AgentTypeClaudeCode, err)
		return
	}
	var body bytes.Buffer
	enc := json.NewEncoder(&body)
	enc.SetEscapeHTML(false) // rules can have many of <, > and &
	if err := enc.Encode(PolicyHelperResponse{PackID: settings.PackID, PackVersion: settings.PackVersion, Settings: settings.Settings, Warnings: settings.Warnings}); err != nil {
		policyUnavailable(c, models.AgentTypeClaudeCode, err)
		return
	}
	sum := sha256.Sum256(body.Bytes())
	checksum := "sha256:" + hex.EncodeToString(sum[:])
	r.logServed(settings, checksum)
	a.recordPolicyServed(c, r, settings, models.PolicyViaPolicyHelper)
	etag := `"` + checksum + `"`
	c.Header("ETag", etag)
	if etagMatches(c.GetHeader("If-None-Match"), etag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, gin.MIMEJSON, body.Bytes())
}

// policyUnavailable is managedSettingsFailed for a caller that tries again.
func policyUnavailable(c *gin.Context, agentType string, err error) {
	slog.Error("managed settings: the policy could not be loaded", "agent_type", agentType, "error", err)
	c.JSON(http.StatusServiceUnavailable, OAuthErrorResponse{Error: "temporarily_unavailable", ErrorDescription: "The policy could not be loaded. Try again."})
}

// managedSettingsRequest is a signed-in agent's request for its settings.
type managedSettingsRequest struct {
	token                *models.AccessToken
	studioURL, signInURL string
}

// managedSettingsRequest checks a request of an agent of agentType for its
// settings. If it is not ok, it has answered, with failed if the check itself
// was not possible.
func (a *API) managedSettingsRequest(c *gin.Context, agentType, purpose string, failed func(c *gin.Context, agentType string, err error)) (*managedSettingsRequest, bool) {
	client := c.MustGet(ctxSignInClient).(*models.OAuthClient)
	if client.AgentType != agentType {
		// Only that agent asks for this, so one that does so here has the
		// wrong sign-in URL.
		c.JSON(http.StatusForbidden, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: purpose + " Its sign-in URL ends in " + signInPath(agentType, "") + "."})
		return nil, false
	}
	token, ok := a.requireSignInToken(c, agentType, failed)
	if !ok {
		return nil, false
	}
	appConf := config.Get("")
	studio, err := a.publicURL(appConf.AuthServerURL, "")
	if err != nil {
		failed(c, agentType, err)
		return nil, false
	}
	signIn, err := a.publicURL(appConf.AuthServerURL, signInPath(agentType, ""))
	if err != nil {
		failed(c, agentType, err)
		return nil, false
	}
	return &managedSettingsRequest{token, studio.String(), signIn.String()}, true
}

// requireSignInToken returns the token of a signed-in agent of agentType. If it
// is not ok, it has answered, with failed if the check was not possible.
func (a *API) requireSignInToken(c *gin.Context, agentType string, failed func(c *gin.Context, agentType string, err error)) (*models.AccessToken, bool) {
	token, err := a.signInToken(c.GetHeader("Authorization"), agentType)
	if err != nil {
		refuseSignInToken(c, agentType, err, failed)
		return nil, false
	}
	return token, true
}

// refuseSignInToken answers for a token that is not valid, or could not be
// checked, which failed is for.
func refuseSignInToken(c *gin.Context, agentType string, err error, failed func(c *gin.Context, agentType string, err error)) {
	if !errors.Is(err, errInvalidSignInToken) {
		failed(c, agentType, err)
		return
	}
	c.Header("WWW-Authenticate", `Bearer error="invalid_token"`)
	c.JSON(http.StatusUnauthorized, OAuthErrorResponse{Error: "invalid_token", ErrorDescription: "The access token is not valid here. Sign in again."})
}

// managedSettingsFailed answers when a policy may be in force and cannot be
// served.
func managedSettingsFailed(c *gin.Context, agentType string, err error) {
	if !errors.Is(err, services.ErrPolicyNotServable) { // logged already
		slog.Error("managed settings: the policy could not be served, so the agent may not start", "agent_type", agentType, "error", err)
	}
	c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "The policy could not be loaded."})
}

// logServed records what was served, with the checksum that the client gets, if
// any. The token has what was assigned when it
// was issued, which can be older.
func (r *managedSettingsRequest) logServed(s *services.ManagedSettings, checksum string) {
	projectID := uint(0)
	if r.token.ProjectID != nil {
		projectID = *r.token.ProjectID
	}
	slog.Info("managed settings served", "agent_type", r.token.AgentType, "pack_id", s.PackID, "pack_version", s.PackVersion,
		"checksum", checksum, "user_id", r.token.UserID, "project_id", projectID, "token_id", r.token.ID)
}

// recordPolicyServed records for the policy status that r's client was served
// s, nil for no policy.
func (a *API) recordPolicyServed(c *gin.Context, r *managedSettingsRequest, s *services.ManagedSettings, via string) {
	var packID, version string
	if s != nil {
		packID, version = s.PackID, s.PackVersion
	}
	services.RecordPolicyServed(a.config.DB, r.token, packID, version, via, c.GetHeader("If-None-Match"))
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
