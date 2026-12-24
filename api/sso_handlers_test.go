//go:build enterprise
// +build enterprise

package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// fakeIdP stands in for the identity broker: Handle goes to the identity
// provider, HandleCallback ends on GET /sso with a nonce, as every provider
// type does (LDAP right from Handle).
type fakeIdP struct {
	sso.TAPProvider
	svc         sso.Service
	passThrough bool
}

func (p fakeIdP) finish(w http.ResponseWriter, r *http.Request) {
	nonce, err := p.svc.GenerateNonce(sso.NonceTokenRequest{ForSection: "dashboard", EmailAddress: "dev@example.com",
		DisplayName: "Dev", GroupID: "1", ProfileID: ssoTestProfileID})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/sso?nonce="+*nonce, http.StatusMovedPermanently)
}

func (p fakeIdP) Handle(w http.ResponseWriter, r *http.Request, _ map[string]string, _ sso.TAPProfile) {
	if p.passThrough {
		p.finish(w, r)
		return
	}
	// As the state of a login can: whatever is in the request gets there.
	http.Redirect(w, r, "https://idp.example/login?from="+url.QueryEscape(r.URL.String()), http.StatusFound)
}

func (p fakeIdP) HandleCallback(w http.ResponseWriter, r *http.Request, _ func(string, string, error, int, http.ResponseWriter, *http.Request), _ sso.TAPProfile) {
	p.finish(w, r)
}

type fakeIdPService struct {
	sso.Service
	passThrough bool
}

func (s fakeIdPService) GetTapProfile(string) (sso.TAPProvider, *sso.TAPProfile, error) {
	return fakeIdP{svc: s.Service, passThrough: s.passThrough}, &sso.TAPProfile{}, nil
}

// ssoBrowser is a browser with a cookie jar. A POST from another site takes
// no SameSite=Lax cookies along.
type ssoBrowser struct {
	r   http.Handler
	jar map[string]*http.Cookie
}

func (b *ssoBrowser) open(method, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for _, c := range b.jar {
		if method == http.MethodGet || c.SameSite == http.SameSiteNoneMode {
			req.AddCookie(c)
		}
	}
	w := httptest.NewRecorder()
	b.r.ServeHTTP(w, req)
	for _, c := range w.Result().Cookies() {
		if c.MaxAge < 0 {
			delete(b.jar, c.Name)
		} else {
			b.jar[c.Name] = c
		}
	}
	return w
}

func newSSOBrowser(t *testing.T, passThrough bool) (*API, *ssoBrowser) {
	api, r, _ := setupSSOTestService(t)
	api.ssoService = fakeIdPService{Service: api.ssoService, passThrough: passThrough}
	r.GET("/auth/:id/:provider", api.handleTIBAuth)
	r.POST("/auth/:id/:provider", api.handleTIBAuth)
	r.GET("/auth/:id/:provider/callback", api.handleTIBAuthCallback)
	r.POST("/auth/:id/:provider/callback", api.handleTIBAuthCallback)
	r.GET("/sso", api.handleSSO)
	return api, &ssoBrowser{r: r, jar: map[string]*http.Cookie{}}
}

