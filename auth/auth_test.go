package auth_test

import (
	"errors"
	"strings"

	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/pwhash"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/studiodb"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func newMockMailService() *notifications.MailService {
	return notifications.NewTestMailService()
}

func setupTestDB(t *testing.T) *gorm.DB {
	// Clear signup domain filter for tests (allows any email domain)
	config.Get("").FilterSignupDomains = nil

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	assert.NoError(t, err)

	err = studiodb.Migrate(db)
	assert.NoError(t, err)

	return db
}

type AuthServiceTestSuite struct {
	suite.Suite
	authService *auth.AuthService
	db          *gorm.DB
	service     *services.Service
}

func (suite *AuthServiceTestSuite) SetupTest() {
	suite.db = setupTestDB(suite.T())
	suite.service = services.NewService(suite.db)
	notificationService := services.NewTestNotificationService(suite.db)
	config := auth.Config{
		DB:                  suite.db,
		Service:             suite.service,
		CookieName:          "session",
		CookieSecure:        true,
		CookieHTTPOnly:      true,
		CookieSameSite:      http.SameSiteStrictMode,
		ResetTokenExpiry:    time.Hour,
		FrontendURL:         "http://example.com",
		RegistrationAllowed: true,
		AdminEmail:          "admin@example.com",
		SyncAPIKeyTouch:     true, // no background writers against the per-test :memory: DB
	}
	mockMailService := newMockMailService()
	suite.authService = auth.NewAuthService(&config, mockMailService, suite.service, notificationService)
}

func (suite *AuthServiceTestSuite) TearDownTest() {
	sqlDB, err := suite.db.DB()
	if err == nil {
		sqlDB.Close()
	}
}

func TestAuthServiceSuite(t *testing.T) {
	suite.Run(t, new(AuthServiceTestSuite))
}

func (suite *AuthServiceTestSuite) TestLogin() {
	suite.Run("Successful login", func() {
		hashedPassword, _ := pwhash.Hash("password123")
		user := &models.User{Email: "test@example.com", Password: hashedPassword, EmailVerified: true}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("POST", "/login", nil)

		err = suite.authService.Login(c, "test@example.com", "password123")

		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), http.StatusOK, w.Code)
		assert.Contains(suite.T(), w.Header().Get("Set-Cookie"), "session=")
	})
	suite.Run("Failed login - invalid credentials", func() {
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("POST", "/login", nil)

		err := suite.authService.Login(c, "test@example.com", "wrongpassword")

		assert.Error(suite.T(), err)
		assert.Equal(suite.T(), http.StatusUnauthorized, w.Code)
		assert.Contains(suite.T(), err.Error(), "unauthorized")
		assert.Contains(suite.T(), w.Body.String(), "Invalid email or password")
	})
}

