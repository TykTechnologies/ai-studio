package api

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The RFC 8628 device authorization grant on Studio's OAuth server
// (midsommar-clean-znqr.30): sign-in for LLM clients, an Enterprise
// feature (D4). The client asks POST /oauth/device_authorization for a
// device code and a user code; the user enters the code on the Studio page
// /oauth/device (verification_uri), signed in to Studio, and approves it for
// one of their Apps (GET /auth/device_details, POST /auth/device_decision);
// the client polls POST /oauth/token with the device_code grant.

// deviceGrantAvailable reports whether the device grant is served: the
// Enterprise Edition. A variable so tests can run it in either edition.
var deviceGrantAvailable = config.IsEnterprise

// verificationPath is the Studio page where a user enters a user code.
const verificationPath = "/oauth/device"

// Entry of user codes is rate-limited per user and per address; only
// failed lookups and decisions count.
var (
	limitDeviceCodeUser = authLimit{"device-code-user", 10, 15 * time.Minute}
	limitDeviceCodeIP   = authLimit{"device-code-ip", 30, 15 * time.Minute}
)

// DeviceAuthorizationResponse is the RFC 8628 section 3.2 response.
type DeviceAuthorizationResponse struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

func requireDeviceGrant(c *gin.Context) bool {
	if !deviceGrantAvailable() {
		c.AbortWithStatusJSON(http.StatusPaymentRequired, authz.EnterpriseRequired(
			"Sign-in for LLM clients (the device grant) needs the Enterprise Edition"))
		return false
	}
	return true
}

// @Summary OAuth device authorization (RFC 8628)
// @Description Starts a device authorization for a client registered for the device_code grant (Enterprise).
// @Tags oauth
// @Accept x-www-form-urlencoded
// @Produce json
// @Param client_id formData string true "Client ID"
// @Param scope formData string false "Requested scopes"
// @Success 200 {object} DeviceAuthorizationResponse
// @Failure 400 {object} OAuthErrorResponse
// @Failure 401 {object} OAuthErrorResponse
// @Router /oauth/device_authorization [post]
func (a *API) handleDeviceAuthorization(c *gin.Context) {
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "POST, OPTIONS")
	if c.Request.Method == http.MethodOptions {
		c.Status(http.StatusOK)
		return
	}
	if !requireDeviceGrant(c) {
		return
	}
	c.Header("Cache-Control", "no-store")
	clientID, clientSecret, authMethod, ok := oauthClientCredentials(c, c.PostForm("client_id"), c.PostForm("client_secret"))
	if !ok {
		return
	}
	if clientID == "" {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameter: client_id"})
		return
	}
	client, ok := a.authenticateOAuthClient(c, "Device authorization endpoint", clientID, clientSecret, authMethod)
	if !ok {
		return
	}
	// Only a client Studio provisioned gets the device grant: a
	// self-registered one could name itself after any tool and send a
	// signed-in user its verification link (device-code phishing).
	if client.SelfRegistered || !client.AllowsGrantType(services.DeviceCodeGrantType) {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "unauthorized_client", ErrorDescription: "The client is not provisioned for the device_code grant."})
		return
	}
	scope := strings.Join(strings.Fields(c.PostForm("scope")), " ")
	for _, s := range strings.Fields(scope) {
		if !slices.Contains(oauthscope.Supported, s) {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_scope", ErrorDescription: fmt.Sprintf("Unsupported scope %q.", s)})
			return
		}
	}
	if client.IsSignInClient() || scope != "" {
		var scopeErr string
		if scope, scopeErr = clientScope(client, scope); scopeErr != "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_scope", ErrorDescription: scopeErr})
			return
		}
	}

	start, err := services.NewDeviceGrantService(a.config.DB, nil).Start(clientID, scope)
	if err != nil {
		log.Printf("Device authorization endpoint: client %s: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Could not start the device authorization."})
		return
	}
	verify, err := a.publicURL(config.Get("").AuthServerURL, verificationPath)
	if err != nil {
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Invalid authorization server URL configured."})
		return
	}
	complete := *verify
	complete.RawQuery = "user_code=" + start.UserCode
	c.JSON(http.StatusOK, DeviceAuthorizationResponse{
		DeviceCode:              start.DeviceCode,
		UserCode:                start.UserCode,
		VerificationURI:         verify.String(),
		VerificationURIComplete: complete.String(),
		ExpiresIn:               int(start.ExpiresIn / time.Second),
		Interval:                int(start.Interval / time.Second),
	})
}

