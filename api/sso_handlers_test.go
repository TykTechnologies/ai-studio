//go:build enterprise
// +build enterprise

package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/sso"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ssoTestProfileID names the identity provider profile setupSSOTestService
// creates; the Enterprise sign-in refuses a login that names no profile.
const ssoTestProfileID = "test-profile"

func setupSSOTestService(t *testing.T) (*API, *gin.Engine, *gorm.DB) {
	api, db := setupTestAPI(t)
	require.NoError(t, models.MigrateProfiles(db))
	profile := models.NewProfile()
	profile.ProfileID, profile.Name = ssoTestProfileID, "Test IdP"
	require.NoError(t, profile.Create(db))

	// Create default group
	defaultGroup := &models.Group{
		Name: "Default Group",
	}
	err := db.Create(defaultGroup).Error
	require.NoError(t, err)
	require.Equal(t, uint(1), defaultGroup.ID) // Default group should have ID 1

	// Setup config and SSO service
	config := &sso.Config{
		APISecret: "test-secret",
		LogLevel:  "info",
	}
	ssoService := sso.NewService(config, gin.New(), db, nil)
	if err := ssoService.InitInternalTIB(); err != nil {
		t.Fatalf("Failed to initialize SSO service: %v", err)
	}
	api.ssoService = ssoService
	api.config.TIBAPISecret = config.APISecret
	api.config.TIBEnabled = true // Enable TIB for tests

	r := gin.New()
	return api, r, db
}

func TestHandleNonceRequest(t *testing.T) {
	api, r, _ := setupSSOTestService(t)
	r.POST("/api/sso", api.handleNonceRequest)

	t.Run("Valid request", func(t *testing.T) {
		request := sso.NonceTokenRequest{
			ForSection:   "dashboard",
			EmailAddress: "test@example.com",
		}

		w := performRequest(r, "POST", "/api/sso", request)

		assert.Equal(t, http.StatusOK, w.Code)

		var response sso.NonceTokenResponse
		err := json.Unmarshal(w.Body.Bytes(), &response)
		require.NoError(t, err)
		assert.Equal(t, "ok", response.Status)
		assert.Equal(t, "Nonce token created", response.Message)
		assert.NotNil(t, response.Meta)
	})

	t.Run("Profile header is carried into the nonce", func(t *testing.T) {
		request := sso.NonceTokenRequest{
			ForSection:   "dashboard",
			EmailAddress: "tagged@example.com",
		}
		body, err := json.Marshal(request)
		require.NoError(t, err)

		req, _ := http.NewRequest("POST", "/api/sso", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(sso.ProfileIDHeader, "okta")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)

		var response sso.NonceTokenResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
		require.NotNil(t, response.Meta)

		resolved, err := api.ssoService.ResolveNonce(*response.Meta, false)
		require.NoError(t, err)
		assert.Equal(t, "okta", resolved.ProfileID)
		assert.Equal(t, "tagged@example.com", resolved.EmailAddress)
	})

	t.Run("Invalid request body", func(t *testing.T) {
		w := performRequest(r, "POST", "/api/sso", "invalid json")
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Invalid section", func(t *testing.T) {
		request := sso.NonceTokenRequest{
			ForSection:   "invalid",
			EmailAddress: "test@example.com",
		}

		w := performRequest(r, "POST", "/api/sso", request)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})
}

func TestHandleSSO(t *testing.T) {
	api, r, db := setupSSOTestService(t)
	r.GET("/sso", api.handleSSO)

	t.Run("Missing nonce token", func(t *testing.T) {
		w := performRequest(r, "GET", "/sso", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Invalid nonce token", func(t *testing.T) {
		w := performRequest(r, "GET", "/sso?nonce=invalid", nil)
		assert.Equal(t, http.StatusBadRequest, w.Code)
	})

	t.Run("Valid nonce token", func(t *testing.T) {
		// First create a nonce token
		request := sso.NonceTokenRequest{
			ForSection:   "dashboard",
			EmailAddress: "test@example.com",
			DisplayName:  "Test User",
			GroupID:      "1",
			ProfileID:    ssoTestProfileID,
		}
		nonceToken, err := api.ssoService.GenerateNonce(request)
		require.NoError(t, err)
		require.NotNil(t, nonceToken)

		w := performRequest(r, "GET", "/sso?nonce="+*nonceToken, nil)
		assert.Equal(t, http.StatusFound, w.Code)
		assert.Equal(t, "/", w.Header().Get("Location"))
	})

	t.Run("Disabled user is refused and gets no session", func(t *testing.T) {
		require.NoError(t, db.Create(&models.User{Email: "disabled@example.com", Name: "Old", Disabled: true, SSOProfileID: ssoTestProfileID}).Error)
		nonceToken, err := api.ssoService.GenerateNonce(sso.NonceTokenRequest{
			ForSection: "dashboard", EmailAddress: "disabled@example.com", DisplayName: "New", GroupID: "1",
			ProfileID: ssoTestProfileID,
		})
		require.NoError(t, err)

		w := performRequest(r, "GET", "/sso?nonce="+*nonceToken, nil)
		assert.Equal(t, http.StatusForbidden, w.Code)
		assert.Empty(t, w.Header().Get("Set-Cookie"), "no session for a disabled account")

		var stored models.User
		require.NoError(t, db.Where("email = ?", "disabled@example.com").First(&stored).Error)
		assert.Equal(t, "Old", stored.Name, "nothing about the account is updated")
		assert.Nil(t, stored.LastLoginAt)
	})
}

func TestSSOAuthMiddleware(t *testing.T) {
	api, r, _ := setupSSOTestService(t)
	r.Use(api.SSOAuthMiddleware())
	r.GET("/test", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})

	t.Run("Missing authorization header", func(t *testing.T) {
		w := performRequest(r, "GET", "/test", nil)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("Invalid authorization header", func(t *testing.T) {
		req, _ := http.NewRequest("GET", "/test", nil)
		req.Header.Set("Authorization", "invalid")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})

	t.Run("Valid authorization header", func(t *testing.T) {
		require.NotEmpty(t, api.config.TIBAPISecret)
		req, _ := http.NewRequest("GET", "/test", nil)
		req.Header.Set("Authorization", api.config.TIBAPISecret)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusOK, w.Code)
	})

	// With TYK_AI_SECRET_KEY unset, nothing is admitted.
	t.Run("Unset secret refuses every call", func(t *testing.T) {
		saved := api.config.TIBAPISecret
		api.config.TIBAPISecret = ""
		t.Cleanup(func() { api.config.TIBAPISecret = saved })

		w := performRequest(r, "GET", "/test", nil)
		assert.Equal(t, http.StatusUnauthorized, w.Code)

		req, _ := http.NewRequest("GET", "/test", nil)
		req.Header.Set("Authorization", "")
		w = httptest.NewRecorder()
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusUnauthorized, w.Code)
	})
}
