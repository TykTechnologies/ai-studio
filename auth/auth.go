package auth

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/TykTechnologies/midsommar/v2/helpers"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/dbhold"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/entitlements"
	"github.com/TykTechnologies/midsommar/v2/templates"
	"github.com/gin-gonic/gin"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

type Config struct {
	DB           *gorm.DB
	Service      services.ServiceInterface
	CookieName   string
	CookieSecure bool

	CookieDomain     string
	// CookiePath scopes the session cookie; empty means "/". Set it to the
	// base path when Studio is served under one.
	CookiePath       string
	ResetTokenExpiry time.Duration
	SessionDuration  time.Duration
	FrontendURL      string

	CookieHTTPOnly         bool
	CookieSameSite         http.SameSite
	RegistrationAllowed    bool
	AdminEmail             string
	TestMode               bool
	AllowedRegisterDomains []string
	TIBAPISecret           string
	TIBEnabled             bool
	OCIConfig              interface{} // Holds OCI configuration for plugin security

	// AllowSSOUserAPIKeys permits issuing API keys to SSO-provisioned
	// users; SSOAPIKeyLiveness rejects such a key once the user has gone
	// that long without an SSO login (0 = no limit). See config.Config.
	AllowSSOUserAPIKeys bool
	SSOAPIKeyLiveness   time.Duration
	// APIKeyTouchInterval throttles the api_key_last_used_at stamp (zero
	// means the default); SyncAPIKeyTouch stamps on every request, on the
	// request goroutine, which is what tests on a shared SQLite DB need.
	APIKeyTouchInterval time.Duration
	SyncAPIKeyTouch     bool

	// HostAuth authenticates requests for a host application Studio is
	// embedded in. When set it is asked first on every request, and the
	// identity it returns is turned into a Studio user by
	// ProvisionHostUser. Studio's own password login, registration and SSO
	// are then switched off (see LocalAccountsEnabled).
	HostAuth          Authenticator
	ProvisionHostUser func(services.HostIdentity) (*models.User, error)
	// HostLoginURL and HostLogoutURL are where the console sends a user to
	// sign in or out when the host authenticates. The console fills in a
	// "{return_to}" placeholder in HostLoginURL (see studio.Options.LoginURL).
	HostLoginURL  string
	HostLogoutURL string

	// CSRF, when set, replaces Studio's own CSRF protection for
	// cookie-authenticated requests: a host application can apply its own.
	// It must call the handler it wraps only for requests that pass.
	// CSRFTokenHeader and CSRFTokenURL tell the console which header carries
	// the token and where to fetch it (defaults: X-CSRF-Token and Studio's
	// /csrf-token).
	CSRF            func(http.Handler) http.Handler
	CSRFTokenHeader string
	CSRFTokenURL    string

	// Chromeless tells the console to leave out its own top bar and
	// navigation drawers, because the host application draws them.
	Chromeless bool
}

// Authenticator authenticates a request on behalf of a host application.
// It returns the user the host has signed in, or nil (and no error) when the
// request carries no host identity, in which case Studio's own API keys may
// still authenticate it. An error rejects the request.
type Authenticator interface {
	Authenticate(r *http.Request) (*services.HostIdentity, error)
}

// LocalAccountsEnabled reports whether Studio manages sign-in itself
// (passwords, registration, SSO), which it does unless a host authenticates.
func (c *Config) LocalAccountsEnabled() bool {
	return c.HostAuth == nil
}

// defaultAPIKeyTouchInterval keeps the last-used stamp to one write per
// user per interval rather than one per request.
const defaultAPIKeyTouchInterval = 5 * time.Minute

// Context key under which the middleware records how the request was
// authenticated, so downstream consumers (the audit trail) can tell a
// browser session from an API key. Defined on models so packages that
// cannot import auth can read it.
const (
	AuthMethodKey     = models.AuthMethodContextKey
	AuthMethodSession = models.AuthMethodSession
	AuthMethodAPIKey  = models.AuthMethodAPIKey
	AuthMethodHost    = models.AuthMethodHost
)

// Ensure AuthService implements models.EmailSender
var _ models.EmailSender = (*AuthService)(nil)