// redeemDeviceCode answers the device_code grant for an authenticated
// client (RFC 8628 section 3.5): authorization_pending, slow_down,
// access_denied and expired_token while there are no tokens, then the
// tokens once, bound to the approving user and App, which must still be
// active.
func (a *API) redeemDeviceCode(c *gin.Context, tokens *services.OAuthTokenService, clientID, deviceCode string) {
	c.Header("Cache-Control", "no-store")
	var refused *OAuthErrorResponse
	refusedStatus := 0
	check := func(row *models.DeviceAuthorization) error {
		if row.UserID == nil {
			refused, refusedStatus = &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorizing user is not active."}, http.StatusBadRequest
			return errors.New("refused")
		}
		if u, err := a.service.GetUserByID(*row.UserID); err != nil || u.Disabled {
			refused, refusedStatus = &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorizing user is not active."}, http.StatusBadRequest
			return errors.New("refused")
		}
		if status, oe := a.checkOAuthGrantApp(row.AppID, *row.UserID, clientID); oe != nil {
			refused, refusedStatus = oe, status
			return errors.New("refused")
		}
		return nil
	}
	issued, err := services.NewDeviceGrantService(a.config.DB, tokens).Poll(deviceCode, clientID, check)
	switch {
	case err == nil:
		writeIssuedTokens(c, issued)
	case refused != nil:
		c.JSON(refusedStatus, *refused)
	case llmScopeRefused(c, err, clientID):
	case errors.Is(err, services.ErrDeviceAuthPending), errors.Is(err, services.ErrDeviceSlowDown),
		errors.Is(err, services.ErrDeviceAccessDenied), errors.Is(err, services.ErrDeviceCodeExpired):
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: err.Error()})
	case errors.Is(err, services.ErrDeviceCodeInvalid):
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Invalid, redeemed or expired device code."})
	default:
		log.Printf("Token endpoint: device code for client %s: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process the device code."})
	}
}

// DeviceDetailsResponse is what the approval page shows for a user code:
// the client asking and the Apps the user may approve it for.
type DeviceDetailsResponse struct {
	ClientID   string `json:"client_id"`
	ClientName string `json:"client_name"`
	// SelfRegistered says the client registered itself (open dynamic
	// registration), so its name is whatever it chose. Such a client cannot
	// start a device sign-in (znqr.100); the page still says so, failing
	// safe, and it is false for a client Studio provisioned.
	SelfRegistered bool        `json:"self_registered"`
	Scope          string      `json:"scope"`
	ExpiresAt      time.Time   `json:"expires_at"`
	Apps           []DeviceApp `json:"apps"`
	// AgentType is set for a sign-in client (znqr.32): the coding agent
	// signing in. Projects are then the user's projects the sign-in can be
	// bound to, DefaultProjectID the one it binds to when the approval
	// names none, and ProjectRequired says the approval must name one.
	AgentType        string                 `json:"agent_type,omitempty"`
	Projects         []models.SignInProject `json:"projects,omitempty"`
	DefaultProjectID *uint                  `json:"default_project_id,omitempty"`
	ProjectRequired  bool                   `json:"project_required,omitempty"`
}

