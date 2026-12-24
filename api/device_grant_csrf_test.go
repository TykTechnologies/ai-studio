package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/csrf"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// znqr.101: the device approval endpoints take the user's session cookie,
// so the CSRF guard must cover them; otherwise a cross-site page could
// approve an attacker's user code for a signed-in user. The guard exempts
// /oauth/ (csrfGuard), which is why they live under /auth/.

// deviceCookieRoutes are the cookie-authenticated device endpoints.
var deviceCookieRoutes = []struct{ method, path string }{
	{http.MethodGet, "/auth/device_details"},
	{http.MethodPost, "/auth/device_decision"},
}

// They are registered where the CSRF guard applies, and nothing device-
// related that takes a cookie is registered under the exempt /oauth/.
func TestDeviceGrant_CookieRoutesOutsideCSRFExemptPrefix(t *testing.T) {
	a, _ := setupTestAPI(t)
	registered := map[string]string{}
	for _, r := range a.router.Routes() {
		registered[r.Method+" "+r.Path] = r.Handler
	}
	for _, rt := range deviceCookieRoutes {
		assert.Contains(t, registered, rt.method+" "+rt.path)
		assert.False(t, strings.HasPrefix(rt.path, "/oauth/"), rt.path)
	}
	for key, handler := range registered {
		if strings.Contains(key, " /oauth/") {
			assert.NotContains(t, handler, "handleDeviceDetails", key)
			assert.NotContains(t, handler, "handleDeviceDecision", key)
		}
	}
}

// The real routing table behind the real guard: a cross-site POST to the
// decision endpoint without a token is refused before any handler runs,
// and with a token it reaches the handler. (Studio disables the guard
// under TestMode, so this puts it in front of the router explicitly.)
func TestDeviceGrant_DecisionIsCSRFProtected(t *testing.T) {
	withDeviceGrant(t, true)
	a, _ := setupTestAPI(t)

	gin.SetMode(gin.TestMode)
	guarded := gin.New()
	guarded.Use(csrfGuard(csrf.Protect([]byte("0123456789abcdef0123456789abcdef"), csrf.Secure(false), csrf.Path("/"))))
	guarded.GET("/csrf-token-for-test", func(c *gin.Context) {
		c.Header("X-CSRF-Token", csrf.Token(c.Request))
		c.Status(http.StatusOK)
	})
	guarded.NoRoute(gin.WrapH(a.router))

	body := `{"user_code":"BCDF-GHJK","decision":"approve","app_id":1}`
	crossSite := func(token string, cookies []*http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/auth/device_decision", strings.NewReader(body))
		// A form post from another site: text/plain carries a JSON body
		// without a preflight.
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Origin", "https://attacker.example")
		req.AddCookie(&http.Cookie{Name: "session", Value: "victim"})
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		guarded.ServeHTTP(w, req)
		return w
	}

	w := crossSite("", nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "no token: refused by the CSRF guard")

	// With the token and its cookie (same origin) the guard lets it through
	// to the handler, which then wants a signed-in user: so the 403 above
	// was the guard, not the route.
	rec := httptest.NewRecorder()
	guarded.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/csrf-token-for-test", nil))
	token := rec.Header().Get("X-CSRF-Token")
	require.NotEmpty(t, token)
	req := httptest.NewRequest(http.MethodPost, "/auth/device_decision", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", token)
	for _, c := range rec.Result().Cookies() {
		req.AddCookie(c)
	}
	w = httptest.NewRecorder()
	guarded.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code, "with a token the guard passes it on to the route's sign-in check: %s", w.Body.String())

	// For contrast: the client-facing device endpoint is under /oauth/,
	// exempt, and not refused by the guard.
	req = httptest.NewRequest(http.MethodPost, "/oauth/device_authorization", strings.NewReader("client_id=x"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://attacker.example")
	w = httptest.NewRecorder()
	guarded.ServeHTTP(w, req)
	assert.NotEqual(t, http.StatusForbidden, w.Code, "/oauth/ is exempt: %s", w.Body.String())
}
