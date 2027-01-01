package api

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"log"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/pkg/corsutil"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthredirect"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	tokenauthpkg "github.com/TykTechnologies/midsommar/v2/pkg/tokenauth"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/budget"
	"github.com/TykTechnologies/midsommar/v2/services/edge_management"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/services/group_access"
	"github.com/TykTechnologies/midsommar/v2/services/model_router"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/services/semantic_router"
	"github.com/TykTechnologies/midsommar/v2/services/sso"
	"github.com/TykTechnologies/midsommar/v2/services/webhooks"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
)

// appVersion is injected from package main at startup via SetBuildInfo.
//
// It used to be a const "v1.0" with a comment claiming it came from
// version.go. It did not, and could not: version.go is package main, so this
// package cannot import it. Every instance reported v1.0 regardless of build.
var (
	appVersion   = "dev"
	appBuildHash = "unknown"
	appBuildTime = "unknown"
)

// SetBuildInfo lets package main hand this package the build-time values set
// via -ldflags. Called once, before the server starts.
func SetBuildInfo(version, buildHash, buildTime string) {
	if version != "" {
		appVersion = version
	}
	if buildHash != "" {
		appBuildHash = buildHash
	}
	if buildTime != "" {
		appBuildTime = buildTime
	}
}

// @Summary Get system feature set
// @Description Returns the current system feature set from licensing
// @Tags system
// @Accept json
// @Produce json
// @Success 200 {object} map[string]interface{}
// @Router /common/system [get]
func (a *API) handleFeatureSet(c *gin.Context) {
	featureSet := a.featureSet()

	// Determine edition
	edition := "community"
	if budget.IsEnterpriseAvailable() {
		edition = "enterprise"
	}

	response := gin.H{
		"features":   featureSet,
		"edition":    edition,
		"version":    appVersion,
		"build_hash": appBuildHash,
		"build_time": appBuildTime,
	}

	// License expiry warning
	if a.licensingService != nil {
		daysLeft := a.licensingService.DaysLeft()
		if daysLeft >= 0 && daysLeft < 30 {
			response["license_days_left"] = daysLeft
		}
	}

	c.JSON(http.StatusOK, response)
}

// featureSet is what /common/system reports under "features" and what the
// navigation manifest (/common/nav) is gated on.
func (a *API) featureSet() map[string]interface{} {
	featureSet := make(map[string]interface{})

	// Default: all core features enabled (CE behavior)
	featureSet["feature_portal"] = true
	featureSet["feature_chat"] = true
	featureSet["feature_gateway"] = true

	// If enterprise licensing is active, derive from license entitlements
	if a.licensingService != nil {
		if info := a.licensingService.GetLicenseInfo(); info != nil {
			for _, feat := range []string{"feature_portal", "feature_chat", "feature_gateway"} {
				if ent, ok := a.licensingService.Entitlement(feat); ok {
					featureSet[feat] = ent.Bool()
				} else {
					featureSet[feat] = false
				}
			}
		}
	}

	// Enterprise-only features
	featureSet["hub_spoke_multi_tenant"] = edge_management.IsEnterpriseAvailable()
	featureSet["feature_groups"] = group_access.IsFilteringEnabled()
	featureSet["feature_model_router"] = model_router.IsEnterpriseAvailable()
	featureSet["feature_semantic_router"] = semantic_router.IsEnterpriseAvailable()
	featureSet["feature_webhooks"] = webhooks.IsEnterpriseAvailable()
	featureSet["feature_tyk_mcp"] = a.tykMCPService().Status().Enabled
	featureSet["feature_rbac"] = a.service.Authz().Enabled()
	// Agent Call Tracing: true only when the start gate passed (Enterprise,
	// valid licence, AGENT_TRACING_ENABLED). Its nav entry is hidden otherwise.
	featureSet["feature_agent_tracing"] = a.service.AgentTracing != nil && a.service.AgentTracing.Running()
	// Spend anomaly detection: SPEND_ANOMALIES_ENABLED (CE and Enterprise).
	featureSet["feature_spend_anomalies"] = spendAnomaliesEnabled()

	// New assistant-ui chat front end; CHAT_UI_V2_ENABLED=false falls back to the v1 chat UI.
	featureSet["chat_ui_v2"] = chatUIV2Enabled()

	if cfg := config.Get(""); cfg != nil {
		featureSet["docs_url"] = cfg.DocsURL
	}
	return featureSet
}

// @Summary Login user
// @Description Authenticate a user and return a session token
// @Tags auth
// @Accept json
// @Produce json
// @Param user body LoginInput true "Login credentials"
// @Success 200 {object} LoginResponse
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} ErrorResponse
// @Router /auth/login [post]
func (a *API) handleLogin(c *gin.Context) {
	var input LoginInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// Failed logins are counted per email and per client IP (C-L6); past
	// either limit every login for that key is refused, right or wrong.
	// Every attempt is counted before the password is checked, so attempts
	// in flight together cannot all slip under the limit; a successful
	// login gives its count back.
	checks := loginChecks(c, input.Data.Attributes.Email)
	if !a.authThrottle.allow(c, checks...) {
		return
	}
	err := a.auth.Login(c, input.Data.Attributes.Email, input.Data.Attributes.Password)
	if err != nil {
		return
	}
	a.authThrottle.giveBack(c, checks...)

	u, err := a.service.GetUserByEmail(input.Data.Attributes.Email)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Login successful", "is_admin": u.IsAdmin})
}

// @Summary Register user
// @Description Register a new user
// @Tags auth
// @Accept json
// @Produce json
// @Param user body RegisterInput true "User registration details"
// @Success 201 {object} RegisterResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/register [post]
func (a *API) handleRegister(c *gin.Context) {
	var input RegisterInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	err := a.auth.Register(input.Data.Attributes.Email, input.Data.Attributes.Name,
		input.Data.Attributes.Password, input.Data.Attributes.WithPortal, input.Data.Attributes.WithChat)
	if _, exceeded := entitlements.AsExceeded(err); exceeded {
		he, _ := asHelperError(err)
		helpers.SendErrorResponse(c, he)
		return
	}
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"message": "User registered successfully"})
}

// @Summary Logout user
// @Description Log out the current user
// @Tags auth
// @Accept json
// @Produce json
// @Success 200 {object} LogoutResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/logout [post]
// @Security BearerAuth
func (a *API) handleLogout(c *gin.Context) {
	err := a.auth.Logout(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Logout successful"})
}

// @Summary Forgot password
// @Description Request a password reset
// @Tags auth
// @Accept json
// @Produce json
// @Param email body ForgotPasswordInput true "User's email"
// @Success 200 {object} ForgotPasswordResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/forgot-password [post]
func (a *API) handleForgotPassword(c *gin.Context) {
	var input ForgotPasswordInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	if !a.authThrottle.allow(c, emailFlowChecks(c, input.Data.Attributes.Email)...) {
		return
	}
	// One answer whatever happened (C-L6): an unknown address, a disabled
	// or service account and a mail failure all look like a sent email, so
	// the endpoint does not tell which addresses have accounts.
	if err := a.auth.ResetPassword(input.Data.Attributes.Email); err != nil {
		slog.Info("Password reset email not sent", "error", err)
	}

	c.JSON(http.StatusOK, gin.H{"message": forgotPasswordMessage})
}

// @Summary Validate reset token
// @Description Validate a password reset token without attempting to reset the password. Use this endpoint
// to check if a token is valid before showing the password reset form.
// @Tags auth
// @Accept json
// @Produce json
// @Param token query string true "Reset token"
// @Success 200 {object} SuccessResponse
// @Failure 400 {object} ErrorResponse
// @Router /auth/validate-reset-token [get]
func (a *API) handleValidateResetToken(c *gin.Context) {
	token := c.Query("token")
	if token == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Reset token is required"}},
		})
		return
	}

	_, err := a.auth.ValidateResetToken(token)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid or expired reset token"}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Token is valid"})
}

// @Summary Reset password
// @Description Reset user's password using a token
// @Tags auth
// @Accept json
// @Produce json
// @Param reset body ResetPasswordInput true "Password reset details"
// @Success 200 {object} ResetPasswordResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/reset-password [post]
func (a *API) handleResetPassword(c *gin.Context) {
	var input ResetPasswordInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	user, err := a.auth.ValidateResetToken(input.Data.Attributes.Token)
	if err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Invalid or expired reset token"}},
		})
		return
	}

	err = a.auth.UpdatePassword(user, "", input.Data.Attributes.Password)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Password reset successful"})
}

// @Summary Verify email
// @Description Verify user's email using a token
// @Tags auth
// @Accept json
// @Produce json
// @Param token query string true "Verification token"
// @Success 200 {object} VerifyEmailResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/verify-email [get]
func (a *API) handleVerifyEmail(c *gin.Context) {
	token := c.Query("token")
	if token == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: "Verification token is required"}},
		})
		return
	}

	err := a.auth.VerifyEmail(token)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	emailVerifiedHandler(c.Writer, a.publicPath("/"))
	return
}

// @Summary Resend verification email
// @Description Resend the email verification link
// @Tags auth
// @Accept json
// @Produce json
// @Param email body ResendVerificationInput true "User's email"
// @Success 200 {object} ResendVerificationResponse
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /auth/resend-verification [post]
func (a *API) handleResendVerification(c *gin.Context) {
	var input ResendVerificationInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	if !a.authThrottle.allow(c, emailFlowChecks(c, input.Data.Attributes.Email)...) {
		return
	}
	// One answer whatever happened (C-L6), as for forgot-password.
	if err := a.auth.ResendVerificationEmail(input.Data.Attributes.Email); err != nil {
		slog.Info("Verification email not resent", "error", err)
	}

	c.JSON(http.StatusOK, gin.H{"message": resendVerificationMessage})
}