// DeviceApp is an App the user can bind the sign-in to.
type DeviceApp struct {
	ID          uint   `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

// DeviceDecisionInput approves (with an App) or denies a user code.
type DeviceDecisionInput struct {
	UserCode string `json:"user_code" binding:"required"`
	Decision string `json:"decision" binding:"required"` // "approve" or "deny"
	AppID    uint   `json:"app_id"`
	// ProjectID binds a sign-in client's tokens to one of the user's
	// projects; omitted, the default project (DeviceDetailsResponse).
	ProjectID *uint `json:"project_id,omitempty"`
}

// deviceUser is the signed-in user of an approval page request, after the
// entry rate limit; false when the request was answered.
func (a *API) deviceUser(c *gin.Context) (*models.User, []throttleCheck, bool) {
	u, _ := c.Get("user")
	user, _ := u.(*models.User)
	if user == nil {
		jsonError(c, http.StatusUnauthorized, "Unauthorized", "User not authenticated")
		return nil, nil, false
	}
	checks := []throttleCheck{
		{limitDeviceCodeUser, fmt.Sprintf("u:%d", user.ID)},
		{limitDeviceCodeIP, throttleIPKey(c)},
	}
	if !a.authThrottle.allow(c, checks...) {
		return nil, nil, false
	}
	return user, checks, true
}

// @Summary Device sign-in details
// @Description The client and the signed-in user's Apps for a pending user code (Enterprise).
// @Tags oauth
// @Produce json
// @Param user_code query string true "User code"
// @Success 200 {object} DeviceDetailsResponse
// @Failure 404 {object} ErrorResponse
// @Router /auth/device_details [get]
func (a *API) handleDeviceDetails(c *gin.Context) {
	if !requireDeviceGrant(c) {
		return
	}
	user, checks, ok := a.deviceUser(c)
	if !ok {
		return
	}
	row, err := services.NewDeviceGrantService(a.config.DB, nil).PendingByUserCode(c.Query("user_code"))
	if err != nil {
		a.deviceCodeError(c, err)
		return
	}
	a.authThrottle.giveBack(c, checks...)

	signIn := false
	resp := DeviceDetailsResponse{ClientID: row.ClientID, Scope: row.Scope, ExpiresAt: row.ExpiresAt, Apps: []DeviceApp{}, SelfRegistered: true}
	if client, err := services.NewOAuthClientService(a.config.DB).GetClient(row.ClientID); err == nil {
		resp.ClientName = client.ClientName
		resp.SelfRegistered = client.SelfRegistered
		if client.IsSignInClient() {
			signIn = true
			projects, err := models.SignInProjectsOfUser(a.config.DB, user.ID)
			if err != nil {
				jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not list your projects")
				return
			}
			resp.AgentType = client.AgentType
			resp.Projects = projects
			def, err := models.DefaultSignInProject(client, projects)
			resp.DefaultProjectID = def
			resp.ProjectRequired = errors.Is(err, models.ErrSignInProjectRequired)
		}
	}
	apps, err := (&models.App{}).GetByUserID(a.config.DB, user.ID)
	if err != nil {
		jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not list your Apps")
		return
	}
	for _, app := range apps {
		offered := app.IsActive && app.Credential.Active
		if signIn {
			// No agent's App (zcgh), as on the consent page.
			offered = models.SignInOffersApp(&app)
		}
		if offered {
			resp.Apps = append(resp.Apps, DeviceApp{ID: app.ID, Name: app.Name, Description: app.Description})
		}
	}
	c.JSON(http.StatusOK, resp)
}

// @Summary Approve or deny a device sign-in
// @Description Approves a pending user code for one of the signed-in user's Apps, or denies it (Enterprise). A code is decided once.
// @Tags oauth
// @Accept json
// @Param input body DeviceDecisionInput true "Decision"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Router /auth/device_decision [post]
func (a *API) handleDeviceDecision(c *gin.Context) {
	if !requireDeviceGrant(c) {
		return
	}
	var in DeviceDecisionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		jsonError(c, http.StatusBadRequest, "Bad Request", "user_code and decision are required")
		return
	}
	user, checks, ok := a.deviceUser(c)
	if !ok {
		return
	}
	grants := services.NewDeviceGrantService(a.config.DB, nil)
	switch in.Decision {
	case "deny":
		err := grants.Deny(in.UserCode, user.ID)
		if err != nil {
			a.deviceCodeError(c, err)
			return
		}
	case "approve":
		if err := a.approveDeviceCode(c, grants, in, user.ID); err != nil {
			if !c.Writer.Written() {
				a.deviceCodeError(c, err)
			}
			return
		}
	default:
		jsonError(c, http.StatusBadRequest, "Bad Request", `decision must be "approve" or "deny"`)
		return
	}
	a.authThrottle.giveBack(c, checks...)
	c.Status(http.StatusNoContent)
}

// approveDeviceCode approves a pending user code. For a sign-in client it
// binds the agent type and the project (the one named, else the default);
// it answers the request itself when the project is refused.
func (a *API) approveDeviceCode(c *gin.Context, grants *services.DeviceGrantService, in DeviceDecisionInput, userID uint) error {
	row, err := grants.PendingByUserCode(in.UserCode)
	if err != nil {
		return err
	}
	// Fail closed: a client that cannot be read is not approved, so a
	// sign-in client never goes through without its binding.
	client, err := services.NewOAuthClientService(a.config.DB).GetClient(row.ClientID)
	if err != nil {
		return err
	}
	if !client.IsSignInClient() {
		if in.ProjectID != nil {
			jsonError(c, http.StatusBadRequest, "Bad Request", "project_id is only for the sign-in of a coding agent")
			return errors.New("project_id for a client that is not a sign-in client")
		}
		if err := a.answerGrantAppCheck(c, in.AppID, userID); err != nil {
			return err
		}
		return grants.Approve(in.UserCode, userID, in.AppID)
	}
	projectID, err := models.ResolveSignInProject(a.config.DB, client, userID, in.ProjectID)
	if errors.Is(err, models.ErrSignInProjectRequired) || errors.Is(err, models.ErrSignInProjectNotMember) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return err
	}
	if err != nil {
		return err
	}
	// With a project, the App is the user's member App there; a different
	// App named is refused, never swapped (znqr.171).
	appID, err := models.SignInApp(a.config.DB, userID, projectID, in.AppID)
	if isSignInAppError(err) {
		jsonError(c, http.StatusBadRequest, "Bad Request", err.Error())
		return err
	}
	if err != nil {
		return err
	}
	if err := a.answerGrantAppCheck(c, appID, userID); err != nil {
		return err
	}
	return grants.ApproveSignIn(in.UserCode, userID, appID, projectID)
}

// answerGrantAppCheck applies checkOAuthGrantApp to the App an approval
// binds, answering the request itself when it is refused.
func (a *API) answerGrantAppCheck(c *gin.Context, appID, userID uint) error {
	if status, oe := a.checkOAuthGrantApp(&appID, userID, ""); oe != nil {
		jsonError(c, status, "Bad Request", oe.ErrorDescription)
		return errors.New(oe.ErrorDescription)
	}
	return nil
}

// isSignInAppError reports whether err is models.SignInApp refusing the
// approval's App (as against failing to look it up).
func isSignInAppError(err error) bool {
	return errors.Is(err, models.ErrSignInProjectApp) || errors.Is(err, models.ErrSignInAppNotProjects) ||
		errors.Is(err, models.ErrSignInAppRequired) || errors.Is(err, models.ErrSignInMemberApp) ||
		errors.Is(err, models.ErrSignInAgentApp)
}

func (a *API) deviceCodeError(c *gin.Context, err error) {
	if errors.Is(err, services.ErrUserCodeInvalid) {
		jsonError(c, http.StatusNotFound, "Not Found", "This code is not valid: it may have expired or already been used. Start the sign-in again.")
		return
	}
	log.Printf("Device sign-in: %v", err)
	jsonError(c, http.StatusInternalServerError, "Internal Server Error", "Could not process the code")
}