func (suite *AuthServiceTestSuite) TestLogout() {
	suite.Run("Successful logout", func() {
		user := &models.User{Email: "test@example.com", SessionToken: "valid_token"}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Set("user", user)
		c.Request, _ = http.NewRequest("POST", "/logout", nil)

		// Add some test cookies to the request
		c.Request.AddCookie(&http.Cookie{Name: "test_cookie1", Value: "value1"})
		c.Request.AddCookie(&http.Cookie{Name: "test_cookie2", Value: "value2"})
		c.Request.AddCookie(&http.Cookie{Name: suite.authService.Config.CookieName, Value: "session_value"})
		c.Request.AddCookie(&http.Cookie{Name: "_gothic_session", Value: "sso"})

		err = suite.authService.Logout(c)

		assert.NoError(suite.T(), err)

		// Only Studio's own cookies are expired: the others may belong to a
		// host application Studio is embedded in.
		cookies := w.Result().Cookies()
		expired := map[string]*http.Cookie{}
		for _, cookie := range cookies {
			assert.Equal(suite.T(), "", cookie.Value, "Cookie value should be empty")
			assert.True(suite.T(), cookie.Expires.Before(time.Now()), "Cookie should be expired")
			expired[cookie.Name] = cookie
		}
		assert.Contains(suite.T(), expired, suite.authService.Config.CookieName)
		assert.Contains(suite.T(), expired, "_gothic_session")
		assert.NotContains(suite.T(), expired, "test_cookie1")
		assert.NotContains(suite.T(), expired, "test_cookie2")
	})

	suite.Run("Logout failure - user not in context", func() {
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("POST", "/logout", nil)

		err := suite.authService.Logout(c)

		assert.Error(suite.T(), err)
	})
}
func (suite *AuthServiceTestSuite) TestResetPassword() {
	suite.Run("Successful password reset request", func() {
		user := &models.User{Email: "test@example.com"}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		err = suite.authService.ResetPassword("test@example.com")
		assert.NoError(suite.T(), err)

		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)
		assert.NotEmpty(suite.T(), updatedUser.ResetToken)
		assert.False(suite.T(), updatedUser.ResetTokenExpiry.IsZero())
	})

	suite.Run("Reset password failure - user not found", func() {
		err := suite.authService.ResetPassword("nonexistent@example.com")
		assert.Error(suite.T(), err)
	})
}
func (suite *AuthServiceTestSuite) TestRegister() {
	suite.Run("First user registration becomes admin with notifications", func() {
		// Register first user
		err := suite.authService.Register("admin@example.com", "Admin User", "Password123!", true, true)
		assert.NoError(suite.T(), err)

		var firstUser models.User
		err = suite.db.Where("email = ?", "admin@example.com").First(&firstUser).Error
		assert.NoError(suite.T(), err)
		assert.True(suite.T(), firstUser.IsAdmin, "First user should be admin")
		assert.True(suite.T(), firstUser.EmailVerified, "First user should have verified email")
		assert.True(suite.T(), firstUser.NotificationsEnabled, "First user should have notifications enabled")

		// Register second user
		err = suite.authService.Register("user@example.com", "Regular User", "Password123!", true, true)
		assert.NoError(suite.T(), err)

		var secondUser models.User
		err = suite.db.Where("email = ?", "user@example.com").First(&secondUser).Error
		assert.NoError(suite.T(), err)
		assert.False(suite.T(), secondUser.IsAdmin, "Second user should not be admin")
		assert.False(suite.T(), secondUser.EmailVerified, "Second user should not have verified email")
		assert.False(suite.T(), secondUser.NotificationsEnabled, "Second user should not have notifications enabled")
	})

	suite.Run("Successful registration", func() {
		err := suite.authService.Register("test@example.com", "Test User", "Password123!", true, true)
		assert.NoError(suite.T(), err)

		var user models.User
		err = suite.db.Where("email = ?", "test@example.com").First(&user).Error
		assert.NoError(suite.T(), err)
		assert.Equal(suite.T(), "Test User", user.Name)
		assert.NotEmpty(suite.T(), user.Password)

		// Check if user is added to the default group
		var defaultGroup models.Group
		err = suite.db.Where("name = ?", "Default").Preload("Users").First(&defaultGroup).Error
		assert.NoError(suite.T(), err)

		userFound := false
		for _, groupUser := range defaultGroup.Users {
			if groupUser.ID == user.ID {
				userFound = true
				break
			}
		}
		assert.True(suite.T(), userFound, "User should be in the default group")
	})

	suite.Run("Registration failure - weak password", func() {
		// Try to register with a weak password
		err := suite.authService.Register("weak-password@example.com", "Test User", "weak", true, true)

		// Verify the registration failed
		assert.Error(suite.T(), err)

		// Verify the user was not created in the database
		var user models.User
		result := suite.db.Where("email = ?", "weak-password@example.com").First(&user)
		assert.Error(suite.T(), result.Error)
		assert.True(suite.T(), errors.Is(result.Error, gorm.ErrRecordNotFound), "User should not exist in the database")
	})

	suite.Run("Registration failure - registration not allowed", func() {
		suite.authService.Config.RegistrationAllowed = false
		defer func() {
			suite.authService.Config.RegistrationAllowed = true
		}()

		err := suite.authService.Register("test@example.com", "Test User", "Password123!", true, true)

		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "registration is currently disabled")
	})
}