// The answers to forgot-password and resend-verification, the same for
// every address.
const (
	forgotPasswordMessage     = "If an account exists for this email, a password reset link has been sent"
	resendVerificationMessage = "If this email has an unverified account, a verification link has been sent"
)

// @Summary Get current user with entitlements
// @Description Get the details of the currently logged-in user including their entitlements
// @Tags auth
// @Accept json
// @Produce json
// @Success 200 {object} UserWithEntitlementsResponse
// @Failure 401 {object} ErrorResponse
// @Router /me [get]
// @Security BearerAuth
func (a *API) handleMe(c *gin.Context) {
	user, exists := c.Get("user")
	if !exists {
		c.Status(http.StatusUnauthorized)
		return
	}

	u, ok := user.(*models.User)
	if !ok {
		c.Status(http.StatusUnauthorized)
		return
	}

	skipEntitlements := c.Query("skip_entitlements") == "true"

	// Effective permissions: the wildcard for admins in CE, the resolved
	// role set in Enterprise. Resolving also repairs a stale is_admin flag,
	// so read the flag after this.
	grants, err := requestGrants(c)
	perms := grants.Global
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}
	rbacSvc := a.service.Authz()
	isSuperAdmin := u.GetRole() == models.RoleSuperAdmin

	var response UserWithEntitlementsResponse
	response.Type = "user"
	response.ID = strconv.Itoa(int(u.ID))
	response.Attributes.Email = u.Email
	response.Attributes.Name = u.Name
	response.Attributes.IsAdmin = u.IsAdmin
	response.Attributes.IsSuperAdmin = isSuperAdmin
	response.Attributes.HasAdminAccess = !perms.IsEmpty()
	response.Attributes.AdminNavHint = grants.CanAnywhere(authz.AnyAdmin)
	// A Project Lead or Coordinator manages their projects in the admin UI.
	if x, ok := authz.FromContext(c); ok && !response.Attributes.AdminNavHint {
		response.Attributes.AdminNavHint = x.HoldsProjectRole(authz.ProjectCoordinator)
	}
	response.Attributes.Permissions = perms.List()
	response.Attributes.Roles = []rbac.RoleSummary{}
	response.Attributes.RBACEnabled = rbacSvc.Enabled()
	response.Attributes.Workspaces = a.workspaceAccessOf(c.Request.Context(), grants)
	if response.Attributes.IsOwner, err = rbacSvc.IsOwner(c.Request.Context(), u.ID); err != nil {
		log.Printf("Owner check for user %d failed: %v", u.ID, err)
	}
	if rbacSvc.Enabled() {
		if eff, err := rbacSvc.EffectivePermissions(c.Request.Context(), u.ID); err == nil && eff.Roles != nil {
			response.Attributes.Roles = eff.Roles
		}
	}

	response.Attributes.AccountType = u.GetRole()
	response.Attributes.AuthSource = u.AuthSource
	response.Attributes.HasAPIKey = u.APIKey != ""
	response.Attributes.APIKeyLastUsedAt = u.APIKeyLastUsedAt
	response.Attributes.NotificationsEnabled = u.NotificationsEnabled
	response.Attributes.EmailNotificationsEnabled = u.EmailNotificationsEnabled
	response.Attributes.SSOAPIKeysAllowed = a.userMayHoldAPIKey(u)

	if skipEntitlements {
		c.JSON(http.StatusOK, response)
		return
	}

	entitlements, err := a.service.GetUserEntitlements(u.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: err.Error()}},
		})
		return
	}

	response.Attributes.UIOptions.ShowChat = u.ShowChat
	response.Attributes.UIOptions.ShowPortal = u.ShowPortal
	response.Attributes.UIOptions.ShowSSOConfig = a.showSSOConfig(u, perms)
	response.Attributes.UIOptions.SkipQuickStart = u.SkipQuickStart
	response.Attributes.Entitlements.Catalogues = serializeCatalogues(entitlements.Catalogues)
	response.Attributes.Entitlements.DataCatalogues = serializeDataCatalogues(entitlements.DataCatalogues)
	response.Attributes.Entitlements.ToolCatalogues = serializeToolCatalogues(entitlements.ToolCatalogues, a.config.DB)
	response.Attributes.Entitlements.Chats = serializeChats(entitlements.Chats, a.config.DB)

	c.JSON(http.StatusOK, response)
}

// showSSOConfig reports whether the user may see identity provider
// configuration: the sso-profiles permission under RBAC, else the legacy
// admin flag plus AccessToSSOConfig. Never when a host application signs
// users in: Studio's SSO routes are off then.
func (a *API) showSSOConfig(u *models.User, perms authz.Set) bool {
	if !sso.IsEnterpriseAvailable() {
		return false
	}
	if a.config != nil && !a.config.LocalAccountsEnabled() {
		return false
	}
	if a.service.Authz().Enabled() {
		return perms.Has(authz.Read("sso-profiles"))
	}
	return u.IsAdmin && u.AccessToSSOConfig
}

// Helper function to convert map to slice
func mapToSlice[T any](m map[uint]T) []T {
	slice := make([]T, 0, len(m))
	for _, v := range m {
		slice = append(slice, v)
	}
	return slice
}

func emailVerifiedHandler(w http.ResponseWriter, home string) {
	// HTML content with auto-redirect to home
	page := `
<!DOCTYPE html>
<html>
<head>
    <title>Email Verification</title>
    <meta http-equiv="refresh" content="3;url=` + html.EscapeString(home) + `">
    <style>
        body {
            font-family: Arial, sans-serif;
            display: flex;
            justify-content: center;
            align-items: center;
            height: 100vh;
            margin: 0;
            background-color: #f0f0f0;
        }
        .message {
            text-align: center;
            padding: 20px;
            background-color: #ffffff;
            border-radius: 5px;
            box-shadow: 0 2px 5px rgba(0,0,0,0.1);
        }
    </style>
</head>
<body>
    <div class="message">
        <h1>Email Verified</h1>
        <p>Redirecting to homepage...</p>
    </div>
</body>
</html>`

	// Set content type to HTML
	w.Header().Set("Content-Type", "text/html; charset=utf-8")

	// Write the HTML content
	fmt.Fprint(w, page)
}

// OAuth Client Registration
type RegisterOAuthClientInput struct {
	ClientName              string   `json:"client_name" binding:"required"`
	RedirectURIs            []string `json:"redirect_uris" binding:"required,min=1"`
	Scope                   string   `json:"scope"` // Optional
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
}