type AuthService struct {
	Config              *Config
	DB                  *gorm.DB
	Service             services.ServiceInterface
	TokenStore          map[string]*models.User
	MailService         *notifications.MailService // Exported for testing
	NotificationService *services.NotificationService

	// apiKeyTouched holds the last time each user's key-use stamp was
	// written (user ID → time.Time), see touchAPIKey.
	apiKeyTouched sync.Map
}

func NewAuthService(config *Config, mailService *notifications.MailService, service services.ServiceInterface, notificationService *services.NotificationService) *AuthService {
	return &AuthService{
		Config:              config,
		MailService:         mailService,
		Service:             service,
		NotificationService: notificationService,
	}
}

// ErrServiceAccountSession refuses an interactive session for a service
// account, whichever path (password, SSO, host, OAuth) asked for it: its
// API key is its only way in.
var ErrServiceAccountSession = errors.New("service accounts cannot sign in interactively")

func (a *AuthService) SetUserSession(c *gin.Context, user *models.User) error {
	if user.IsServiceAccount() {
		return ErrServiceAccountSession
	}
	token, err := a.generateToken()
	if err != nil {
		return err
	}

	sessionDuration := a.Config.SessionDuration
	if sessionDuration == 0 {
		sessionDuration = 6 * time.Hour // Default fallback
	}
	expirationTime := time.Now().Add(sessionDuration)
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     a.Config.CookieName,
		Value:    token,
		Expires:  expirationTime,
		Secure:   a.Config.CookieSecure,
		HttpOnly: a.Config.CookieHTTPOnly,
		SameSite: a.Config.CookieSameSite,
		Path:     a.cookiePath(),
		Domain:   a.Config.CookieDomain,
	})

	user.SessionToken = token
	// The session ends server-side at the same time as the cookie (C-M1):
	// a cookie kept past its expiry, or copied elsewhere, stops working.
	user.SessionExpiresAt = &expirationTime
	if err := user.Update(a.Config.DB); err != nil {
		return err
	}

	// Project invites sent to the user's email before they had an account
	// (or before Studio trusted the address) reach them at sign-in.
	if m, ok := a.Config.Service.(projectInviteMatcher); ok {
		m.MatchProjectInvites(user)
	}

	c.Set("user", user)
	return nil
}

// projectInviteMatcher is the slice of *services.Service that attaches
// pending email invites at sign-in (not on ServiceInterface: test doubles
// need not implement it).
type projectInviteMatcher interface {
	MatchProjectInvites(user *models.User)
}

func (a *AuthService) Login(c *gin.Context, email, password string) error {
	user, err := a.Config.Service.AuthenticateUser(email, password)
	if err != nil {
		switch {
		case errors.Is(err, services.EmailNotVerifiedError):
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Email unverified, please verify email or contact your administrator"})
		case errors.Is(err, services.UserDisabledError):
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Account disabled, contact your administrator"})
		case dbhold.IsUnavailable(err):
			// The database could not be read (a failover): not a wrong
			// password, so not a 401.
			helpers.SendDatabaseUnavailable(c)
			c.Abort()
			return fmt.Errorf("database unavailable: %w", err)
		default:
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Invalid email or password"})
		}
		return fmt.Errorf("unauthorized: %w", err)
	}

	// SetUserSession saves the whole struct, which persists the stamp.
	user.StampLogin(models.LoginMethodPassword)
	if err := a.SetUserSession(c, user); err != nil {
		if dbhold.IsUnavailable(err) && !c.Writer.Written() {
			helpers.SendDatabaseUnavailable(c)
			c.Abort()
		}
		return err
	}
	return nil
}

// databaseUnavailableKey marks, on the request, that looking up its
// credentials failed because the database could not be used, so the
// request is answered 503 database_unavailable rather than 401.
const databaseUnavailableKey = "auth_database_unavailable"

func noteLookupError(c *gin.Context, err error) {
	if dbhold.IsUnavailable(err) {
		c.Set(databaseUnavailableKey, true)
	}
}