func (suite *AuthServiceTestSuite) TestVerifyEmail() {
	suite.Run("Successful email verification", func() {
		user := &models.User{Email: "test@example.com", VerificationToken: "valid_token", EmailVerified: false}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		err = suite.authService.VerifyEmail("valid_token")

		assert.NoError(suite.T(), err)

		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)
		assert.True(suite.T(), updatedUser.EmailVerified)
		assert.Empty(suite.T(), updatedUser.VerificationToken)
	})

	suite.Run("Email verification failure - invalid token", func() {
		err := suite.authService.VerifyEmail("invalid_token")

		assert.Error(suite.T(), err)
	})
}

func (suite *AuthServiceTestSuite) TestResendVerificationEmail() {
	suite.Run("Successful resend verification email", func() {
		user := &models.User{Email: "test@example.com", EmailVerified: false}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		err = suite.authService.ResendVerificationEmail("test@example.com")

		assert.NoError(suite.T(), err)

		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)
		assert.NotEmpty(suite.T(), updatedUser.VerificationToken)
	})

	suite.Run("Resend verification email failure - already verified", func() {
		user := &models.User{Email: "verified@example.com", EmailVerified: true}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		err = suite.authService.ResendVerificationEmail("verified@example.com")

		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "email is already verified")
	})
}

func (suite *AuthServiceTestSuite) TestValidatePasswordComplexity() {
	suite.Run("Valid password", func() {
		err := suite.authService.ValidatePasswordComplexity("Password123!")
		assert.NoError(suite.T(), err)
	})

	suite.Run("Invalid password - too short", func() {
		err := suite.authService.ValidatePasswordComplexity("Pass1!")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "password must be at least 8 characters long")
	})

	suite.Run("Invalid password - missing uppercase", func() {
		err := suite.authService.ValidatePasswordComplexity("password123!")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "password must contain at least one uppercase letter")
	})

	suite.Run("Invalid password - missing lowercase", func() {
		err := suite.authService.ValidatePasswordComplexity("PASSWORD123!")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "one lowercase letter")
	})

	suite.Run("Invalid password - missing number", func() {
		err := suite.authService.ValidatePasswordComplexity("Password!")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "one number")
	})

	suite.Run("Invalid password - missing special character", func() {
		err := suite.authService.ValidatePasswordComplexity("Password123")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), err.Error(), "one special character")
	})
}

func (suite *AuthServiceTestSuite) TestValidateResetToken() {
	suite.Run("Valid reset token", func() {
		user := &models.User{Email: "test@example.com", ResetToken: "valid_token", ResetTokenExpiry: time.Now().Add(time.Hour)}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		validUser, err := suite.authService.ValidateResetToken("valid_token")

		assert.NoError(suite.T(), err)
		assert.NotNil(suite.T(), validUser)
		assert.Equal(suite.T(), user.ID, validUser.ID)
	})

	suite.Run("Invalid reset token", func() {
		validUser, err := suite.authService.ValidateResetToken("invalid_token")

		assert.Error(suite.T(), err)
		assert.Nil(suite.T(), validUser)
	})

	suite.Run("Expired reset token", func() {
		user := &models.User{Email: "test@example.com", ResetToken: "expired_token", ResetTokenExpiry: time.Now().Add(-time.Hour)}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		validUser, err := suite.authService.ValidateResetToken("expired_token")

		assert.Error(suite.T(), err)
		assert.Nil(suite.T(), validUser)
		assert.Contains(suite.T(), err.Error(), "reset token has expired")
	})
}
func (suite *AuthServiceTestSuite) TestUpdatePassword() {
	suite.Run("Successful password update", func() {
		initialPassword := "InitialPassword123!"
		hashedPassword, _ := pwhash.Hash(initialPassword)
		user := &models.User{Email: "test@example.com", Password: hashedPassword}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		newPassword := "NewPassword123!"
		err = suite.authService.UpdatePassword(user, initialPassword, newPassword)
		assert.NoError(suite.T(), err)

		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)

		// Verify that the old password no longer works
		assert.False(suite.T(), pwhash.Verify(initialPassword, updatedUser.Password), "Old password should not work")

		// Verify that the new password works
		assert.True(suite.T(), pwhash.Verify(newPassword, updatedUser.Password), "New password should work")
	})

	suite.Run("Password update failure - weak password", func() {
		initialPassword := "InitialPassword123!"
		hashedPassword, _ := pwhash.Hash(initialPassword)
		user := &models.User{Email: "test@example.com", Password: hashedPassword}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		err = suite.authService.UpdatePassword(user, initialPassword, "weak")
		assert.Error(suite.T(), err)
		assert.Contains(suite.T(), strings.ToLower(err.Error()), "password must be at least 8 characters long")
	})
}