type RegisterOAuthClientOutput struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"` // Only shown once
	ClientName              string   `json:"client_name"`
	RedirectURIs            []string `json:"redirect_uris"`
	Scope                   string   `json:"scope"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	ClientSecretExpiresAt   int      `json:"client_secret_expires_at"` // RFC7591: 0 means never expires
}

// @Summary Register OAuth Client
// @Description Register a new OAuth client application. Public endpoint (auth will be added later).
// @Tags oauth
// @Accept json
// @Produce json
// @Param client_details body RegisterOAuthClientInput true "OAuth Client Registration Details"
// @Success 201 {object} RegisterOAuthClientOutput
// @Failure 400 {object} ErrorResponse
// @Failure 500 {object} ErrorResponse
// @Router /oauth/register_client [post]
func (a *API) handleRegisterOAuthClient(c *gin.Context) {
	// OAuth endpoints should not have CORS restrictions - designed for machine-to-machine communication
	var input RegisterOAuthClientInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Bad Request", Detail: err.Error()}},
		})
		return
	}

	// For now, create clients without user association (userID = nil for system clients)
	// Auth will be added later as mentioned
	var userID *uint = nil

	// Default token endpoint auth method if not provided
	tokenAuthMethod := input.TokenEndpointAuthMethod
	if tokenAuthMethod == "" {
		// RFC 7591 section 2: an omitted method means client_secret_basic.
		tokenAuthMethod = "client_secret_basic"
	}
	// The token endpoint enforces both, so an unknown value is refused here
	// rather than stored (RFC 7591 section 3.2.2).
	if !slices.Contains([]string{"client_secret_post", "client_secret_basic", "none"}, tokenAuthMethod) {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_client_metadata", ErrorDescription: "Unsupported token_endpoint_auth_method. Supported methods: client_secret_post, client_secret_basic, none"})
		return
	}
	requested := input.GrantTypes
	if len(requested) == 0 {
		requested = models.OAuthGrantTypesDefault
	}
	// A client may ask for every grant type the metadata advertises, as VS
	// Code does. It is registered with those open to it, and the answer names
	// them (RFC 7591 section 3.2.1).
	//
	// The device grant is not offered here: it is for clients Studio
	// provisions (znqr.32), not for self-registered ones, whose name is
	// whatever they chose (device-code phishing, znqr.100). The ID-JAG
	// (jwt-bearer) grant is, in the Enterprise Edition, to confidential
	// clients: registering it grants nothing by itself, since the token
	// endpoint issues ID-JAG tokens only to a client an administrator (or
	// its owner) has bound to an Agent (znqr.39).
	registrable := models.OAuthGrantTypesDefault
	if a.idjagValidator() != nil {
		registrable = append(slices.Clone(registrable), tokenauthpkg.JWTBearerGrantType)
	}
	var grantTypes []string
	for _, g := range requested {
		if slices.Contains(registrable, g) && !slices.Contains(grantTypes, g) {
			grantTypes = append(grantTypes, g)
		}
	}
	codeClient := slices.Contains(grantTypes, "authorization_code")
	idjagClient := slices.Contains(grantTypes, tokenauthpkg.JWTBearerGrantType)
	if !codeClient && !idjagClient {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_client_metadata", ErrorDescription: "grant_types must include a grant type a client gets its first tokens with. Supported grant types: " + strings.Join(registrable, ", ")})
		return
	}
	if idjagClient && tokenAuthMethod == "none" {
		if !codeClient {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_client_metadata", ErrorDescription: "the jwt-bearer grant needs a confidential client: use client_secret_basic or client_secret_post"})
			return
		}
		grantTypes = slices.DeleteFunc(grantTypes, func(g string) bool { return g == tokenauthpkg.JWTBearerGrantType })
	}

	oauthClientService := services.NewOAuthClientService(a.config.DB)
	client, plainSecret, err := oauthClientService.CreateClientWithAuthMethod(input.ClientName, input.RedirectURIs, userID, input.Scope, tokenAuthMethod, grantTypes)
	if errors.Is(err, oauthredirect.ErrInvalidRedirectURI) {
		// RFC 7591 section 3.2.2.
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_redirect_uri", ErrorDescription: err.Error()})
		return
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, ErrorResponse{
			Errors: []struct {
				Title  string `json:"title"`
				Detail string `json:"detail"`
			}{{Title: "Internal Server Error", Detail: "Could not create OAuth client: " + err.Error()}},
		})
		return
	}

	responseTypes := input.ResponseTypes
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}

	resp := RegisterOAuthClientOutput{
		ClientID:                client.ClientID,
		ClientName:              client.ClientName,
		RedirectURIs:            input.RedirectURIs,
		Scope:                   client.Scope,
		GrantTypes:              strings.Fields(client.GrantTypes),
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: client.TokenEndpointAuthMethod,
		ClientSecretExpiresAt:   0,
	}

	// Only include client secret for confidential clients (not for "none" auth method)
	if tokenAuthMethod != "none" {
		resp.ClientSecret = plainSecret
	}
	c.JSON(http.StatusCreated, resp)
}

// @Summary OAuth Authorization Endpoint
// @Description Handles user authorization requests for OAuth clients.
// @Tags oauth
// @Param response_type query string true "Must be 'code'"
// @Param client_id query string true "Client ID"
// @Param redirect_uri query string true "Client Redirect URI"
// @Param scope query string false "Requested scopes (space-separated)"
// @Param state query string false "Opaque value to be returned to client"
// @Param code_challenge query string true "PKCE Code Challenge (S256)"
// @Param code_challenge_method query string true "PKCE Code Challenge Method (must be 'S256')"
// @Success 302 "Redirects to client's redirect_uri with code and state, to the consent page, or a signed-out browser to the login page"
// @Failure 400 {object} ErrorResponse "Invalid request parameters"
// @Failure 401 "User not authenticated, and the caller does not accept HTML"
// @Failure 404 {object} ErrorResponse "Client not found"
// @Router /oauth/authorize [get]
func (a *API) handleOAuthAuthorize(c *gin.Context) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "GET, OPTIONS")

	// Handle preflight requests
	if c.Request.Method == "OPTIONS" {
		c.Status(http.StatusOK)
		return
	}
	responseType := c.Query("response_type")
	clientID := c.Query("client_id")
	redirectURI := c.Query("redirect_uri")
	scope := c.Query("scope")
	state := c.Query("state")
	codeChallenge := c.Query("code_challenge")
	codeChallengeMethod := c.Query("code_challenge_method")

	if responseType != "code" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "response_type must be 'code'"})
		return
	}
	if clientID == "" || redirectURI == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "client_id and redirect_uri are required"})
		return
	}

	// PKCE with S256 is required (OAuth 2.1, MCP authorization). Without
	// it, a code intercepted on its way to the redirect URI can be redeemed
	// by whoever holds it. An omitted method means plain (RFC 7636 4.3),
	// which is refused too.
	if codeChallenge == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "code_challenge is required (PKCE with S256)"})
		return
	}
	if codeChallengeMethod != "S256" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "code_challenge_method must be 'S256'"})
		return
	}
	if !helpers.ValidPKCEValue(codeChallenge) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "code_challenge must be 43 to 128 characters of [A-Za-z0-9-._~]"})
		return
	}

	// The requested scope used to be taken verbatim and never checked against
	// anything, so a token could be minted carrying any string a client cared to
	// send. Reject what this platform does not issue, and default an omitted scope
	// to mcp so clients that leave the parameter out still get a usable token.
	requestedScope := scope
	if scope == "" {
		scope = oauthscope.Default
	} else if bad := oauthscope.Unsupported(scope); len(bad) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":             "invalid_scope",
			"error_description": "Unsupported scope(s): " + strings.Join(bad, " "),
		})
		return
	}

	userCtx, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "access_denied", "error_description": "User not authenticated"})
		return
	}
	currentUser, ok := userCtx.(*models.User)
	if !ok || currentUser == nil {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "server_error", "error_description": "Invalid user session type"})
		return
	}

	oauthClientService := services.NewOAuthClientService(a.config.DB)
	var client *models.OAuthClient
	if oauthcimd.IsClientIDURL(clientID) {
		// A client_id URL names a Client ID Metadata Document.
		if client = a.resolveCIMDClient(c, oauthClientService, clientID, currentUser); client == nil {
			return
		}
	} else {
		var err error
		client, err = oauthClientService.GetClient(clientID)
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				log.Printf("Error fetching client %s: %v", clientID, err)
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "Invalid client_id or server error."})
			return
		}
	}

	validRedirect, err := oauthClientService.ValidateRedirectURI(client, redirectURI)
	if err != nil {
		log.Printf("Error validating redirect URI for client %s: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error", "error_description": "Error validating redirect URI"})
		return
	}
	if !validRedirect {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "redirect_uri is not valid for this client"})
		return
	}
	// The redirect policy also binds clients registered before it existed:
	// a registered javascript:, data: or non-loopback http redirect is
	// refused here, and never redirected to.
	if err := config.Get("").OAuthRegistration.Check([]string{redirectURI}); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":             "invalid_request",
			"error_description": err.Error() + "; this client was registered with a redirect URI the redirect policy no longer accepts: re-register the client",
		})
		return
	}
	// Sign-in clients are Enterprise, at the root as under /x/.
	if client.IsSignInClient() && !deviceGrantAvailable() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unauthorized_client", "error_description": "Coding agent sign-in needs the Enterprise Edition."})
		return
	}
	// A sign-in client is issued its own scope (llm) and nothing else; no
	// other client is issued llm.
	scope, scopeErr := clientScope(client, requestedScope)
	if scopeErr != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_scope", "error_description": scopeErr})
		return
	}

	pendingAuthService := services.NewPendingAuthRequestService(a.config.DB)
	pendingArgs := services.StorePendingAuthRequestArgs{
		ClientID:            client.ClientID,
		UserID:              currentUser.ID,
		RedirectURI:         redirectURI,
		Scope:               scope,
		State:               state,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: codeChallengeMethod,
		ExpiresIn:           15 * time.Minute,
	}

	pendingRequest, err_store := pendingAuthService.StorePendingAuthRequest(pendingArgs)
	if err_store != nil {
		log.Printf("Error storing pending auth request for client %s: %v", clientID, err_store)
		errorRedirectURL, _ := url.Parse(redirectURI)
		qParams := errorRedirectURL.Query()
		qParams.Set("error", "server_error")
		qParams.Set("error_description", "Could not process authorization request.")
		if state != "" {
			qParams.Set("state", state)
		}
		errorRedirectURL.RawQuery = qParams.Encode()
		c.Redirect(http.StatusFound, errorRedirectURL.String())
		return
	}

	appConf := config.Get("")
	// The consent page is SITE_URL's origin plus the base path Studio is
	// served under; a path in SITE_URL alone does not move it (as in v2.2.0).
	finalConsentURL, err_parse_site_url := a.publicURL(appConf.SiteURL, "/oauth/consent")
	if err_parse_site_url != nil {
		log.Printf("Error parsing SiteURL '%s' for consent redirect: %v", appConf.SiteURL, err_parse_site_url)
		errorRedirectURL, _ := url.Parse(redirectURI)
		qParams := errorRedirectURL.Query()
		qParams.Set("error", "server_error")
		qParams.Set("error_description", "Server configuration error for consent redirection.")
		if state != "" {
			qParams.Set("state", state)
		}
		errorRedirectURL.RawQuery = qParams.Encode()
		c.Redirect(http.StatusFound, errorRedirectURL.String())
		return
	}

	finalConsentURL.RawQuery = url.Values{"auth_req_id": {pendingRequest.ID}}.Encode()
	c.Redirect(http.StatusFound, finalConsentURL.String())
}

// handleGetConsentDetails provides details needed for the consent screen.
// @Summary Get OAuth Consent Details
// @Description Retrieves details for an OAuth consent request. Requires user authentication.
// @Tags oauth
// @Param auth_req_id query string true "Authorization Request ID"
// @Success 200 {object} ConsentDetailsResponse
// @Failure 400 {object} ErrorResponse "Invalid or missing auth_req_id"
// @Failure 401 {object} ErrorResponse "User not authenticated or mismatch"
// @Failure 404 {object} ErrorResponse "Request not found or expired"
// @Failure 500 {object} ErrorResponse
// @Router /oauth/consent_details [get]
// @Security BearerAuth
func (a *API) handleGetConsentDetails(c *gin.Context) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "GET, OPTIONS")

	// Handle preflight requests
	if c.Request.Method == "OPTIONS" {
		c.Status(http.StatusOK)
		return
	}
	authRequestID := c.Query("auth_req_id")
	if authRequestID == "" {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: "auth_req_id is required"}}})
		return
	}

	userCtx, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not authenticated"}}})
		return
	}
	currentUser, ok := userCtx.(*models.User)
	if !ok || currentUser == nil {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "Invalid user session"}}})
		return
	}

	pendingAuthService := services.NewPendingAuthRequestService(a.config.DB)
	pendingRequest, err := pendingAuthService.GetPendingAuthRequest(authRequestID, currentUser.ID)
	if err != nil {
		statusCode := http.StatusInternalServerError
		if err.Error() == "pending authorization request not found" || err.Error() == "pending authorization request has expired" {
			statusCode = http.StatusNotFound
		} else if err.Error() == "user mismatch for pending authorization request" {
			statusCode = http.StatusUnauthorized
		}
		c.JSON(statusCode, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Error", Detail: err.Error()}}})
		return
	}

	oauthClientService := services.NewOAuthClientService(a.config.DB)
	clientDetails, err_client := oauthClientService.GetClient(pendingRequest.ClientID)
	if err_client != nil {
		log.Printf("Error fetching client %s for consent: %v", pendingRequest.ClientID, err_client)
		c.JSON(http.StatusInternalServerError, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Server Error", Detail: "Could not retrieve client details."}}})
		return
	}

	scopesList := strings.Split(pendingRequest.Scope, " ")
	if pendingRequest.Scope == "" {
		scopesList = []string{}
	}

	// Get user's approved apps with tools
	var availableApps []AppWithTools
	var noAppsMessage string

	// Always require app selection for OAuth flows. GetByUserID preloads each
	// app's Credential and Tools, so the loop below reads loaded slices and
	// issues no query per app.
	appModel := &models.App{}
	apps, err := appModel.GetByUserID(a.config.DB, currentUser.ID)
	if err != nil {
		log.Printf("Error fetching user apps for consent: %v", err)
	} else {
		// Filter apps that have active credentials AND at least one tool an
		// MCP client can use. This flow is started by an MCP client, so an app
		// whose tools all have MCP access switched off has nothing to offer it.
		// The tools listed are everything the token will reach: the mcp scope
		// covers a tool's REST endpoint as well, so a REST-only tool is named
		// too, while a chat-only tool (unreachable either way) is not.
		for _, app := range apps {
			if clientDetails.IsSignInClient() {
				// A coding agent's sign-in (llm scope) reaches the App's
				// LLMs, not its tools: any active App of the user's own
				// will do, as for the device sign-in.
				if models.ApprovalOffersApp(&app, true) {
					availableApps = append(availableApps, AppWithTools{ID: app.ID, Name: app.Name, Description: app.Description, Tools: []string{}})
				}
				continue
			}
			toolNames := make([]string, 0, len(app.Tools))
			mcpReachable := false
			for i := range app.Tools {
				if !app.Tools[i].AppGrantable() {
					continue
				}
				toolNames = append(toolNames, app.Tools[i].Name)
				mcpReachable = mcpReachable || app.Tools[i].MCPAccessEnabled()
			}
			if app.Credential.Active && mcpReachable {
				availableApps = append(availableApps, AppWithTools{
					ID:          app.ID,
					Name:        app.Name,
					Description: app.Description,
					Tools:       toolNames,
				})
			}
		}
	}

	if len(availableApps) == 0 && clientDetails.IsSignInClient() {
		noAppsMessage = "No active apps found. Please create an app in the developer portal before signing in."
	} else if len(availableApps) == 0 {
		noAppsMessage = "No approved apps with MCP-enabled tools found. Please create an app in the developer portal and add a tool with MCP access to it before using OAuth access."
	}

	// Where the code will be sent, so the user can tell a client that
	// claims a familiar name but redirects somewhere unexpected. Authorize
	// refuses URIs the policy does not accept, so Classify fails only for a
	// request stored before the upgrade; show it with the warning.
	redirectKind, redirectHost, err := config.Get("").OAuthRegistration.Classify(pendingRequest.RedirectURI)
	if err != nil {
		redirectKind = ""
		if u, perr := url.Parse(pendingRequest.RedirectURI); perr == nil {
			redirectHost = u.Host
		}
	}

	resp := ConsentDetailsResponse{
		AuthRequestID:   authRequestID,
		ClientName:      clientDetails.ClientName,
		Scopes:          scopesList,
		AvailableApps:   availableApps,
		NoAppsMessage:   noAppsMessage,
		ClientHost:      cimdClientHost(clientDetails.ClientID),
		RedirectURI:     pendingRequest.RedirectURI,
		RedirectHost:    redirectHost,
		RedirectKind:    string(redirectKind),
		RedirectWarning: redirectKind != oauthredirect.KindHTTPS,
	}
	if clientDetails.IsSignInClient() {
		projects, err := models.SignInProjectsOfUser(a.config.DB, currentUser.ID)
		if err != nil {
			jsonError(c, http.StatusInternalServerError, "Server Error", "Could not list your projects.")
			return
		}
		def, err := models.DefaultSignInProject(clientDetails, projects)
		resp.AgentType, resp.Projects, resp.DefaultProjectID = clientDetails.AgentType, projects, def
		resp.ProjectRequired = errors.Is(err, models.ErrSignInProjectRequired)
	}
	c.JSON(http.StatusOK, resp)
}

type ConsentDetailsResponse struct {
	AuthRequestID string         `json:"auth_req_id"`
	ClientName    string         `json:"client_name"`
	Scopes        []string       `json:"scopes"`
	AvailableApps []AppWithTools `json:"available_apps"`
	NoAppsMessage string         `json:"no_apps_message,omitempty"`
	// RedirectURI is where the authorization code goes on approval, and
	// RedirectHost its host (for a private-use scheme, the scheme and host).
	RedirectURI  string `json:"redirect_uri"`
	RedirectHost string `json:"redirect_host"`
	// RedirectKind is https, loopback or custom_scheme (empty for a URI
	// registered before the redirect policy that it would now refuse).
	RedirectKind string `json:"redirect_kind"`
	// RedirectWarning is set for anything but https on a named host: a
	// loopback or custom-scheme redirect is received by whichever local
	// program listens on it.
	RedirectWarning bool `json:"redirect_warning"`
	// AgentType is set for a coding agent's sign-in client (znqr.32), and
	// with it the projects the sign-in can be bound to, as on the device
	// sign-in page (DeviceDetailsResponse).
	AgentType        string                 `json:"agent_type,omitempty"`
	Projects         []models.SignInProject `json:"projects,omitempty"`
	DefaultProjectID *uint                  `json:"default_project_id,omitempty"`
	ProjectRequired  bool                   `json:"project_required,omitempty"`
	// ClientHost is set for a client identified by a metadata document
	// URL: the host serving it, which is what vouches for the client (its
	// name is whatever the document says).
	ClientHost string `json:"client_host,omitempty"`
}

type AppWithTools struct {
	ID          uint     `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tools       []string `json:"tools"`
}