func (a *AuthService) GetAuthenticatedUser(c *gin.Context) *models.User {
	// A host application Studio is embedded in has the first say.
	if a.Config.HostAuth != nil {
		if user, decided := a.hostUser(c); decided {
			return user
		}
	}

	// Try to get auth from cookie first
	cookie, err := c.Cookie(a.Config.CookieName)
	if err == nil && cookie != "" {
		// Cookie exists, validate it
		user := &models.User{}
		err := a.Config.DB.Where("session_token = ? AND session_expires_at > ?", cookie, time.Now()).First(user).Error
		// A service account's session token (one minted by an older
		// build, say) is not honored.
		if err == nil && !user.Disabled && !user.IsServiceAccount() {
			c.Set(AuthMethodKey, AuthMethodSession)
			return user
		}
		noteLookupError(c, err)
	}

	// A key in the URL ends up in access logs, browser history and
	// Referer headers, so ?token= is only read on the SSE streams an
	// EventSource opens, which cannot send headers (C-L6).
	if token := c.Query("token"); token != "" && QueryTokenAllowed(c) {
		if user := a.userForAPIKey(c, token); user != nil {
			c.Set(AuthMethodKey, AuthMethodAPIKey)
			return user
		}
	}

	// Try to get token from Authorization header
	authHeader := c.Request.Header.Get("Authorization")
	if authHeader != "" {
		parts := strings.Split(authHeader, " ")
		if len(parts) == 2 && parts[1] != "" {
			if user := a.userForAPIKey(c, parts[1]); user != nil {
				c.Set(AuthMethodKey, AuthMethodAPIKey)
				return user
			}
		}
	}

	return nil
}

// QueryTokenAllowed reports whether the request may authenticate with
// ?token=: a GET to the chat stream (/common/chat/:chat_id) or an agent
// stream (/common/agents/:id/stream and the admin API's
// .../agents/:id/stream). Every other route takes the key in the
// Authorization header.
func QueryTokenAllowed(c *gin.Context) bool {
	if c.Request.Method != http.MethodGet {
		return false
	}
	p := c.FullPath()
	return p == "/common/chat/:chat_id" || strings.HasSuffix(p, "/agents/:id/stream")
}

// hostRefusalKey holds, on the request, a licence limit refusal of the
// host's identity (see hostUser).
const hostRefusalKey = "host_identity_refusal"

// hostUser asks the host authenticator about the request. decided is false
// when the host has no identity for it, leaving Studio's own credentials to
// decide; otherwise user is the provisioned user, or nil when the host
// rejected the request or the identity could not be provisioned.
func (a *AuthService) hostUser(c *gin.Context) (user *models.User, decided bool) {
	identity, err := a.Config.HostAuth.Authenticate(c.Request)
	if err != nil {
		slog.Info("Host authentication rejected the request", "error", err)
		return nil, true
	}
	if identity == nil {
		return nil, false
	}
	if a.Config.ProvisionHostUser == nil {
		slog.Error("Host authentication is configured without ProvisionHostUser")
		return nil, true
	}
	user, err = a.Config.ProvisionHostUser(*identity)
	if err != nil {
		slog.Warn("Host identity could not be provisioned", "error", err)
		// A licence limit refusal (a host-granted admin over the licensed
		// seats) is answered with its message, so the host can show it.
		if _, exceeded := entitlements.AsExceeded(err); exceeded {
			c.Set(hostRefusalKey, err)
		}
		return nil, true
	}
	c.Set(AuthMethodKey, AuthMethodHost)
	return user, true
}

// userForAPIKey resolves an API key to a usable account: the key must
// exist, the address must be verified, the account must not be disabled
// and, for SSO-provisioned users, the key is only honoured while the user
// keeps signing in through the identity provider (SSOAPIKeyLiveness).
// Successful use is stamped on the user, throttled per APIKeyTouchInterval.
func (a *AuthService) userForAPIKey(c *gin.Context, apiKey string) *models.User {
	user, err := a.Config.Service.GetUserByAPIKey(apiKey)
	if err != nil || user == nil {
		noteLookupError(c, err)
		return nil
	}
	if !user.EmailVerified || user.Disabled {
		return nil
	}
	if !a.ssoKeyAlive(user) {
		slog.Warn("API key rejected: SSO user has not signed in within the liveness window",
			"user_id", user.ID, "liveness", a.Config.SSOAPIKeyLiveness)
		return nil
	}
	a.touchAPIKey(user.ID)
	return user
}

