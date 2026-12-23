//go:build !enterprise

package studio

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// A host serves Studio under /ai-studio next to its own routes, mounting the
// OAuth discovery document at the host root as RFC 8414 requires.
func TestStudioEmbeddedUnderABasePath(t *testing.T) {
	opts := newTestOptions(t)
	opts.Config.BasePath = "/ai-studio"
	s, err := New(opts)
	require.NoError(t, err)
	defer stopStudio(t, s)

	host := http.NewServeMux()
	host.Handle("/ai-studio/", s.HTTPHandler())
	host.Handle("/ai-studio", s.HTTPHandler())
	host.Handle("/.well-known/oauth-authorization-server/ai-studio", s.OAuthMetadataHandler())
	host.Handle("/.well-known/oauth-authorization-server/ai-studio/", s.OAuthMetadataHandler())
	host.HandleFunc("/host", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("host")) })
	srv := httptest.NewTLSServer(host)
	defer srv.Close()
	opts.Config.SiteURL = srv.URL + "/ai-studio"
	opts.Config.AuthServerURL = srv.URL + "/ai-studio"

	jar, err := cookiejar.New(nil)
	require.NoError(t, err)
	client := srv.Client()
	client.Jar = jar
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base, _ := url.Parse(srv.URL)
	jar.SetCookies(base, []*http.Cookie{{Name: "host_session", Value: "keep-me", Path: "/"}})

	do := func(method, path string, body []byte, header http.Header) *http.Response {
		req, err := http.NewRequest(method, srv.URL+path, bytes.NewReader(body))
		require.NoError(t, err)
		for k, v := range header {
			req.Header[k] = v
		}
		// Over TLS the CSRF check requires a same-origin Referer.
		req.Header.Set("Referer", srv.URL+"/ai-studio/")
		resp, err := client.Do(req)
		require.NoError(t, err)
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	read := func(resp *http.Response) string {
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}

	assert.Equal(t, http.StatusOK, do("GET", "/ai-studio/health", nil, nil).StatusCode)
	assert.Equal(t, http.StatusUnauthorized, do("GET", "/ai-studio/api/v1/llms", nil, nil).StatusCode)

	bare := do("GET", "/ai-studio", nil, nil)
	assert.Equal(t, http.StatusMovedPermanently, bare.StatusCode)
	assert.Equal(t, "/ai-studio/", bare.Header.Get("Location"))

	index := read(do("GET", "/ai-studio/admin/llms", nil, nil))
	assert.Contains(t, index, `<base href="/ai-studio/">`)

	var authConfig struct {
		BasePath string `json:"basePath"`
	}
	require.NoError(t, json.Unmarshal([]byte(read(do("GET", "/ai-studio/auth/config", nil, nil))), &authConfig))
	assert.Equal(t, "/ai-studio", authConfig.BasePath)

	var metadata struct {
		Issuer                string `json:"issuer"`
		AuthorizationEndpoint string `json:"authorization_endpoint"`
	}
	require.NoError(t, json.Unmarshal([]byte(read(do("GET", "/.well-known/oauth-authorization-server/ai-studio", nil, nil))), &metadata))
	assert.Equal(t, srv.URL+"/ai-studio", metadata.Issuer)
	assert.Equal(t, srv.URL+"/ai-studio/oauth/authorize", metadata.AuthorizationEndpoint)

	// The coding agents' sign-in clients are below it: Enterprise only, never
	// Studio's own metadata.
	agent := do("GET", "/.well-known/oauth-authorization-server/ai-studio/x/opencode", nil, nil)
	assert.Equal(t, http.StatusPaymentRequired, agent.StatusCode, read(agent))
	agent = do("GET", "/.well-known/oauth-authorization-server/ai-studio/x/nope", nil, nil)
	assert.Equal(t, http.StatusNotFound, agent.StatusCode, read(agent))

	// Standalone (no host mux), Studio serves the RFC 8414 path itself when a
	// proxy forwards it without the prefix, rather than the SPA fallback.
	rr := httptest.NewRecorder()
	s.HTTPHandler().ServeHTTP(rr, httptest.NewRequest("GET", "/.well-known/oauth-authorization-server/ai-studio", nil))
	require.Equal(t, http.StatusOK, rr.Code)
	assert.Contains(t, rr.Header().Get("Content-Type"), "application/json")
	metadata.Issuer = ""
	require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &metadata))
	assert.Equal(t, srv.URL+"/ai-studio", metadata.Issuer)

	// Log in: the session and CSRF cookies are scoped to the base path.
	user := &models.User{Email: "admin@example.com", Name: "Admin", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.SetPassword("Passw0rd!Passw0rd"))
	require.NoError(t, opts.DB.Create(user).Error)

	token := do("GET", "/ai-studio/csrf-token", nil, nil).Header.Get("X-CSRF-Token")
	require.NotEmpty(t, token)
	jsonHeader := http.Header{"Content-Type": {"application/json"}, "X-Csrf-Token": {token}}
	login := do("POST", "/ai-studio/auth/login", []byte(`{"data":{"type":"login","attributes":{"email":"admin@example.com","password":"Passw0rd!Passw0rd"}}}`), jsonHeader)
	require.Equal(t, http.StatusOK, login.StatusCode, read(login))
	sessionCookie := cookieNamed(login.Cookies(), "session")
	require.NotNil(t, sessionCookie)
	assert.Equal(t, "/ai-studio", sessionCookie.Path)

	assert.Equal(t, http.StatusOK, do("GET", "/ai-studio/api/v1/llms", nil, nil).StatusCode, "the session authenticates API calls under the base path")

	// Log out: Studio expires its own session, not the host's cookie.
	logout := do("POST", "/ai-studio/common/logout", nil, jsonHeader)
	require.Equal(t, http.StatusOK, logout.StatusCode, read(logout))
	for _, c := range logout.Cookies() {
		assert.NotEqual(t, "host_session", c.Name, "logout must not touch the host's cookies")
	}
	assert.Equal(t, "keep-me", cookieNamed(jar.Cookies(base), "host_session").Value)

	assert.Equal(t, "host", read(do("GET", "/host", nil, nil)), "the host's own routes are untouched")
}