type SubmitConsentInput struct {
	AuthRequestID string `json:"auth_req_id" form:"auth_req_id" binding:"required"`
	Decision      string `json:"decision" form:"decision" binding:"required"`
	SelectedAppID uint   `json:"selected_app_id" form:"selected_app_id"`
	// ProjectID binds a coding agent's sign-in to one of the user's
	// projects; omitted, the default project (ConsentDetailsResponse).
	ProjectID *uint `json:"project_id,omitempty" form:"project_id"`
}

// handleSubmitConsent handles the user's consent decision.
// @Summary Submit OAuth Consent
// @Description Submits user's consent decision (approve/deny) for an OAuth request.
// @Tags oauth
// @Accept json
// @Produce json
// @Param consent_submission body SubmitConsentInput true "Consent Submission Details"
// @Success 302 "Redirects to client's redirect_uri with code/state or error/state"
// @Failure 400 {object} ErrorResponse "Invalid input"
// @Failure 401 {object} ErrorResponse "User not authenticated or mismatch"
// @Failure 404 {object} ErrorResponse "Request not found or expired"
// @Failure 500 {object} ErrorResponse
// @Router /oauth/submit_consent [post]
// @Security BearerAuth
func (a *API) handleSubmitConsent(c *gin.Context) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "POST, OPTIONS")

	// Handle preflight requests
	if c.Request.Method == "OPTIONS" {
		c.Status(http.StatusOK)
		return
	}
	var input SubmitConsentInput

	// Try to bind as JSON first, then as form data
	contentType := c.GetHeader("Content-Type")
	var err_bind error

	if strings.Contains(contentType, "application/json") {
		err_bind = c.ShouldBindJSON(&input)
	} else {
		// Try form binding for regular form submissions
		err_bind = c.ShouldBind(&input)
	}

	if err_bind != nil {
		c.JSON(http.StatusBadRequest, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Bad Request", Detail: err_bind.Error()}}})
		return
	}

	userCtx, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "User not authenticated"}}})
		return
	}
	currentUser, ok := userCtx.(*models.User)
	if !ok || currentUser == nil {
		c.JSON(http.StatusUnauthorized, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Unauthorized", Detail: "Invalid user session"}}})
		return
	}

	pendingAuthService := services.NewPendingAuthRequestService(a.config.DB)
	pendingRequest, err_get_pending := pendingAuthService.GetPendingAuthRequest(input.AuthRequestID, currentUser.ID)
	if err_get_pending != nil {
		statusCode := http.StatusInternalServerError
		if err_get_pending.Error() == "pending authorization request not found" || err_get_pending.Error() == "pending authorization request has expired" {
			statusCode = http.StatusNotFound
		} else if err_get_pending.Error() == "user mismatch for pending authorization request" {
			statusCode = http.StatusUnauthorized
		}
		c.JSON(statusCode, ErrorResponse{Errors: []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		}{{Title: "Error", Detail: err_get_pending.Error()}}})
		return
	}

	defer pendingAuthService.DeletePendingAuthRequest(pendingRequest.ID)

	// A request stored before the redirect policy was enforced at authorize
	// may name a URI it refuses: never redirect there.
	if err := config.Get("").OAuthRegistration.Check([]string{pendingRequest.RedirectURI}); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": err.Error() + "; re-register the client"})
		return
	}

	// The client's list may have changed since the authorization began:
	// neither a code nor an error goes to a URI that is no longer on it, or
	// that cannot be checked because the client is gone or unreadable.
	oauthClientService := services.NewOAuthClientService(a.config.DB)
	consentClient, err := oauthClientService.GetClient(pendingRequest.ClientID)
	if err != nil {
		log.Printf("Error fetching client %s for consent: %v", pendingRequest.ClientID, err)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_client", "error_description": "The client is no longer registered."})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error", "error_description": "Could not retrieve client details."})
		return
	}
	if ok, err := oauthClientService.ValidateRedirectURI(consentClient, pendingRequest.RedirectURI); err != nil || !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "redirect_uri is no longer valid for this client"})
		return
	}

	finalRedirectURL, err := url.Parse(pendingRequest.RedirectURI)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_request", "error_description": "redirect_uri is not a valid URL"})
		return
	}
	qParams := finalRedirectURL.Query()
	// Every answer to the client carries its state, a refusal too (RFC 6749
	// 4.1.2.1): without it the client reports a state mismatch instead of
	// the reason.
	if pendingRequest.State != "" {
		qParams.Set("state", pendingRequest.State)
	}
	redirectToClient := func() {
		finalRedirectURL.RawQuery = qParams.Encode()
		c.Redirect(http.StatusFound, finalRedirectURL.String())
	}
	refuse := func(code, description string) {
		qParams.Set("error", code)
		qParams.Set("error_description", description)
		redirectToClient()
	}

	if input.Decision == "approved" {
		signIn := consentClient.IsSignInClient()

		// A coding agent's sign-in is bound to a project: the one chosen,
		// else the default (znqr.32). With a project, its App is the
		// user's member App there; a different App chosen is refused,
		// never swapped (znqr.171).
		var projectID *uint
		if signIn {
			projectID, err = models.ResolveSignInProject(a.config.DB, consentClient, currentUser.ID, input.ProjectID)
			if err == nil {
				input.SelectedAppID, err = models.SignInApp(a.config.DB, currentUser.ID, projectID, input.SelectedAppID)
			}
			if err != nil {
				if !errors.Is(err, models.ErrSignInProjectRequired) && !errors.Is(err, models.ErrSignInProjectNotMember) && !isSignInAppError(err) {
					log.Printf("Error resolving the sign-in project for req %s: %v", input.AuthRequestID, err)
					err = errors.New("could not resolve the project")
				}
				refuse("invalid_request", err.Error())
				return
			}
		} else if input.ProjectID != nil {
			refuse("invalid_request", "project_id is only for the sign-in of a coding agent.")
			return
		}

		// Always validate selected app for OAuth flows
		if input.SelectedAppID == 0 {
			refuse("invalid_request", "App selection is required for OAuth access.")
			return
		}

		// Verify user owns the selected app
		appModel := &models.App{}
		if err := appModel.Get(a.config.DB, input.SelectedAppID); err != nil {
			log.Printf("Error fetching selected app %d for consent: %v", input.SelectedAppID, err)
			refuse("invalid_request", "Selected app not found.")
			return
		}

		if !appModel.OwnedBy(currentUser.ID) {
			log.Printf("User %d trying to use app %d owned by user %d", currentUser.ID, input.SelectedAppID, appModel.UserID)
			refuse("access_denied", "You don't have permission to use this app.")
			return
		}

		// The token endpoint checks the same App rules when the code is
		// redeemed: refuse here what it would refuse there.
		if status, oe := a.checkOAuthGrantApp(&input.SelectedAppID, currentUser.ID, pendingRequest.ClientID); oe != nil {
			code := "invalid_request"
			if status >= http.StatusInternalServerError {
				code = "server_error"
			}
			refuse(code, oe.ErrorDescription)
			return
		}

		if len(appModel.Tools) == 0 && !signIn {
			refuse("invalid_request", "Selected app has no tools.")
			return
		}

		appID := &input.SelectedAppID

		authCodeService := services.NewAuthCodeService(a.config.DB)
		createArgs := services.CreateAuthCodeArgs{
			ClientID:            pendingRequest.ClientID,
			UserID:              pendingRequest.UserID,
			RedirectURI:         pendingRequest.RedirectURI,
			Scope:               pendingRequest.Scope,
			ExpiresIn:           10 * time.Minute,
			CodeChallenge:       pendingRequest.CodeChallenge,
			CodeChallengeMethod: pendingRequest.CodeChallengeMethod,
			AppID:               appID,
			ProjectID:           projectID,
		}
		_, codeValue, codeErr := authCodeService.CreateAuthCode(createArgs)
		if codeErr != nil {
			log.Printf("Error creating auth code after consent for req %s: %v", input.AuthRequestID, codeErr)
			refuse("server_error", "Could not generate authorization code after consent.")
			return
		}
		qParams.Set("code", codeValue)
		redirectToClient()
		return
	}

	refuse("access_denied", "The resource owner or authorization server denied the request.")
}