// ssoKeyAlive applies the liveness window to externally managed users (SSO
// or host provisioned). A user who has never signed in through the external
// system, or whose last interactive login was by password, has no proof of
// standing with it and is rejected.
func (a *AuthService) ssoKeyAlive(user *models.User) bool {
	window := a.Config.SSOAPIKeyLiveness
	if window <= 0 || !user.IsExternallyManaged() {
		return true
	}
	if user.LastLoginAt == nil || user.LastLoginMethod != user.ExternalLoginMethod() {
		return false
	}
	return time.Since(*user.LastLoginAt) <= window
}

// touchAPIKey records key use at most once per interval per user, off the
// request path. The interval defaults to five minutes.
func (a *AuthService) touchAPIKey(userID uint) {
	// Test harnesses share an in-memory SQLite DB per test; a goroutine
	// outliving the test would write into the next test's database.
	if a.Config.SyncAPIKeyTouch || a.Config.TestMode {
		if err := models.TouchAPIKeyUse(a.Config.DB, userID); err != nil {
			slog.Warn("Failed to stamp API key use", "user_id", userID, "error", err)
		}
		return
	}
	interval := a.Config.APIKeyTouchInterval
	if interval <= 0 {
		interval = defaultAPIKeyTouchInterval
	}
	now := time.Now()
	if last, ok := a.apiKeyTouched.Load(userID); ok && now.Sub(last.(time.Time)) < interval {
		return
	}
	a.apiKeyTouched.Store(userID, now)
	go func() {
		if err := models.TouchAPIKeyUse(a.Config.DB, userID); err != nil {
			slog.Warn("Failed to stamp API key use", "user_id", userID, "error", err)
		}
	}()
}

func (a *AuthService) AuthMiddleware() gin.HandlerFunc {
	return a.AuthMiddlewareOr(nil)
}

// AuthMiddlewareOr is AuthMiddleware for pages a browser opens: signedOut may
// answer a request without a sign-in itself, for example with a redirect to
// the login page, and reports whether it did. Otherwise the answer is the 401.
func (a *AuthService) AuthMiddlewareOr(signedOut func(c *gin.Context) bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		user := a.GetAuthenticatedUser(c)
		if user != nil {
			c.Set("user", user)
			c.Next()
			return
		}

		// In test mode, allow the request to proceed
		if a.Config.TestMode {
			c.Next()
			return
		}

		// The host's identity was refused by a licence limit: 409
		// QUOTA_EXCEEDED with the limit's message, as other refusals.
		if refusal, ok := c.Get(hostRefusalKey); ok {
			err, _ := refusal.(error)
			if ee, exceeded := entitlements.AsExceeded(err); exceeded {
				helpers.SendErrorResponse(c, ee.HTTPError())
				c.Abort()
				return
			}
		}

		// The credentials could not be looked up (a failover): 503, not 401.
		if _, unavailable := c.Get(databaseUnavailableKey); unavailable {
			helpers.SendDatabaseUnavailable(c)
			c.Abort()
			return
		}

		// No valid authentication found
		if signedOut != nil && signedOut(c) {
			c.Abort()
			return
		}
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
	}
}

func (a *AuthService) AdminOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.Config.TestMode {
			c.Next()
			return
		}
		u, ok := c.Get("user")
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		user := u.(*models.User)
		if !user.IsAdmin {
			slog.Error("user is not admin", "user", user.Name)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			c.Abort()
			return
		}

		c.Next()
	}
}

func (a *AuthService) SSOOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.Config.TestMode {
			c.Next()
			return
		}

		u, ok := c.Get("user")
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		user, ok := u.(*models.User)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
			return
		}

		if !user.AccessToSSOConfig {
			slog.Error("user is not allowed", "user", user.Name)
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Forbidden"})
			c.Abort()
			return
		}

		c.Next()
	}
}
// UserFromContext returns the user AuthMiddleware stored on the request.
// Prefer this over inline c.Get("user") type assertions.
func UserFromContext(c *gin.Context) (*models.User, bool) {
	v, ok := c.Get("user")
	if !ok {
		return nil, false
	}
	user, ok := v.(*models.User)
	return user, ok && user != nil
}

