package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/csrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The CSRF middleware is disabled wholesale under TestMode, so nothing in the
// suite exercised it and a regression here would reach production unnoticed.
// These drive csrfGuard directly.
//
// The property that matters is not the status code -- it is that a rejected
// write performs no mutation. In gin, a middleware returning without calling
// c.Next() does NOT stop the chain, so an omitted Abort means the route handler
// runs and writes after the 403 has been sent.

func newCSRFTestRouter(t *testing.T) (*gin.Engine, *bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()

	protect := csrf.Protect(
		[]byte("0123456789abcdef0123456789abcdef"),
		csrf.Secure(false),
		csrf.Path("/"),
		csrf.TrustedOrigins([]string{"localhost:3000"}),
	)
	r.Use(csrfGuard(protect))

	mutated := false
	r.POST("/thing", func(c *gin.Context) {
		mutated = true
		c.JSON(http.StatusCreated, gin.H{"data": gin.H{"type": "thing", "id": "1"}})
	})
	// A second method on a second path: the guard is one global middleware,
	// so its verdict must not depend on the route.
	r.PATCH("/other/1", func(c *gin.Context) {
		mutated = true
		c.JSON(http.StatusCreated, gin.H{"data": gin.H{"type": "other", "id": "1"}})
	})
	r.GET("/token", func(c *gin.Context) {
		c.Header("X-CSRF-Token", csrf.Token(c.Request))
		c.Status(http.StatusOK)
	})

	return r, &mutated
}

// csrfTokenDance fetches a token and its cookie, the way the admin UI does.
func csrfTokenDance(t *testing.T, r *gin.Engine) (string, []*http.Cookie) {
	t.Helper()
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest("GET", "/token", nil))
	token := rec.Header().Get("X-CSRF-Token")
	assert.NotEmpty(t, token)
	return token, rec.Result().Cookies()
}

// tokenisedWrite performs a cookie-authenticated write carrying a valid
// token and cookie plus the given extra headers.
func tokenisedWrite(r *gin.Engine, token string, cookies []*http.Cookie, method, path string, headers map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, nil)
	req.Header.Set("X-CSRF-Token", token)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	r.ServeHTTP(w, req)
	return w
}

// The review saw "403 referer not supplied" on POST /users and on metadata
// PUT/PATCH while an LLM PATCH went through. That is not per-endpoint
// behaviour: the guard is one middleware, so for a given header set every
// method and path must get the same verdict.
func TestCSRFGuard_VerdictIsUniformAcrossMethodsAndPaths(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		want    int
	}{
		// Behind a TLS-terminating proxy the request is HTTPS to the browser,
		// so a write with neither Origin nor Referer is rejected.
		{"https via proxy, no origin or referer", map[string]string{"X-Forwarded-Proto": "https"}, http.StatusForbidden},
		{"https via proxy, matching origin", map[string]string{"X-Forwarded-Proto": "https", "Origin": "https://example.com"}, http.StatusCreated},
		// Plain HTTP: a browser is not required to send either header.
		{"plain http, no origin or referer", nil, http.StatusCreated},
		{"plain http, matching origin", map[string]string{"Origin": "http://example.com"}, http.StatusCreated},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, mutated := newCSRFTestRouter(t)
			token, cookies := csrfTokenDance(t, r)

			post := tokenisedWrite(r, token, cookies, "POST", "/thing", tc.headers)
			postMutated := *mutated
			*mutated = false
			patch := tokenisedWrite(r, token, cookies, "PATCH", "/other/1", tc.headers)

			assert.Equal(t, tc.want, post.Code, "POST: %s", post.Body.String())
			assert.Equal(t, post.Code, patch.Code, "PATCH on another path must get the same verdict as POST: %s", patch.Body.String())
			assert.Equal(t, postMutated, *mutated)
		})
	}
}

// A plain-HTTP deployment (dev, tests, a stack with no TLS in front) cannot
// require Origin or Referer: browsers legitimately omit both on same-origin
// requests, and gorilla's Referer check exists only to defeat HTTP
// machine-in-the-middle injection against an HTTPS site.
func TestCSRFGuard_PlainHTTPNeedsNoOriginOrReferer(t *testing.T) {
	r, mutated := newCSRFTestRouter(t)
	token, cookies := csrfTokenDance(t, r)

	w := tokenisedWrite(r, token, cookies, "POST", "/thing", nil)

	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, *mutated, "a tokenised write over plain HTTP must go through without Origin or Referer")
}