// @Summary OAuth Token Endpoint
// @Description Exchanges an authorization code, or a refresh token, for a short-lived access token and a new refresh token.
// @Description Enterprise Edition (preview): the jwt-bearer grant with a Workload Authorization Grant (a JWT of type oauth-wag+jwt) as the assertion gives an approved agent an access token for LLM routes. It needs no client authentication and gives no refresh token.
// @Tags oauth
// @Accept x-www-form-urlencoded
// @Produce json
// @Param grant_type formData string true "'authorization_code', 'refresh_token' or, in the Enterprise Edition, 'urn:ietf:params:oauth:grant-type:jwt-bearer'"
// @Param code formData string false "Authorization code (authorization_code)"
// @Param redirect_uri formData string false "Redirect URI used in authorization request (authorization_code)"
// @Param refresh_token formData string false "Refresh token (refresh_token)"
// @Param assertion formData string false "Signed JWT (jwt-bearer)"
// @Param scope formData string false "Scope (jwt-bearer); a Workload Authorization Grant gives llm only"
// @Param resource formData string false "URL the token is for, under PROXY_URL or AGENT_GATEWAY_URL (Workload Authorization Grant)"
// @Param client_id formData string false "Client ID (required, except with a Workload Authorization Grant)"
// @Param client_secret formData string false "Client Secret (for confidential clients using client_secret_post)"
// @Param code_verifier formData string false "PKCE Code Verifier (authorization_code)"
// @Success 200 {object} AccessTokenResponse
// @Failure 400 {object} OAuthErrorResponse "e.g., invalid_request, invalid_grant"
// @Failure 401 {object} OAuthErrorResponse "e.g., invalid_client"
// @Failure 403 {object} OAuthErrorResponse "agent_suspended (jwt-bearer)"
// @Failure 429 {object} OAuthErrorResponse "temporarily_unavailable: too many requests from this IP address"
// @Failure 503 {object} OAuthErrorResponse "temporarily_unavailable"
// @Router /oauth/token [post]
func (a *API) handleOAuthToken(c *gin.Context) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "POST, OPTIONS")

	// Handle preflight requests
	if c.Request.Method == "OPTIONS" {
		c.Status(http.StatusOK)
		return
	}
	grantType := c.PostForm("grant_type")
	code := c.PostForm("code")
	redirectURI := c.PostForm("redirect_uri")
	clientID := c.PostForm("client_id")
	clientSecret := c.PostForm("client_secret")
	codeVerifier := c.PostForm("code_verifier")
	refreshToken := c.PostForm("refresh_token")

	deviceCode := c.PostForm("device_code")
	assertion := c.PostForm("assertion")

	// A Workload Authorization Grant comes without a client login, so it is
	// told apart before one is asked for (TAS-154).
	if grantType == tokenauthpkg.JWTBearerGrantType && slices.ContainsFunc(c.PostFormArray("assertion"), tokenauthpkg.IsWAG) {
		a.redeemWAG(c)
		return
	}

	deviceGrant := grantType == services.DeviceCodeGrantType && deviceGrantAvailable()
	idjagGrant := grantType == tokenauthpkg.JWTBearerGrantType && a.idjagValidator() != nil
	if grantType != "authorization_code" && grantType != "refresh_token" && !deviceGrant && !idjagGrant {
		refuseGrantType(c)
		return
	}

	clientID, clientSecret, authMethod, ok := oauthClientCredentials(c, clientID, clientSecret)
	if !ok {
		return
	}

	if idjagGrant {
		if assertion == "" || clientID == "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameters: assertion, client authentication"})
			return
		}
	} else if deviceGrant {
		if deviceCode == "" || clientID == "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameters: device_code, client_id"})
			return
		}
	} else if grantType == "refresh_token" {
		if refreshToken == "" || clientID == "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameters: refresh_token, client_id"})
			return
		}
	} else {
		if code == "" || redirectURI == "" || clientID == "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Missing required parameters: code, redirect_uri, client_id"})
			return
		}
		// PKCE is required: every code was issued against an S256 challenge.
		if codeVerifier == "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "code_verifier is required (PKCE)."})
			return
		}
	}

	// Access tokens live OAUTH_ACCESS_TOKEN_TTL and refresh tokens
	// OAUTH_REFRESH_TOKEN_TTL; a coding tool's sign-in can be renewed for
	// OAUTH_SIGN_IN_MAX_LIFETIME. Unset (a configuration not built by
	// config.Load) issues nothing rather than tokens that never expire or
	// are born expired.
	appConf := config.Get("")
	if appConf.OAuthAccessTokenTTL <= 0 || appConf.OAuthRefreshTokenTTL <= 0 || appConf.OAuthSignInMaxLifetime <= 0 {
		log.Printf("Token endpoint: OAuth token lifetimes are not configured")
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Token issuance is not configured."})
		return
	}
	tokens := services.NewOAuthTokenService(a.config.DB, appConf.OAuthAccessTokenTTL, appConf.OAuthRefreshTokenTTL).
		WithSignInLifetime(appConf.OAuthSignInMaxLifetime).WithEvents(a.service.EventBus)

	client, ok := a.authenticateOAuthClient(c, "Token endpoint", clientID, clientSecret, authMethod)
	if !ok {
		return
	}

	// RFC 6749 section 5.2: a grant the client did not register.
	if !client.AllowsGrantType(grantType) {
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "unauthorized_client", ErrorDescription: "The client is not registered for the " + grantType + " grant."})
		return
	}

	switch grantType {
	case "refresh_token":
		a.refreshOAuthToken(c, tokens, clientID, refreshToken)
		return
	case services.DeviceCodeGrantType:
		a.redeemDeviceCode(c, tokens, clientID, deviceCode)
		return
	case tokenauthpkg.JWTBearerGrantType:
		a.redeemIDJAG(c, tokens, client, authMethod, assertion)
		return
	}

	authCodeService := services.NewAuthCodeService(a.config.DB)
	storedAuthCode, err_auth_code := authCodeService.GetValidAuthCodeByCode(code)
	if err_auth_code != nil {
		// Never log the code itself: it is a bearer credential until used.
		log.Printf("Token endpoint: authorization code lookup for client %s failed: %v", clientID, err_auth_code)
		// A code presented again after it was redeemed revokes what it issued.
		a.revokeReusedAuthCode(c, tokens, code, clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Invalid or expired authorization code."})
		return
	}

	if storedAuthCode.ClientID != clientID {
		log.Printf("Token endpoint: Auth code clientID mismatch. Expected %s, got %s", storedAuthCode.ClientID, clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorization code client_id mismatch."})
		return
	}
	if storedAuthCode.RedirectURI != redirectURI {
		log.Printf("Token endpoint: Auth code redirect_uri mismatch for client %s", clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorization code redirect_uri mismatch."})
		return
	}
	if err := config.Get("").OAuthRegistration.Check([]string{redirectURI}); err != nil {
		log.Printf("Token endpoint: redirect_uri of client %s is refused by the redirect policy", clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "The client's redirect URI is no longer accepted by the redirect policy; re-register the client."})
		return
	}

	// PKCE: the verifier must hash to the challenge sent at authorize. A
	// code without an S256 challenge (issued before PKCE was required) is
	// refused. Neither value is logged.
	if storedAuthCode.CodeChallengeMethod != "S256" || storedAuthCode.CodeChallenge == "" {
		log.Printf("Token endpoint: auth code for client %s has no S256 PKCE challenge", clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorization code was not issued with PKCE S256."})
		return
	}
	if !helpers.ValidPKCEValue(codeVerifier) ||
		subtle.ConstantTimeCompare([]byte(helpers.CalculatePKCEChallengeS256(codeVerifier)), []byte(storedAuthCode.CodeChallenge)) != 1 {
		log.Printf("Token endpoint: PKCE verification failed for client %s", clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "PKCE code_verifier challenge failed."})
		return
	}

	// The code was minted by a user; if that account has since been
	// disabled it must not be exchangeable for the app's secret.
	if codeUser, err := a.service.GetUserByID(storedAuthCode.UserID); err != nil || codeUser.Disabled {
		log.Printf("Token endpoint: user %d for auth code is unavailable or disabled", storedAuthCode.UserID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorizing user is not active."})
		return
	}

	if status, oe := a.checkOAuthGrantApp(storedAuthCode.AppID, storedAuthCode.UserID, clientID); oe != nil {
		c.JSON(status, *oe)
		return
	}

	// Redeem atomically: of concurrent requests with the same code, exactly
	// one marks it used and gets tokens; the others get invalid_grant and
	// revoke what it issued (the code has been presented twice).
	issued, err := tokens.RedeemAuthCode(code, storedAuthCode)
	if llmScopeRefused(c, err, clientID) {
		return
	}
	if errors.Is(err, services.ErrAuthCodeNotRedeemable) {
		log.Printf("Token endpoint: auth code for client %s was already redeemed or expired", clientID)
		a.revokeReusedAuthCode(c, tokens, code, clientID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Invalid or expired authorization code."})
		return
	}
	if err != nil {
		log.Printf("Token endpoint: failed to redeem auth code for client %s: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process authorization code."})
		return
	}
	a.reportSignIn(c, issued)
	writeIssuedTokens(c, issued)
}

// refreshOAuthToken answers the refresh_token grant for an authenticated
// client: the token must be the client's, its user active and its App
// still the user's and active. The token is rotated; one that was already
// used revokes its family, or, from Claude Code's sign-in client,
// is only refused.
func (a *API) refreshOAuthToken(c *gin.Context, tokens *services.OAuthTokenService, clientID, refreshToken string) {
	invalid := OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Invalid or expired refresh token."}
	rt, err := tokens.FindRefreshToken(refreshToken)
	if errors.Is(err, services.ErrRefreshTokenInvalid) {
		log.Printf("Token endpoint: unknown refresh token presented by client %s", clientID)
		c.JSON(http.StatusBadRequest, invalid)
		return
	}
	if err != nil {
		log.Printf("Token endpoint: refresh token lookup for client %s failed: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process refresh token."})
		return
	}
	// A refresh token is bound to the client it was issued to (RFC 6749
	// section 6). Another client presenting it gets invalid_grant; the
	// token is left as it was.
	if rt.ClientID != clientID {
		log.Printf("Token endpoint: refresh token of another client presented by client %s", clientID)
		c.JSON(http.StatusBadRequest, invalid)
		return
	}
	if user, err := a.service.GetUserByID(rt.UserID); err != nil || user.Disabled {
		log.Printf("Token endpoint: user %d of a refresh token is unavailable or disabled", rt.UserID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "Authorizing user is not active."})
		return
	}
	if status, oe := a.checkOAuthGrantApp(rt.AppID, rt.UserID, clientID); oe != nil {
		c.JSON(status, *oe)
		return
	}

	issued, err := tokens.Refresh(refreshToken, rt)
	if llmScopeRefused(c, err, clientID) {
		return
	}
	switch {
	case errors.Is(err, services.ErrRefreshTokenRefused):
		log.Printf("Token endpoint: used refresh token presented again by client %s from %s and refused; token family %s of user %d stays",
			clientID, c.ClientIP(), rt.FamilyID, rt.UserID)
		// Audited once a token: a client may go on presenting it.
		if !errors.Is(err, services.ErrRefreshTokenRefusedAgain) {
			a.service.AuditTokenReuse(c.Request.Context(), services.TokenReuse{
				What: services.ReusedRefreshToken, Refused: true, PresentedBy: clientID, Token: rt, TokenRequest: tokenRequest(c)})
		}
		c.JSON(http.StatusBadRequest, invalid)
		return
	case errors.Is(err, services.ErrRefreshTokenReused):
		// Audited once: a token of a family that was revoked before, by the
		// first reuse or a sign-out, is only logged.
		if !errors.Is(err, services.ErrRefreshTokenRevoked) {
			a.reportTokenReuse(c, services.ReusedRefreshToken, clientID, rt)
		} else {
			log.Printf("Token endpoint: refresh token of token family %s, revoked before, presented by client %s", rt.FamilyID, clientID)
		}
		c.JSON(http.StatusBadRequest, invalid)
		return
	case errors.Is(err, services.ErrSignInEnded):
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "This sign-in has reached its maximum lifetime. Sign in again."})
		return
	case errors.Is(err, services.ErrRefreshTokenInvalid):
		log.Printf("Token endpoint: expired refresh token presented by client %s", clientID)
		c.JSON(http.StatusBadRequest, invalid)
		return
	case errors.Is(err, services.ErrRefreshProjectMembershipEnded):
		log.Printf("Token endpoint: refresh token of client %s is bound to a project user %d is no longer a member of; token family %s revoked", clientID, rt.UserID, rt.FamilyID)
		c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "You are no longer a member of the project this sign-in is bound to. Sign in again."})
		return
	case err != nil:
		log.Printf("Token endpoint: refresh for client %s failed: %v", clientID, err)
		c.JSON(http.StatusInternalServerError, OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to process refresh token."})
		return
	}
	writeIssuedTokens(c, issued)
}

