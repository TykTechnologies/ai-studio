package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

// The request log never shows OAuth codes, PKCE values, state, secrets or
// tokens from a query (TAS-89 QA D4).
func TestRequestLoggerRedactsOAuthQuery(t *testing.T) {
	var out bytes.Buffer
	saved := gin.DefaultWriter
	gin.DefaultWriter = &out
	defer func() { gin.DefaultWriter = saved }()

	r := gin.New()
	r.Use(requestLogger())
	r.GET("/oauth/authorize", func(c *gin.Context) { c.Status(http.StatusFound) })
	r.GET("/other", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/auth/validate-reset-token", func(c *gin.Context) { c.Status(http.StatusOK) })
	r.GET("/auth/verify-email", func(c *gin.Context) { c.Status(http.StatusOK) })

	secrets := []string{"the-code", "the-challenge", "the-verifier", "the-state", "the-secret", "the-refresh", "the-access",
		"the-reset-token", "the-verify-token", "the-api-key", "the-password", "the-git-token"}
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/oauth/authorize?response_type=code&client_id=abc"+
		"&code=the-code&code_challenge=the-challenge&code_verifier=the-verifier&state=the-state"+
		"&client_secret=the-secret&refresh_token=the-refresh&access_token=the-access&code_challenge_method=S256", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other?page=2", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/auth/validate-reset-token?token=the-reset-token", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/auth/verify-email?TOKEN=the-verify-token", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other?api_key=the-api-key&Password=the-password&page=3", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/oauth/authorize?state=%zz-the-state", nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other?revision=a1&repository="+url.QueryEscape("https://ci:the-git-token@example.com/a"), nil))

	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other?next="+url.QueryEscape(
		"/oauth/authorize?client_id=back&state=the-state&code_challenge=the-challenge"), nil))
	r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/other?next=%2Fadmin%2Fapps%3Ftab%3Dkeys", nil))

	log := out.String()
	for _, s := range secrets {
		assert.NotContains(t, log, s)
	}
	assert.Contains(t, log, "client_id=abc", "other parameters are kept")
	assert.Contains(t, log, "code_challenge_method=S256")
	assert.Contains(t, log, "code_challenge=REDACTED")
	assert.Contains(t, log, `"/other?page=2"`)
	assert.Contains(t, log, "client_id%3Dback", "the page to come back to is shown")
	assert.Contains(t, log, `"/other?next=%2Fadmin%2Fapps%3Ftab%3Dkeys"`)
	assert.Contains(t, log, `"/auth/validate-reset-token?token=REDACTED"`)
	assert.Contains(t, log, `"/other?repository=REDACTED&revision=a1"`)
	assert.Contains(t, log, "page=3", "non-secret keys next to secret ones are kept")
	assert.Contains(t, log, `"/oauth/authorize?REDACTED"`, "an unparsable query is dropped")
}

// Every level of a page inside a page would be encoded again, so a short
// address could take seconds and gigabytes.
func TestRedactQuery_NestedReturnPages(t *testing.T) {
	assert.Equal(t, "/login?next="+url.QueryEscape("/a?next=REDACTED&state=REDACTED"),
		redactQuery("/login?next="+url.QueryEscape("/a?state=s&next="+url.QueryEscape("/b?state=t"))))

	const levels = 30000
	for _, path := range []string{
		"/a" + strings.Repeat("?next=/a", levels) + "?state=the-state",
		"/a?x=1" + strings.Repeat("&next=/a?next=/b?state=the-state", levels),
	} {
		start := time.Now()
		out := redactQuery(path)
		assert.NotContains(t, out, "the-state")
		assert.Less(t, len(out), 2*len(path))
		assert.Less(t, time.Since(start), 5*time.Second)
	}
	assert.Less(t, len(redactQuery("/a"+strings.Repeat("?next=/a", levels)+"?state=s")), 100)
}