// When a proxy terminates TLS the browser is talking HTTPS, so the strict
// Referer check must stay in force even though r.TLS is nil here.
func TestCSRFGuard_ForwardedHTTPSStillRequiresReferer(t *testing.T) {
	for _, proto := range []string{"https", "HTTPS", "https, http"} {
		t.Run(proto, func(t *testing.T) {
			r, mutated := newCSRFTestRouter(t)
			token, cookies := csrfTokenDance(t, r)

			w := tokenisedWrite(r, token, cookies, "POST", "/thing", map[string]string{"X-Forwarded-Proto": proto})

			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Contains(t, w.Body.String(), "referer not supplied")
			assert.False(t, *mutated)

			// With a same-origin HTTPS referer the same request passes.
			w = tokenisedWrite(r, token, cookies, "POST", "/thing", map[string]string{
				"X-Forwarded-Proto": proto, "Referer": "https://example.com/admin",
			})
			assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		})
	}
}

// On plain HTTP the browser's Origin is http://<host>. gorilla compares it
// against a URL whose scheme defaults to https, so without the plaintext
// marker a same-host http Origin is rejected unless it is in TrustedOrigins.
func TestCSRFGuard_SameHostHTTPOriginOnPlainHTTP(t *testing.T) {
	r, mutated := newCSRFTestRouter(t)
	token, cookies := csrfTokenDance(t, r)

	w := tokenisedWrite(r, token, cookies, "POST", "/thing", map[string]string{"Origin": "http://example.com"})
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, *mutated)

	// A cross-site Origin is still rejected on plain HTTP.
	*mutated = false
	w = tokenisedWrite(r, token, cookies, "POST", "/thing", map[string]string{"Origin": "http://evil.example"})
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, *mutated)

	// A same-host https Origin over a plain-http socket is what a
	// TLS-terminating proxy that does not set X-Forwarded-Proto produces. It
	// passed before plaintext marking existed and must keep passing.
	*mutated = false
	w = tokenisedWrite(r, token, cookies, "POST", "/thing", map[string]string{"Origin": "https://example.com"})
	assert.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, *mutated)
}

func TestCSRFGuard_RejectedWriteDoesNotMutate(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
	}{
		{"no headers", nil},
		{"origin and referer but no token", map[string]string{
			"Origin": "http://localhost:3000", "Referer": "http://localhost:3000/",
		}},
		{"referer but no token", map[string]string{"Referer": "http://localhost:3000/"}},
		{"forged token", map[string]string{
			"Referer": "http://localhost:3000/", "X-CSRF-Token": "not-a-real-token",
		}},
		{"cross-site referer", map[string]string{"Referer": "http://evil.example/"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, mutated := newCSRFTestRouter(t)

			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/thing", nil)
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			r.ServeHTTP(w, req)

			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.False(t, *mutated, "a request answered with 403 must not mutate")
			assert.NotContains(t, w.Body.String(), `"type":"thing"`,
				"a rejected request must not have a success envelope appended to the 403")
		})
	}
}

func TestCSRFGuard_ValidTokenIsAllowed(t *testing.T) {
	r, mutated := newCSRFTestRouter(t)

	// Fetch a token and its cookie, the way the admin UI does.
	tokenRec := httptest.NewRecorder()
	tokenReq := httptest.NewRequest("GET", "/token", nil)
	r.ServeHTTP(tokenRec, tokenReq)
	token := tokenRec.Header().Get("X-CSRF-Token")
	assert.NotEmpty(t, token)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/thing", nil)
	req.Header.Set("Origin", "http://localhost:3000")
	req.Header.Set("Referer", "http://localhost:3000/")
	req.Header.Set("X-CSRF-Token", token)
	for _, c := range tokenRec.Result().Cookies() {
		req.AddCookie(c)
	}
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, *mutated, "a properly tokenised write must go through")
}