// llmScopeRefused answers invalid_scope, and reports true, when a grant
// was refused the llm scope (services.CheckLLMScope: only a sign-in
// client's token may hold it).
func llmScopeRefused(c *gin.Context, err error, clientID string) bool {
	if !errors.Is(err, services.ErrLLMScopeNotSignIn) {
		return false
	}
	log.Printf("Token endpoint: client %s is not a sign-in client and was refused the llm scope", clientID)
	c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_scope", ErrorDescription: "Scope llm is issued only to the sign-in clients of coding agents."})
	return true
}

// checkOAuthGrantApp checks the App a grant is bound to: it must be set,
// owned by userID, active, and have an active credential. A failure is
// returned as the response to send.
func (a *API) checkOAuthGrantApp(appID *uint, userID uint, clientID string) (int, *OAuthErrorResponse) {
	if appID == nil {
		log.Printf("Token endpoint: No app selected for client %s", clientID)
		return http.StatusBadRequest, &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "No app selected for OAuth access."}
	}
	appModel := &models.App{}
	if err := appModel.Get(a.config.DB, *appID); err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			log.Printf("Token endpoint: app %d of client %s no longer exists", *appID, clientID)
			return http.StatusBadRequest, &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "The selected app no longer exists."}
		}
		log.Printf("Token endpoint: Failed to fetch app %d: %v", *appID, err)
		return http.StatusInternalServerError, &OAuthErrorResponse{Error: "server_error", ErrorDescription: "Failed to retrieve the selected app."}
	}
	if !appModel.OwnedBy(userID) {
		log.Printf("Token endpoint: App %d ownership mismatch for user %d", *appID, userID)
		return http.StatusBadRequest, &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "App ownership mismatch."}
	}
	if !appModel.IsActive {
		log.Printf("Token endpoint: App %d is inactive", *appID)
		return http.StatusBadRequest, &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "The selected app is inactive."}
	}
	if !appModel.Credential.Active {
		log.Printf("Token endpoint: App %d has inactive credentials", *appID)
		return http.StatusBadRequest, &OAuthErrorResponse{Error: "invalid_grant", ErrorDescription: "App credentials are inactive."}
	}
	return 0, nil
}