// An SSO login ends on the page it was started for, whichever way the
// provider type comes back.
func TestSSO_ReturnsToThePage(t *testing.T) {
	const page = "/oauth/device?user_code=WDJB-MJHT&x=a%2Bb"
	for name, tc := range map[string]struct {
		start, callback string
		passThrough     bool
	}{
		"OIDC":                {start: http.MethodGet, callback: http.MethodGet},
		"SAML":                {start: http.MethodGet, callback: http.MethodPost},
		"LDAP, a form":        {start: http.MethodPost, passThrough: true},
		"LDAP, a direct link": {start: http.MethodGet, passThrough: true},
	} {
		for _, base := range []string{"", "/ai-studio"} {
			t.Run(name+base, func(t *testing.T) {
				api, b := newSSOBrowser(t, tc.passThrough)
				api.basePath = base
				api.config.CookieSecure, api.config.CookieDomain = true, "studio.example"
				w := b.open(tc.start, "/auth/okta/p?x=1&next="+url.QueryEscape(page))
				c := b.jar[ssoReturnCookie]
				require.NotNil(t, c)
				assert.True(t, c.HttpOnly)
				assert.True(t, c.Secure)
				assert.Equal(t, "studio.example", c.Domain)
				assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
				assert.Equal(t, api.cookiePath(), c.Path)
				assert.Equal(t, 1800, c.MaxAge)
				assert.NotContains(t, w.Header().Get("Location"), "WDJB", "the identity provider is not told")
				if !tc.passThrough {
					assert.Contains(t, w.Header().Get("Location"), url.QueryEscape("x=1"), "the rest of the request is as it was")
					w = b.open(tc.callback, "/auth/okta/p/callback")
				}
				require.Contains(t, w.Header().Get("Location"), "/sso?nonce=")
				w = b.open(http.MethodGet, w.Header().Get("Location"))
				require.Equal(t, http.StatusFound, w.Code, w.Body.String())
				require.Equal(t, base+page, w.Header().Get("Location"))
				require.NotContains(t, b.jar, ssoReturnCookie, "used once")

				// Signed in already: the start link leads there at once.
				w = b.open(http.MethodGet, "/auth/okta/p?next="+url.QueryEscape(page))
				require.Equal(t, base+page, w.Header().Get("Location"))

				if tc.callback == http.MethodGet {
					// Two tabs: the other one was signed in first. (A POST from
					// the identity provider comes without the session.)
					b.jar[ssoReturnCookie] = c
					w = b.open(tc.callback, "/auth/okta/p/callback")
					require.Equal(t, base+page, w.Header().Get("Location"))
					require.NotContains(t, b.jar, ssoReturnCookie, "used once")
				}
			})
		}
	}
}

// Without a page of this Studio to return to, the login ends on the home
// page.
func TestSSO_ReturnsHome(t *testing.T) {
	finish := func(t *testing.T, b *ssoBrowser) string {
		w := b.open(http.MethodGet, "/auth/okta/p/callback")
		w = b.open(http.MethodGet, w.Header().Get("Location"))
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		return w.Header().Get("Location")
	}
	for name, next := range map[string]string{
		"none": "", "another host": "//evil.example/admin", "a backslash host": `/\evil.example`, "a full URL": "https://evil.example/",
		"another host behind dots": "/.//evil.example", "a script": "javascript:alert(1)", "the login page": "/login?next=/admin",
	} {
		t.Run(name, func(t *testing.T) {
			_, b := newSSOBrowser(t, false)
			b.open(http.MethodGet, "/auth/okta/p?next="+url.QueryEscape(next))
			require.NotContains(t, b.jar, ssoReturnCookie)
			require.Equal(t, "/", finish(t, b))
			require.Equal(t, "/", b.open(http.MethodGet, "/auth/okta/p?next="+url.QueryEscape(next)).Header().Get("Location"), "signed in already")
		})
	}
	t.Run("a cookie from elsewhere", func(t *testing.T) {
		for _, value := range []string{"%%%", base64.RawURLEncoding.EncodeToString([]byte("//evil.example")), ""} {
			_, b := newSSOBrowser(t, false)
			b.jar[ssoReturnCookie] = &http.Cookie{Name: ssoReturnCookie, Value: value}
			require.Equal(t, "/", finish(t, b))
		}
	})
	t.Run("an earlier login that was not finished", func(t *testing.T) {
		_, b := newSSOBrowser(t, false)
		b.open(http.MethodGet, "/auth/okta/p?next=%2Fadmin%2Fapps")
		require.Contains(t, b.jar, ssoReturnCookie)
		b.open(http.MethodGet, "/auth/okta/p")
		require.Equal(t, "/", finish(t, b))
	})
}