func TestCSRFGuard_TokenAuthBypassesCSRF(t *testing.T) {
	// Token-authenticated calls are not browser-driven. A cross-site attacker
	// cannot set Authorization without a CORS preflight the server must approve.
	r, mutated := newCSRFTestRouter(t)

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/thing", nil)
	req.Header.Set("Authorization", "Bearer some-api-key")
	r.ServeHTTP(w, req)

	assert.Equal(t, http.StatusCreated, w.Code)
	assert.True(t, *mutated)
}

func TestCSRFGuard_OAuthPathsBypassCSRF(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(csrfGuard(csrf.Protect([]byte("0123456789abcdef0123456789abcdef"), csrf.Secure(false))))

	reached := false
	r.POST("/oauth/token", func(c *gin.Context) {
		reached = true
		c.Status(http.StatusOK)
	})

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("POST", "/oauth/token", nil))

	assert.True(t, reached, "OAuth endpoints run their own state/PKCE checks")
	assert.Equal(t, http.StatusOK, w.Code)
}

func TestDevCSRFTrustedOrigins(t *testing.T) {
	cases := []struct {
		name    string
		siteURL string
		extra   string
		want    []string
	}{
		{"nothing set keeps the default", "", "", []string{"localhost:3000"}},
		{"site url on another port is trusted", "http://localhost:3100", "",
			[]string{"localhost:3000", "localhost:3100"}},
		{"site url on the default port is not duplicated", "http://localhost:3000", "",
			[]string{"localhost:3000"}},
		{"site url with a path keeps only host:port", "https://studio.example.com/app/", "",
			[]string{"localhost:3000", "studio.example.com"}},
		{"extra origins are appended and trimmed", "http://localhost:3100", " 127.0.0.1:5173 ,, localhost:3100",
			[]string{"localhost:3000", "localhost:3100", "127.0.0.1:5173"}},
		{"unparseable site url is ignored", "://nope", "", []string{"localhost:3000"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, devCSRFTrustedOrigins(tc.siteURL, tc.extra))
		})
	}
}

// A browser on the SITE_URL port must be able to complete the token dance even
// though the proxied request Host (studio:8080) never matches its Origin.
func TestCSRFGuard_SiteURLPortIsTrusted(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(csrfGuard(csrf.Protect(
		[]byte("0123456789abcdef0123456789abcdef"),
		csrf.Secure(false),
		csrf.Path("/"),
		csrf.TrustedOrigins(devCSRFTrustedOrigins("http://localhost:3100", "")),
	)))
	mutated := false
	r.POST("/thing", func(c *gin.Context) { mutated = true; c.Status(http.StatusCreated) })
	r.GET("/token", func(c *gin.Context) {
		c.Header("X-CSRF-Token", csrf.Token(c.Request))
		c.Status(http.StatusOK)
	})

	tokenRec := httptest.NewRecorder()
	tokenReq := httptest.NewRequest("GET", "/token", nil)
	tokenReq.Host = "studio:8080"
	r.ServeHTTP(tokenRec, tokenReq)

	for _, origin := range []string{"http://localhost:3100", "http://localhost:3000"} {
		mutated = false
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/thing", nil)
		req.Host = "studio:8080"
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", tokenRec.Header().Get("X-CSRF-Token"))
		for _, c := range tokenRec.Result().Cookies() {
			req.AddCookie(c)
		}
		r.ServeHTTP(w, req)
		assert.Equal(t, http.StatusCreated, w.Code, origin)
		assert.True(t, mutated, origin)
	}

	w := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/thing", nil)
	req.Host = "studio:8080"
	req.Header.Set("Origin", "http://localhost:4000")
	req.Header.Set("X-CSRF-Token", tokenRec.Header().Get("X-CSRF-Token"))
	for _, c := range tokenRec.Result().Cookies() {
		req.AddCookie(c)
	}
	r.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code, "an untrusted port is still rejected")
}

// csrfReplica is a router protected with the key a replica derives from
// its CSRF_KEY (generated when empty), as studioCSRF does.
func csrfReplica(t *testing.T, csrfKeySetting string) *gin.Engine {
	t.Helper()
	gin.SetMode(gin.TestMode)
	key, err := csrfKey(csrfKeySetting)
	require.NoError(t, err)
	r := gin.New()
	r.Use(csrfGuard(csrf.Protect(key, csrf.Secure(false), csrf.Path("/"))))
	r.POST("/thing", func(c *gin.Context) { c.Status(http.StatusCreated) })
	r.GET("/token", func(c *gin.Context) {
		c.Header("X-CSRF-Token", csrf.Token(c.Request))
		c.Status(http.StatusOK)
	})
	return r
}