func (a *AuthService) LoadUserFromContext(c *gin.Context) (*models.User, error) {
	userInterface, exists := c.Get("user")
	if !exists {
		return nil, errors.New("user not found in context")
	}

	user, ok := userInterface.(*models.User)
	if !ok {
		return nil, errors.New("invalid user type in context")
	}

	return user, nil
}

func (a *AuthService) Logout(c *gin.Context) error {
	user, err := a.LoadUserFromContext(c)
	if err != nil {
		return err
	}

	user.SessionToken = ""
	user.SessionExpiresAt = nil
	if err := user.Update(a.Config.DB); err != nil {
		return err
	}

	// Expire Studio's own cookies only: the session, and the identity
	// broker's SSO session when there is one. Other cookies on the request
	// may belong to a host application Studio is embedded in.
	a.expireCookie(c, a.Config.CookieName, a.cookiePath())
	if _, err := c.Request.Cookie(ssoSessionCookie); err == nil {
		a.expireCookie(c, ssoSessionCookie, "/")
	}

	return nil
}

// ssoSessionCookie is the identity broker's session cookie (tothic.SessionName).
const ssoSessionCookie = "_gothic_session"

func (a *AuthService) expireCookie(c *gin.Context, name, path string) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     name,
		Value:    "",
		Expires:  time.Now().Add(-1 * time.Hour),
		MaxAge:   -1,
		Path:     path,
		Domain:   a.Config.CookieDomain,
		Secure:   a.Config.CookieSecure,
		HttpOnly: a.Config.CookieHTTPOnly,
		SameSite: a.Config.CookieSameSite,
	})
}

func (a *AuthService) cookiePath() string {
	if a.Config.CookiePath == "" {
		return "/"
	}
	return a.Config.CookiePath
}

// ErrUserDisabled is returned by the password-reset flow for a disabled
// account, so a user the IdP has switched off cannot mint a local password.
var ErrUserDisabled = errors.New("account is disabled")

func (a *AuthService) ResetPassword(email string) error {
	user := &models.User{}
	if err := user.GetByEmail(a.Config.DB, email); err != nil {
		return err
	}
	// A service account has no password to reset: answered exactly as an
	// unknown address is.
	if user.IsServiceAccount() {
		return gorm.ErrRecordNotFound
	}
	if user.Disabled {
		return ErrUserDisabled
	}

	resetToken, err := a.generateToken()
	if err != nil {
		return err
	}

	user.ResetToken = resetToken
	user.ResetTokenExpiry = time.Now().Add(a.Config.ResetTokenExpiry)

	if err := user.Update(a.Config.DB); err != nil {
		return err
	}

	resetLink := fmt.Sprintf("%s/reset-password?token=%s", a.Config.FrontendURL, resetToken)

	emailBody := ""
	tmpl, err := parseTemplate("reset.tmpl")
	if err != nil {
		emailBody = fmt.Sprintf("Click the following link to reset your password: %s", resetLink)
	} else {
		var buf bytes.Buffer
		err = tmpl.Execute(&buf, map[string]string{
			"ResetLink": resetLink,
			"Name":      user.Name,
		})
		if err != nil {
			emailBody = fmt.Sprintf("Click the following link to reset your password: %s", resetLink)
		} else {
			emailBody = buf.String()
		}
	}

	if err := a.SendEmail(user.Email, "Password Reset", emailBody); err != nil {
		return fmt.Errorf("failed to send password reset email: %w", err)
	}

	return nil
}

func (a *AuthService) ValidateResetToken(token string) (*models.User, error) {
	user := &models.User{}
	if err := a.Config.DB.Where("reset_token = ?", token).First(user).Error; err != nil {
		return nil, err
	}
	if user.IsServiceAccount() {
		return nil, gorm.ErrRecordNotFound
	}

	if time.Now().After(user.ResetTokenExpiry) {
		return nil, errors.New("reset token has expired")
	}
	if user.Disabled {
		return nil, ErrUserDisabled
	}

	return user, nil
}

