package api

import (
	"bytes"
	"embed"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

var emptyFile embed.FS

func setupTestAPI(t *testing.T) (*API, *gorm.DB) {
	db := apitest.SetupTestDB(t)
	service := apitest.SetupTestService(db)
	config := apitest.SetupTestAuthConfig(db, service)
	authService := apitest.SetupTestAuthService(db, service)
	api := NewAPI(service, true, authService, config, nil, emptyFile, nil)

	return api, db
}

func performRequest(r http.Handler, method, path string, body interface{}) *httptest.ResponseRecorder {
	var reqBody []byte
	if body != nil {
		reqBody, _ = json.Marshal(body)
	}
	req, _ := http.NewRequest(method, path, bytes.NewBuffer(reqBody))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestHandleGetConfig(t *testing.T) {
	// Save original env var and restore it after the test
	originalSiteURL := os.Getenv("SITE_URL")
	originalTIBEnabled := os.Getenv("TIB_ENABLED")
	originalDefaultSignupMode := os.Getenv("DEFAULT_SIGNUP_MODE")
	originalProxyURL := os.Getenv("PROXY_URL")

	defer func() {
		os.Setenv("SITE_URL", originalSiteURL)
		os.Setenv("TIB_ENABLED", originalTIBEnabled)
		os.Setenv("DEFAULT_SIGNUP_MODE", originalDefaultSignupMode)
		os.Setenv("PROXY_URL", originalProxyURL)
		// Force config reload on next Get() call
		// We can't directly set the config, but we can make sure it's reloaded from env vars
	}()

	testCases := []struct {
		name       string
		tibEnabled bool
		siteURL    string
		checkURL   bool
	}{
		{
			name:       "TIB Enabled",
			tibEnabled: true,
			siteURL:    "",
			checkURL:   true,
		},
		{
			name:       "TIB Disabled",
			tibEnabled: false,
			siteURL:    "",
			checkURL:   true,
		},
		{
			name:       "With Custom Site URL",
			tibEnabled: true,
			siteURL:    "https://custom.example.com",
			checkURL:   true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Set up test environment
			gin.SetMode(gin.TestMode)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)

			// Set up request with test host
			req := httptest.NewRequest("GET", "/auth/config", nil)
			req.Host = "example.com"
			c.Request = req

			// Set environment variables for the test
			if tc.siteURL != "" {
				os.Setenv("SITE_URL", tc.siteURL)
			} else {
				os.Unsetenv("SITE_URL")
			}

			// Set TIB_ENABLED env var
			if tc.tibEnabled {
				os.Setenv("TIB_ENABLED", "true")
			} else {
				os.Unsetenv("TIB_ENABLED")
			}

			// Set default signup mode
			os.Setenv("DEFAULT_SIGNUP_MODE", "both")

			// Unset proxy URL for test
			os.Unsetenv("PROXY_URL")

			// The handler reads the configuration, so reload it from the
			// environment just set.
			config.ResetGlobalConfig()
			t.Cleanup(config.ResetGlobalConfig)

			// Create API instance with test config
			authConfig := &auth.Config{
				TIBEnabled: tc.tibEnabled,
			}
			api := &API{
				config: authConfig,
			}

			// Call the handler
			api.handleGetConfig(c)

			// Assert response
			assert.Equal(t, http.StatusOK, w.Code)

			var response FrontendConfig
			err := json.Unmarshal(w.Body.Bytes(), &response)
			assert.NoError(t, err)

			// Check response values
			if tc.checkURL {
				expectedURL := "http://example.com"
				if tc.siteURL != "" {
					expectedURL = tc.siteURL
				}
				assert.Equal(t, expectedURL, response.APIBaseURL)
			}
			assert.Equal(t, "both", response.DefaultSignUpMode)
			// Note: TIBEnabled is determined by sso.IsEnterpriseAvailable(), not by config
			// In CE builds, this will always be false; in Enterprise builds with SSO factory registered, it will be true
			// We don't assert a specific value since it depends on the build edition
		})
	}
}

// The portal renders the gateway's unified ("Main Ingress") endpoint from this
// value, so it has to follow a relocated base path and go empty when the ingress
// is switched off -- otherwise the portal advertises a URL that 404s.
func TestHandleGetConfigUnifiedRouterPath(t *testing.T) {
	testCases := []struct {
		name     string
		path     string
		disabled string
		expected string
	}{
		{name: "Default", expected: "/v1"},
		{name: "Relocated", path: "/ai-gw/v1", expected: "/ai-gw/v1"},
		{name: "Normalized", path: "ai-gw/v1/", expected: "/ai-gw/v1"},
		{name: "Disabled", path: "/v1", disabled: "true", expected: ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			req := httptest.NewRequest("GET", "/auth/config", nil)
			req.Host = "example.com"
			c.Request = req

			if tc.path != "" {
				os.Setenv("UNIFIED_ROUTER_PATH", tc.path)
			} else {
				os.Unsetenv("UNIFIED_ROUTER_PATH")
			}
			if tc.disabled != "" {
				os.Setenv("UNIFIED_ROUTER_DISABLED", tc.disabled)
			} else {
				os.Unsetenv("UNIFIED_ROUTER_DISABLED")
			}
			config.ResetGlobalConfig()
			defer func() {
				os.Unsetenv("UNIFIED_ROUTER_PATH")
				os.Unsetenv("UNIFIED_ROUTER_DISABLED")
				config.ResetGlobalConfig()
			}()

			api := &API{config: &auth.Config{}}
			api.handleGetConfig(c)

			assert.Equal(t, http.StatusOK, w.Code)
			var response FrontendConfig
			assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			assert.Equal(t, tc.expected, response.UnifiedRouterPath)
		})
	}
}

// The console makes managed objects read-only from this flag
// (EXTERNALLY_MANAGED_READ_ONLY); it is off unless set.
func TestHandleGetConfigExternallyManagedReadOnly(t *testing.T) {
	for _, tc := range []struct {
		name, env string
		expected  bool
	}{
		{name: "Unset", expected: false},
		{name: "On", env: "true", expected: true},
		{name: "Off", env: "false", expected: false},
		{name: "Invalid", env: "maybe", expected: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest("GET", "/auth/config", nil)
			if tc.env != "" {
				t.Setenv("EXTERNALLY_MANAGED_READ_ONLY", tc.env)
			} else {
				t.Setenv("EXTERNALLY_MANAGED_READ_ONLY", "")
			}
			config.ResetGlobalConfig()
			t.Cleanup(config.ResetGlobalConfig)

			api := &API{config: &auth.Config{}}
			api.handleGetConfig(c)

			assert.Equal(t, http.StatusOK, w.Code)
			var raw map[string]interface{}
			assert.NoError(t, json.Unmarshal(w.Body.Bytes(), &raw))
			assert.Equal(t, tc.expected, raw["externallyManagedReadOnly"])
		})
	}
}