// refuseGrantType answers a grant that the token endpoint does not offer.
func refuseGrantType(c *gin.Context) {
	c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "unsupported_grant_type", ErrorDescription: "grant_type must be 'authorization_code' or 'refresh_token'"})
}

// revokeReusedAuthCode revokes the token family of a code presented again
// after it was redeemed. A failure is logged: the request is refused
// either way.
func (a *API) revokeReusedAuthCode(c *gin.Context, tokens *services.OAuthTokenService, code, clientID string) {
	rt, revoked, err := tokens.RevokeReusedAuthCode(code)
	if err != nil {
		log.Printf("Token endpoint: revoking the tokens of a reused auth code (client %s) failed: %v", clientID, err)
		return
	}
	switch {
	case revoked:
		a.reportTokenReuse(c, services.ReusedAuthCode, clientID, rt)
	case rt != nil:
		log.Printf("Token endpoint: used authorization code of token family %s, revoked before, presented by client %s", rt.FamilyID, clientID)
	}
}

// reportTokenReuse logs, and records in the audit trail, that a used
// refresh token or authorization code came back and its token family was
// revoked: another party may hold a copy. rt is a token of the family. The
// credential itself is never written anywhere.
func (a *API) reportTokenReuse(c *gin.Context, what, presentedBy string, rt *models.RefreshToken) {
	log.Printf("Token endpoint: used %s presented again by client %s from %s; token family %s of user %d (client %s, agent type %q) revoked",
		what, presentedBy, c.ClientIP(), rt.FamilyID, rt.UserID, rt.ClientID, rt.AgentType)
	a.service.AuditTokenReuse(c.Request.Context(), services.TokenReuse{
		What: what, PresentedBy: presentedBy, Token: rt, TokenRequest: tokenRequest(c)})
}

// reportSignIn logs, and records in the audit trail, which earlier sign-ins the
// new one revoked, or left alone because it replaces one.
func (a *API) reportSignIn(c *gin.Context, issued *services.IssuedTokens) {
	for _, e := range issued.EndedSignIns {
		log.Printf("Token endpoint: user %d signed in again with client %s soon after a used refresh token of token family %s was refused; that family is revoked",
			e.Token.UserID, e.Token.ClientID, e.Token.FamilyID)
		a.service.AuditEndedSignIn(c.Request.Context(), e, tokenRequest(c))
	}
	for _, k := range issued.KeptSignIns {
		log.Printf("Token endpoint: user %d signed in again with client %s soon after a used refresh token of token family %s was refused; that family stays, the new one replaces family %s",
			k.Token.UserID, k.Token.ClientID, k.Token.FamilyID, k.Replaces)
		a.service.AuditKeptSignIn(c.Request.Context(), k, tokenRequest(c))
	}
}

func tokenRequest(c *gin.Context) services.TokenRequest {
	return services.TokenRequest{IP: c.ClientIP(), UserAgent: c.Request.UserAgent(), Path: c.Request.URL.Path, Route: c.FullPath()}
}

// writeIssuedTokens sends the token response. It never carries the App's
// key: the access token is a token of its own, valid for MCP tool routes.
func writeIssuedTokens(c *gin.Context, issued *services.IssuedTokens) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.JSON(http.StatusOK, AccessTokenResponse{
		AccessToken:  issued.AccessToken,
		TokenType:    "Bearer",
		ExpiresIn:    int(issued.ExpiresIn / time.Second),
		RefreshToken: issued.RefreshToken,
		Scope:        issued.Scope,
		User:         issued.User,
	})
}

// invalidClient answers a failed client authentication at the token
// endpoint: 401 invalid_client, with a WWW-Authenticate challenge for the
// Basic scheme when the client authenticated with an Authorization: Basic
// header, as RFC 6749 section 5.2 requires.
// oauthClientCredentials reads the client's credentials: clientID and
// clientSecret as posted, or client_secret_basic (RFC 6749 section 2.3.1:
// the ID and secret, each form-urlencoded, in an Authorization: Basic
// header). A client uses one authentication method per request. It answers
// the request and reports false for credentials that do not parse or mix
// methods.
//
// A client_assertion (RFC 7523 section 2.2, private_key_jwt) is returned in
// place of the secret, with authMethod private_key_jwt; without a
// client_id, the client is the assertion's (unverified) sub, which
// authenticateOAuthClient then verifies against that client's own keys.
func oauthClientCredentials(c *gin.Context, clientID, clientSecret string) (string, string, string, bool) {
	authMethod := "none"
	if assertionType, assertion := c.PostForm("client_assertion_type"), c.PostForm("client_assertion"); assertionType != "" || assertion != "" {
		if assertionType != oauthcimd.ClientAssertionType || assertion == "" {
			invalidClient(c, "client_assertion_type must be "+oauthcimd.ClientAssertionType+", with a client_assertion.")
			return "", "", "", false
		}
		if len(assertion) > oauthcimd.MaxAssertionLength {
			invalidClient(c, "Client authentication failed (the client assertion is too long).")
			return "", "", "", false
		}
		if clientSecret != "" || strings.HasPrefix(strings.ToLower(c.GetHeader("Authorization")), "basic ") {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Use one client authentication method: a client assertion or a client secret, not both."})
			return "", "", "", false
		}
		if clientID == "" {
			sub, ok := oauthcimd.UnverifiedSubject(assertion)
			if !ok {
				invalidClient(c, "Client authentication failed (malformed client assertion).")
				return "", "", "", false
			}
			clientID = sub
		}
		return clientID, assertion, oauthcimd.AuthMethodPrivateKeyJWT, true
	}
	if basicID, basicSecret, ok, err := clientSecretBasic(c.Request); err != nil {
		invalidClient(c, "Malformed Basic client credentials.")
		return "", "", "", false
	} else if ok {
		if clientSecret != "" {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Use either client_secret_basic or client_secret_post, not both."})
			return "", "", "", false
		}
		if clientID != "" && clientID != basicID {
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "client_id does not match the Basic client credentials."})
			return "", "", "", false
		}
		clientID, clientSecret = basicID, basicSecret
		authMethod = "client_secret_basic"
	} else if clientSecret != "" {
		authMethod = "client_secret_post"
	}
	return clientID, clientSecret, authMethod, true
}

// authenticateOAuthClient authenticates a client at the token and device
// authorization endpoints (where names the endpoint in the log). It answers
// the request and reports false when the client is unknown or fails.
func (a *API) authenticateOAuthClient(c *gin.Context, where, clientID, clientSecret, authMethod string) (*models.OAuthClient, bool) {
	oauthClientService := services.NewOAuthClientService(a.config.DB)
	client, err := oauthClientService.GetClient(clientID)
	if err != nil {
		log.Printf("%s: Client not found %s: %v", where, clientID, err)
		invalidClient(c, "Client authentication failed.")
		return nil, false
	}

	// A private_key_jwt client authenticates with an assertion and nothing
	// else, and only it may send one. It has no secret, so the public
	// client path below must never see it. Code older than this check
	// lets one through with empty Basic credentials, which is why its
	// schema change raises the minimum reader (models/schema_version.go).
	pkJWT := authMethod == oauthcimd.AuthMethodPrivateKeyJWT
	if pkJWT != (client.TokenEndpointAuthMethod == oauthcimd.AuthMethodPrivateKeyJWT) {
		log.Printf(where+": client %s authenticated with %s, registered %s", clientID, authMethod, client.TokenEndpointAuthMethod)
		invalidClient(c, "Client authentication failed (the client must use its registered token_endpoint_auth_method).")
		return nil, false
	}
	if pkJWT {
		if !a.verifyClientAssertion(c, where, client, clientSecret) {
			return nil, false
		}
		return client, true
	}

	// A public client (registered with none) never authenticates with a
	// secret, and a confidential one always does, by either secret method:
	// clients such as the MCP TypeScript SDK send Basic whatever they
	// registered, because the metadata lists client_secret_basic
	// (midsommar-clean-vhgj.184). One registered before 2.4 has no method
	// stored and keeps the earlier behavior.
	if client.TokenEndpointAuthMethod != "" && (authMethod == "none") != (client.TokenEndpointAuthMethod == "none") {
		log.Printf(where+": client %s authenticated with %s, registered %s", clientID, authMethod, client.TokenEndpointAuthMethod)
		invalidClient(c, "Client authentication failed (the client must use its registered token_endpoint_auth_method).")
		return nil, false
	}

	// Check if this is a public client (no client secret required)
	if oauthClientService.IsPublicClient(client) {
		// Public client - no client secret required, but we still rely on PKCE
		if clientSecret != "" {
			log.Printf(where+": Public client %s provided unexpected client secret", clientID)
			c.JSON(http.StatusBadRequest, OAuthErrorResponse{Error: "invalid_request", ErrorDescription: "Public clients should not provide client_secret."})
			return nil, false
		}
	} else {
		// Confidential client - client secret is required
		if clientSecret == "" {
			log.Printf(where+": Client secret not provided by client %s", clientID)
			invalidClient(c, "Client authentication failed (missing secret).")
			return nil, false
		}
		validSecret, err_validate := oauthClientService.ValidateClientSecret(client, clientSecret)
		if err_validate != nil {
			log.Printf(where+": Error validating client secret for %s: %v", clientID, err_validate)
			invalidClient(c, "Client authentication failed.")
			return nil, false
		}
		if !validSecret {
			log.Printf(where+": Invalid client secret for %s", clientID)
			invalidClient(c, "Client authentication failed (invalid secret).")
			return nil, false
		}
	}

	return client, true
}