func (suite *AuthServiceTestSuite) TestSetUserSession() {
	suite.Run("Successfully set user session", func() {
		// Create a test user
		user := &models.User{Email: "session@example.com", Password: "password"}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// Setup Gin context
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)

		// Call SetUserSession
		err = suite.authService.SetUserSession(c, user)
		assert.NoError(suite.T(), err)

		// Verify cookie was set
		cookieHeader := w.Header().Get("Set-Cookie")
		assert.Contains(suite.T(), cookieHeader, "session=")
		assert.Contains(suite.T(), cookieHeader, "HttpOnly")
		assert.Contains(suite.T(), cookieHeader, "SameSite=Strict")
		assert.Contains(suite.T(), cookieHeader, "Path=/")

		// Verify session token was saved to user
		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)
		assert.NotEmpty(suite.T(), updatedUser.SessionToken)

		// Verify user was set in context
		contextUser, exists := c.Get("user")
		assert.True(suite.T(), exists)
		assert.Equal(suite.T(), user, contextUser)
	})

	suite.Run("Session token update for existing user", func() {
		// Create a test user with existing session token
		user := &models.User{Email: "existing-session@example.com", Password: "password", SessionToken: "old-token"}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// Setup Gin context
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)

		// Call SetUserSession
		err = suite.authService.SetUserSession(c, user)
		assert.NoError(suite.T(), err)

		// Verify session token was updated
		var updatedUser models.User
		suite.db.First(&updatedUser, user.ID)
		assert.NotEqual(suite.T(), "old-token", updatedUser.SessionToken)
	})
}