func cookieNamed(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if strings.EqualFold(c.Name, name) {
			return c
		}
	}
	return nil
}

// A host that mounts only Studio's own discovery path, without the paths
// below it, keeps everything it has. Only the RFC 8414 paths of the coding
// agents' sign-in clients are missing: the host answers those itself.
func TestStudioBasePath_HostWithoutTheAgentsMetadataMount(t *testing.T) {
	opts := newTestOptions(t)
	opts.Config.BasePath = "/ai-studio"
	s, err := New(opts)
	require.NoError(t, err)
	defer stopStudio(t, s)
	opts.Config.AuthServerURL = "https://host.example.test/ai-studio"

	const wellKnown = "/.well-known/oauth-authorization-server"
	host := http.NewServeMux()
	host.Handle("/ai-studio/", s.HTTPHandler())
	host.Handle(wellKnown+"/ai-studio", s.OAuthMetadataHandler())
	host.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "the host's own 404", http.StatusNotFound) })
	get := func(path string) (int, string) {
		rr := httptest.NewRecorder()
		host.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
		return rr.Code, rr.Body.String()
	}

	code, body := get(wellKnown + "/ai-studio")
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"issuer":"https://host.example.test/ai-studio"`)
	code, body = get("/ai-studio" + wellKnown)
	assert.Equal(t, http.StatusOK, code)
	assert.Contains(t, body, `"issuer":"https://host.example.test/ai-studio"`)
	code, body = get("/ai-studio/x/opencode" + wellKnown)
	assert.Equal(t, http.StatusPaymentRequired, code, "Studio answers under /x/ (Community Edition): %s", body)

	code, body = get(wellKnown + "/ai-studio/x/opencode")
	assert.Equal(t, http.StatusNotFound, code)
	assert.Contains(t, body, "the host's own 404")
}