// Behind a load balancer the replica that receives a form is not always the
// one that issued its token. With the same CSRF_KEY on both, the token is
// accepted; without CSRF_KEY each replica generates its own key and refuses
// the other's tokens (the cluster status warns about that).
func TestCSRFTokenAcrossReplicas(t *testing.T) {
	token, cookies := csrfTokenDance(t, csrfReplica(t, "the-same-on-every-replica"))
	w := tokenisedWrite(csrfReplica(t, "the-same-on-every-replica"), token, cookies, "POST", "/thing", nil)
	assert.Equal(t, http.StatusCreated, w.Code, "a token issued by one replica is accepted by the other")

	token, cookies = csrfTokenDance(t, csrfReplica(t, ""))
	w = tokenisedWrite(csrfReplica(t, ""), token, cookies, "POST", "/thing", nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "generated keys differ per replica")
}

// The IdP posts the SAMLResponse to the ACS from an auto-submitted form on
// its own page, with the session cookie and no CSRF token (80s9). That POST
// must reach the callback handler; the same cookie-only POST to any other
// provider's callback or to an ordinary route is still refused.
func TestCSRFGuard_SAMLACSIsExempt(t *testing.T) {
	r, mutated := newCSRFTestRouter(t)
	reached := ""
	r.POST("/auth/:id/:provider/callback", func(c *gin.Context) {
		reached = c.Param("provider")
		c.Status(http.StatusOK)
	})
	_, cookies := csrfTokenDance(t, r)

	cookieOnlyPost := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("POST", path, strings.NewReader("SAMLResponse=x&RelayState=y"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "https://idp.example")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		r.ServeHTTP(w, req)
		return w
	}

	w := cookieOnlyPost("/auth/7/saml/callback")
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "saml", reached)

	for _, path := range []string{"/auth/7/openid-connect/callback", "/auth/7/gplus/callback"} {
		reached = ""
		w := cookieOnlyPost(path)
		assert.Equal(t, http.StatusForbidden, w.Code, path)
		assert.Empty(t, reached, "%s must not reach the handler", path)
	}

	w = cookieOnlyPost("/thing")
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.False(t, *mutated)
}

func TestIsSAMLACSPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/auth/7/saml/callback":           true,
		"/auth/abc-def/saml/callback":     true,
		"/auth/7/openid-connect/callback": false,
		"/auth/7/saml":                    false,
		"/auth/7/saml/metadata":           false,
		"/auth//saml/callback":            false,
		"/auth/7/saml/callback/x":         false,
		"/auth/7/saml/callbackx":          false,
		"/x/auth/7/saml/callback":         false,
		"/api/v1/auth/7/saml/callback":    false,
		"/auth/7/SAML/callback":           false,
	} {
		assert.Equal(t, want, isSAMLACSPath(path), path)
	}
}

// A coding agent posts to its sign-in URL with no cookie and no CSRF token
// (Claude Code's gateway login, seen as a 403 from a real Studio). Only the
// three endpoints that read no session are exempt.
func TestCSRFGuard_SignInOAuthEndpointsAreExempt(t *testing.T) {
	r, _ := newCSRFTestRouter(t)
	r.POST("/x/*path", func(c *gin.Context) { c.Status(http.StatusOK) })
	_, cookies := csrfTokenDance(t, r)

	for path, want := range map[string]int{
		"/x/claude-code/oauth/device_authorization": http.StatusOK,
		"/x/claude-code/oauth/token":                http.StatusOK,
		"/x/claude-code/oauth/revoke":               http.StatusOK,
		"/x/codex/oauth/token":                      http.StatusOK,
		"/x/claude-code/oauth/authorize":            http.StatusForbidden,
		"/x/claude-code/oauth/token/more":           http.StatusForbidden,
		"/x/claude-code/managed/settings":           http.StatusForbidden,
		"/x/claude-code/more/oauth/token":           http.StatusForbidden,
		"/x//oauth/token":                           http.StatusForbidden,
		"/x/oauth/token":                            http.StatusForbidden,
	} {
		for _, withCookies := range []bool{false, true} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", path, strings.NewReader("grant_type=refresh_token"))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			if withCookies {
				for _, c := range cookies {
					req.AddCookie(c)
				}
			}
			r.ServeHTTP(w, req)
			assert.Equal(t, want, w.Code, "%s, cookies %t", path, withCookies)
		}
	}
}