func (suite *AuthServiceTestSuite) TestGetAuthenticatedUser() {
	suite.Run("Get user from cookie", func() {
		// Create a test user with session token
		user := &models.User{Email: "cookie-auth@example.com", Password: "password", SessionToken: "cookie-token", SessionExpiresAt: liveSession(), EmailVerified: true}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// Setup Gin context with cookie
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)
		c.Request.AddCookie(&http.Cookie{Name: "session", Value: "cookie-token"})

		// Call GetAuthenticatedUser
		authUser := suite.authService.GetAuthenticatedUser(c)

		// Verify correct user was returned
		assert.NotNil(suite.T(), authUser)
		assert.Equal(suite.T(), user.ID, authUser.ID)
		assert.Equal(suite.T(), user.Email, authUser.Email)
	})

	suite.Run("Get user from API key in query parameter", func() {
		// Create a test user with API key
		user := &models.User{Email: "apikey-auth@example.com", Password: "password", APIKey: "query-api-key", EmailVerified: true}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// On an SSE stream the key may come in the query...
		for route, url := range map[string]string{
			"/common/chat/:chat_id":                    "/common/chat/7?token=query-api-key",
			"/common/agents/:id/stream":                "/common/agents/3/stream?token=query-api-key",
			"/api/v1/workspaces/:ws/agents/:id/stream": "/api/v1/workspaces/w/agents/3/stream?token=query-api-key",
		} {
			authUser := suite.authOnRoute("GET", route, url, nil)
			if assert.NotNil(suite.T(), authUser, route) {
				assert.Equal(suite.T(), user.ID, authUser.ID)
			}
		}

		// ...and nowhere else: not on a REST route, not on a POST to a
		// stream's path (C-L6).
		assert.Nil(suite.T(), suite.authOnRoute("GET", "/api/v1/llms", "/api/v1/llms?token=query-api-key", nil), "REST route")
		assert.Nil(suite.T(), suite.authOnRoute("POST", "/common/chat/:chat_id", "/common/chat/7?token=query-api-key", nil), "POST")
		assert.Nil(suite.T(), suite.authOnRoute("GET", "/common/chat/:chat_id/messages", "/common/chat/7/messages?token=query-api-key", nil), "other chat route")
		// The header still works everywhere.
		got := suite.authOnRoute("GET", "/api/v1/llms", "/api/v1/llms", http.Header{"Authorization": {"Bearer query-api-key"}})
		if assert.NotNil(suite.T(), got) {
			assert.Equal(suite.T(), user.ID, got.ID)
		}
	})

	suite.Run("Get user from Authorization header", func() {
		// Create a test user with API key
		user := &models.User{Email: "header-auth@example.com", Password: "password", APIKey: "header-api-key", EmailVerified: true}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// Setup Gin context with Authorization header
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)
		c.Request.Header.Set("Authorization", "Bearer header-api-key")

		// Call GetAuthenticatedUser
		authUser := suite.authService.GetAuthenticatedUser(c)

		// Verify correct user was returned
		assert.NotNil(suite.T(), authUser)
		assert.Equal(suite.T(), user.ID, authUser.ID)
		assert.Equal(suite.T(), user.Email, authUser.Email)
	})

	suite.Run("No authentication provided", func() {
		// Setup Gin context with no authentication
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)

		// Call GetAuthenticatedUser
		authUser := suite.authService.GetAuthenticatedUser(c)

		// Verify no user was returned
		assert.Nil(suite.T(), authUser)
	})

	suite.Run("Invalid cookie token", func() {
		// Setup Gin context with invalid cookie
		gin.SetMode(gin.TestMode)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/", nil)
		c.Request.AddCookie(&http.Cookie{Name: "session", Value: "invalid-token"})

		// Call GetAuthenticatedUser
		authUser := suite.authService.GetAuthenticatedUser(c)

		// Verify no user was returned
		assert.Nil(suite.T(), authUser)
	})

	suite.Run("User with unverified email", func() {
		// Create a test user with API key but unverified email
		user := &models.User{Email: "unverified@example.com", Password: "password", APIKey: "unverified-api-key", EmailVerified: false}
		err := suite.db.Create(user).Error
		assert.NoError(suite.T(), err)

		// API key in the query, on a route that accepts it
		authUser := suite.authOnRoute("GET", "/common/chat/:chat_id", "/common/chat/1?token=unverified-api-key", nil)

		// Verify no user was returned (email not verified)
		assert.Nil(suite.T(), authUser)
	})
}

// liveSession is a session expiry an hour from now.
func liveSession() *time.Time {
	t := time.Now().Add(time.Hour)
	return &t
}

// authOnRoute serves one request through a router with route registered,
// so the context carries its route (gin's FullPath), and returns whom
// GetAuthenticatedUser found.
func (suite *AuthServiceTestSuite) authOnRoute(method, route, url string, header http.Header) *models.User {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	var got *models.User
	r.Handle(method, route, func(c *gin.Context) { got = suite.authService.GetAuthenticatedUser(c) })
	req := httptest.NewRequest(method, url, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	r.ServeHTTP(httptest.NewRecorder(), req)
	return got
}