func (a *AuthService) UpdatePassword(user *models.User, oldPassword, newPassword string) error {
	if oldPassword == newPassword {
		return errors.New("new password must be different from the old password")
	}

	if err := a.ValidatePasswordComplexity(newPassword); err != nil {
		return err
	}

	hashedPassword, err := models.HashPassword(newPassword)
	if err != nil {
		return err
	}

	// As every other password change: the old password's live session and
	// any pending reset token end with it (C-M1).
	if err := models.SetPasswordHash(a.Config.DB, user.ID, hashedPassword); err != nil {
		return err
	}
	user.Password = hashedPassword
	user.SessionToken = ""
	user.SessionExpiresAt = nil
	user.ResetToken = ""
	user.ResetTokenExpiry = time.Time{}
	return nil
}

// ValidatePasswordComplexity checks password against the password policy
// (DefaultPasswordPolicy). A failure is a *PasswordPolicyError naming the
// rules it broke.
func (a *AuthService) ValidatePasswordComplexity(password string) error {
	return ValidatePassword(password)
}

// entitlements returns the host's entitlements service. A ServiceInterface
// without one gets a fresh service over the database: in Enterprise that is
// the engine with no licence, which allows no seats (fail closed).
func (a *AuthService) entitlements() entitlements.Service {
	if p, ok := a.Config.Service.(interface{ EntitlementsService() entitlements.Service }); ok {
		return p.EntitlementsService()
	}
	return entitlements.NewService(entitlements.Deps{DB: a.Config.DB})
}

func (a *AuthService) Register(email, name, password string, showPortal, showChat bool) error {
	if !a.Config.RegistrationAllowed {
		return errors.New("registration is currently disabled")
	}

	if err := helpers.ValidateEmailDomain(email); err != nil {
		return err
	}

	existing, _ := a.Service.GetUserByEmail(email)
	if existing != nil {
		return errors.New("email already in use, please log in, verify emil, or reset password")
	}

	// Ensure default group exists
	defaultGroup, err := a.getDefaultGroup()
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			defaultGroup = &models.Group{
				Name: "Default",
			}
			if err := a.Config.DB.Create(defaultGroup).Error; err != nil {
				return fmt.Errorf("failed to create default group: %w", err)
			}
		} else {
			return fmt.Errorf("failed to get default group: %w", err)
		}
	}

	if defaultGroup == nil {
		defaultGroup = &models.Group{
			Name: "Default",
		}
		if err := a.Config.DB.Create(defaultGroup).Error; err != nil {
			return fmt.Errorf("failed to create default group: %w", err)
		}
	}

	if err := a.ValidatePasswordComplexity(password); err != nil {
		return err
	}

	hashedPassword, err := models.HashPassword(password)
	if err != nil {
		return err
	}

	// Check if this is the first user
	var count int64
	if err := a.Config.DB.Model(&models.User{}).Count(&count).Error; err != nil {
		return fmt.Errorf("failed to count users: %w", err)
	}

	user := models.NewUser()
	user.Email = email
	user.Name = name
	user.Password = hashedPassword
	user.ShowPortal = showPortal
	user.ShowChat = showChat

	if count == 0 {
		user.IsAdmin = true
		user.EmailVerified = true
		user.NotificationsEnabled = true
		user.AccessToSSOConfig = true
	}

	// Seats count from the first user on: without a licensed admin seat,
	// even the first registration (which is an admin) is refused.
	if err := a.entitlements().GuardUserChange(a.Config.DB, func(tx *gorm.DB) error { return user.Create(tx) }); err != nil {
		return err
	}

	defaultGroup, err = a.getDefaultGroup()
	if err != nil {
		return fmt.Errorf("failed to get default group: %w", err)
	}

	if err := a.Config.Service.AddUserToGroup(user.ID, defaultGroup.ID); err != nil {
		return fmt.Errorf("failed to add user to default group: %w", err)
	}

	if err := a.sendVerificationEmail(user); err != nil {
		return fmt.Errorf("failed to send verification email: %w", err)
	}

	if err := a.notifyAdmin(user); err != nil {
		// Log the error, but don't return it to prevent leaking information
		slog.Error("Failed to send admin notification:", "error", err)
	}

	return nil
}