// Both sides on Studio's own router with the guard on: a coding agent's calls
// need no CSRF token, and the user's approval, which the session cookie
// authenticates, is refused without one.
func TestCSRFGuard_SignInPassesAndApprovalIsGuarded(t *testing.T) {
	withDeviceGrant(t, true)
	db := apitest.SetupTestDB(t)
	require.NoError(t, models.EnsureSignInClients(db))
	service := apitest.SetupTestService(db)
	cfg := apitest.SetupTestAuthConfig(db, service)
	cfg.TestMode = false // the guard and the session check are off with it
	authService := apitest.SetupTestAuthService(db, service)
	authService.Config.TestMode = false
	frontend := fstest.MapFS{"index.html": {Data: []byte("<html></html>")}, "static/x.js": {}, "logos/logo.png": {}}
	router := NewAPI(service, true, authService, cfg, nil, frontend, nil).router

	const password = "Aa1!aa-long-password"
	hash, err := models.HashPassword(password)
	require.NoError(t, err)
	user := &models.User{Email: "approver@example.com", Name: "Approver", Password: hash, EmailVerified: true, ShowPortal: true}
	require.NoError(t, user.Create(db))
	cred := &models.Credential{Secret: "approver-secret", Active: true}
	require.NoError(t, db.Create(cred).Error)
	app := &models.App{Name: "Approver App", UserID: user.ID, CredentialID: cred.ID, IsActive: true}
	require.NoError(t, db.Create(app).Error)

	jar := map[string]*http.Cookie{}
	send := func(method, path, contentType, body, csrfToken string, cookies bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", contentType)
		if csrfToken != "" {
			req.Header.Set("X-CSRF-Token", csrfToken)
		}
		if cookies {
			for _, c := range jar {
				req.AddCookie(c)
			}
		}
		router.ServeHTTP(w, req)
		if cookies {
			for _, c := range w.Result().Cookies() {
				jar[c.Name] = c
			}
		}
		return w
	}
	const form, asJSON = "application/x-www-form-urlencoded", "application/json"
	token := send("GET", "/csrf-token", asJSON, "", "", true).Header().Get("X-CSRF-Token")
	require.NotEmpty(t, token)
	w := send("POST", "/auth/login", asJSON, `{"data":{"type":"login","attributes":{"email":"approver@example.com","password":"`+password+`"}}}`, token, true)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// The agent: no cookie, no CSRF token.
	w = send("POST", "/x/claude-code/oauth/device_authorization", form, "surface=claude_code", "", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var start DeviceAuthorizationResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &start))

	// The user's browser: signed in, but the approval needs the token too.
	approval := fmt.Sprintf(`{"user_code":%q,"decision":"approve","app_id":%d}`, start.UserCode, app.ID)
	w = send("POST", "/auth/device_decision", asJSON, approval, "", true)
	assert.Equal(t, http.StatusForbidden, w.Code, "an approval without a CSRF token: %s", w.Body.String())
	var row models.DeviceAuthorization
	require.NoError(t, db.First(&row).Error)
	assert.Equal(t, models.DeviceAuthPending, row.Status, "nothing was approved")
	w = send("POST", "/auth/device_decision", asJSON, approval, token, true)
	require.Equal(t, http.StatusNoContent, w.Code, "with it: %s", w.Body.String())

	w = send("POST", "/x/claude-code/oauth/token", form,
		url.Values{"grant_type": {services.DeviceCodeGrantType}, "device_code": {start.DeviceCode}}.Encode(), "", false)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var tok AccessTokenResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &tok))
	w = send("POST", "/x/claude-code/oauth/revoke", form, url.Values{"token": {tok.AccessToken}}.Encode(), "", false)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