func invalidClient(c *gin.Context, description string) {
	if strings.HasPrefix(strings.ToLower(c.GetHeader("Authorization")), "basic ") {
		c.Header("WWW-Authenticate", `Basic realm="oauth", charset="UTF-8"`)
	}
	c.JSON(http.StatusUnauthorized, OAuthErrorResponse{Error: "invalid_client", ErrorDescription: description})
}

// clientSecretBasic reads client_secret_basic credentials from an
// Authorization: Basic header. ok is false when there is no Basic header;
// err is set when there is one that cannot be decoded.
func clientSecretBasic(r *http.Request) (clientID, secret string, ok bool, err error) {
	rawID, rawSecret, present := r.BasicAuth()
	if !present {
		if strings.HasPrefix(strings.ToLower(r.Header.Get("Authorization")), "basic ") {
			return "", "", false, errors.New("malformed Basic credentials")
		}
		return "", "", false, nil
	}
	if clientID, err = url.QueryUnescape(rawID); err != nil {
		return "", "", false, err
	}
	if secret, err = url.QueryUnescape(rawSecret); err != nil {
		return "", "", false, err
	}
	if clientID == "" {
		return "", "", false, errors.New("empty client ID in Basic credentials")
	}
	return clientID, secret, true, nil
}

// OAuthErrorResponse defines the structure for OAuth 2.0 error responses.
type OAuthErrorResponse struct {
	Error            string `json:"error"`
	ErrorDescription string `json:"error_description,omitempty"`
	ErrorURI         string `json:"error_uri,omitempty"`
}

// AccessTokenResponse defines the structure for successful token responses.
type AccessTokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"` // In seconds
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	// User is only for the sign-in of a coding agent: an ID that is the same for
	// every sign-in of one user, and does not say who that is.
	User string `json:"user,omitempty"`
}

// OAuthServerMetadata defines the structure for the AS metadata response.
type OAuthServerMetadata struct {
	Issuer                                string   `json:"issuer"`
	AuthorizationEndpoint                 string   `json:"authorization_endpoint"`
	TokenEndpoint                         string   `json:"token_endpoint"`
	RegistrationEndpoint                  string   `json:"registration_endpoint,omitempty"`
	ScopesSupported                       []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported                []string `json:"response_types_supported"`
	GrantTypesSupported                   []string `json:"grant_types_supported,omitempty"`
	TokenEndpointAuthMethodsSupported     []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	CodeChallengeMethodsSupported         []string `json:"code_challenge_methods_supported,omitempty"`
	IntrospectionEndpoint                 string   `json:"introspection_endpoint,omitempty"`
	RevocationEndpoint                    string   `json:"revocation_endpoint,omitempty"`
	RevocationEndpointAuthMethods         []string `json:"revocation_endpoint_auth_methods_supported,omitempty"`
	DeviceAuthorizationEndpoint           string   `json:"device_authorization_endpoint,omitempty"`
	PushedAuthorizationRequestEndpoint    string   `json:"pushed_authorization_request_endpoint,omitempty"`
	RequirePushedAuthorizationRequests    bool     `json:"require_pushed_authorization_requests,omitempty"`
	TlsClientCertificateBoundAccessTokens bool     `json:"tls_client_certificate_bound_access_tokens,omitempty"`
	RequestURIParameterSupported          bool     `json:"request_uri_parameter_supported,omitempty"`
	RequestParameterSupported             bool     `json:"request_parameter_supported,omitempty"`
	ServiceDocumentation                  string   `json:"service_documentation,omitempty"`
	UILocalesSupported                    []string `json:"ui_locales_supported,omitempty"`
	OpPolicyURI                           string   `json:"op_policy_uri,omitempty"`
	OpTosURI                              string   `json:"op_tos_uri,omitempty"`
	JwksURI                               string   `json:"jwks_uri,omitempty"`
	// ClientIDMetadataDocumentSupported says an https client_id names a
	// Client ID Metadata Document (MCP authorization 2026-07-28).
	ClientIDMetadataDocumentSupported bool `json:"client_id_metadata_document_supported,omitempty"`
	// The JWS algorithms a private_key_jwt client assertion may use at the
	// token and revocation endpoints (RFC 8414); set with private_key_jwt.
	TokenEndpointAuthSigningAlgValuesSupported      []string `json:"token_endpoint_auth_signing_alg_values_supported,omitempty"`
	RevocationEndpointAuthSigningAlgValuesSupported []string `json:"revocation_endpoint_auth_signing_alg_values_supported,omitempty"`
	// AuthorizationGrantProfilesSupported lists what the jwt-bearer grant
	// accepts beside an ID-JAG: the WAG profile (tokenauthpkg.WAGProfile)
	// while an enabled issuer accepts WAGs.
	AuthorizationGrantProfilesSupported []string `json:"authorization_grant_profiles_supported,omitempty"`
}

// @Summary OAuth Authorization Server Metadata
// @Description Provides metadata about the OAuth authorization server.
// @Tags oauth
// @Produce json
// @Success 200 {object} OAuthServerMetadata
// @Router /.well-known/oauth-authorization-server [get]
func (a *API) handleOAuthMetadata(c *gin.Context) {
	// Apply CORS policy (wildcard unless CORS_ALLOWED_ORIGINS is configured)
	corsutil.SetCORSHeaders(c.Writer.Header(), c.GetHeader("Origin"), "GET, OPTIONS")

	// Handle preflight requests
	if c.Request.Method == "OPTIONS" {
		c.Status(http.StatusOK)
		return
	}

	appConf := config.Get("")
	if _, err := url.Parse(appConf.AuthServerURL); err != nil {
		log.Printf("Error parsing AuthServerURL '%s': %v", appConf.AuthServerURL, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "server_configuration_error", "error_description": "Invalid authorization server URL configured."})
		return
	}

	// The endpoints are the issuer's origin plus the base path Studio is
	// served under; a path in the issuer URL alone does not move them (as in
	// v2.2.0).
	resolve := func(p string) string {
		u, _ := a.publicURL(appConf.AuthServerURL, p)
		return u.String()
	}

	metadata := OAuthServerMetadata{
		Issuer:                            appConf.AuthServerURL,
		AuthorizationEndpoint:             resolve("/oauth/authorize"),
		TokenEndpoint:                     resolve("/oauth/token"),
		RegistrationEndpoint:              resolve("/oauth/register_client"),
		ScopesSupported:                   oauthscope.Advertised,
		ResponseTypesSupported:            []string{"code"},
		GrantTypesSupported:               []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethodsSupported: []string{"client_secret_post", "client_secret_basic", "none"},
		CodeChallengeMethodsSupported:     []string{"S256"},
		ClientIDMetadataDocumentSupported: true,
		RevocationEndpoint:                resolve("/oauth/revoke"),
		RevocationEndpointAuthMethods:     []string{"client_secret_post", "client_secret_basic", "none"},
	}
	// private_key_jwt (metadata document clients) needs the Enterprise
	// verifier; the token and revocation endpoints both accept it.
	if v := oauthcimd.ClientAssertionVerifierOf(); v != nil {
		algs := v.SigningAlgorithms()
		metadata.TokenEndpointAuthMethodsSupported = append(metadata.TokenEndpointAuthMethodsSupported, oauthcimd.AuthMethodPrivateKeyJWT)
		metadata.RevocationEndpointAuthMethods = append(metadata.RevocationEndpointAuthMethods, oauthcimd.AuthMethodPrivateKeyJWT)
		metadata.TokenEndpointAuthSigningAlgValuesSupported = algs
		metadata.RevocationEndpointAuthSigningAlgValuesSupported = algs
	}
	if deviceGrantAvailable() {
		metadata.DeviceAuthorizationEndpoint = resolve("/oauth/device_authorization")
		metadata.GrantTypesSupported = append(metadata.GrantTypesSupported, services.DeviceCodeGrantType)
	}
	if a.idjagValidator() != nil {
		metadata.GrantTypesSupported = append(metadata.GrantTypesSupported, tokenauthpkg.JWTBearerGrantType)
	}
	if offered, err := a.wagOffered(); err != nil {
		log.Printf("OAuth metadata: whether an issuer accepts workload authorization grants could not be read: %v", err)
	} else if offered {
		metadata.AuthorizationGrantProfilesSupported = []string{tokenauthpkg.WAGProfile}
		if !slices.Contains(metadata.GrantTypesSupported, tokenauthpkg.JWTBearerGrantType) {
			metadata.GrantTypesSupported = append(metadata.GrantTypesSupported, tokenauthpkg.JWTBearerGrantType)
		}
	}
	c.JSON(http.StatusOK, metadata)
}

// Need to import "errors", "log", "net/url", "time", "github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
// and "strings"
// and "github.com/TykTechnologies/midsommar/v2/services"