func (a *AuthService) ResendVerificationEmail(email string) error {
	user := &models.User{}
	if err := user.GetByEmail(a.Config.DB, email); err != nil {
		return fmt.Errorf("failed to get user: %w", err)
	}
	if user.IsServiceAccount() {
		return fmt.Errorf("failed to get user: %w", gorm.ErrRecordNotFound)
	}

	if user.EmailVerified {
		return errors.New("email is already verified")
	}

	verificationToken, err := a.generateToken()
	if err != nil {
		return fmt.Errorf("failed to generate verification token: %w", err)
	}

	user.VerificationToken = verificationToken
	if err := user.Update(a.Config.DB); err != nil {
		return fmt.Errorf("failed to update user with new verification token: %w", err)
	}

	verificationLink := fmt.Sprintf("%s/auth/verify-email?token=%s", a.Config.FrontendURL, verificationToken)
	emailBody := fmt.Sprintf("Click the following link to verify your email: %s", verificationLink)

	if err := a.SendEmail(user.Email, "Email Verification", emailBody); err != nil {
		return fmt.Errorf("failed to send verification email: %w", err)
	}

	return nil
}

func (a *AuthService) VerifyEmail(token string) error {
	user := &models.User{}
	if err := a.Config.DB.Where("verification_token = ?", token).First(user).Error; err != nil {
		return fmt.Errorf("failed to find user with verification token: %w", err)
	}

	if user.EmailVerified {
		return errors.New("email is already verified")
	}

	user.EmailVerified = true
	user.VerificationToken = ""

	if err := user.Update(a.Config.DB); err != nil {
		return fmt.Errorf("failed to update user after email verification: %w", err)
	}

	return nil
}

func (a *AuthService) generateToken() (string, error) {
	b := make([]byte, 32)
	_, err := rand.Read(b)
	if err != nil {
		return "", err
	}
	return base64.URLEncoding.EncodeToString(b), nil
}

func (a *AuthService) getDefaultGroup() (*models.Group, error) {
	var group models.Group
	if err := a.Config.DB.Where("name LIKE ?", "%Default%").First(&group).Error; err != nil {
		return nil, err
	}

	return &group, nil
}

func (a *AuthService) sendVerificationEmail(user *models.User) error {
	verificationToken, err := a.generateToken()
	if err != nil {
		return err
	}

	user.VerificationToken = verificationToken
	if err := user.Update(a.Config.DB); err != nil {
		return err
	}

	verificationLink := fmt.Sprintf("%s/auth/verify-email?token=%s", a.Config.FrontendURL, verificationToken)
	emailBody := fmt.Sprintf("Click the following link to verify your email: %s", verificationLink)

	return a.SendEmail(user.Email, "Email Verification", emailBody)
}

func (a *AuthService) notifyAdmin(user *models.User) error {
	data := map[string]interface{}{
		"Name":  user.Name,
		"Email": user.Email,
	}

	notificationID := fmt.Sprintf("new_user_%d_%d", user.ID, time.Now().UnixNano())
	// The registering user is the actor, so the first administrator is not
	// notified about their own registration.
	return a.NotificationService.NotifyTemplate(notificationID, "New User Registration on AI Portal", "admin-notify.tmpl", data, models.NotifyAdmins, services.NotifyOptions{
		Type:    "user",
		Link:    fmt.Sprintf("/admin/users/%d", user.ID),
		ActorID: user.ID,
		Summary: fmt.Sprintf("%s (%s) registered on the portal.", user.Name, user.Email),
	})
}

func (a *AuthService) SendEmail(to, subject, body string) error {
	return a.MailService.SendEmail(to, subject, body)
}

// parseTemplate parses a named email template (see templates.Read).
func parseTemplate(name string) (*template.Template, error) {
	text, err := templates.Read(name)
	if err != nil {
		return nil, err
	}
	return template.New(name).Parse(string(text))
}
