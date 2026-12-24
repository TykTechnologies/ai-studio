package api

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// The cases of safeReturnPath in authRedirect.test.js, and a few more.
func TestSafeReturnPath(t *testing.T) {
	for _, path := range []string{
		"/admin/apps/222",
		"/admin/filters/new",
		"/portal/catalog/tools/3?tab=docs",
		"/admin/llms/3#models",
		"/chat/7?continue_id=abc",
		"/oauth/device?user_code=WDJB-MJHT",
		"/x/codex/oauth/authorize?state=a%2Bb&redirect_uri=http%3A%2F%2F127.0.0.1%3A1%2Fcb",
		"/admin/",
		"/admin/a%2Fb/.well-known/a..b/...",
		"/portal/x?a=/../../y",
		"/portal/x?a=https://b//c#//d",
		"/loginhelp",
		"/admin/" + strings.Repeat("a", maxReturnPath-len("/admin/")),
	} {
		assert.True(t, safeReturnPath(path), path)
	}
	for _, path := range []string{
		"",
		"/",
		"?x=1",
		"/?x=1",
		"admin/apps",
		"//evil.example/admin",
		"///evil.example",
		`/\evil.example`,
		`/admin\..\x`,
		"https://evil.example/admin",
		"javascript:alert(1)",
		"/admin\n/apps",
		"/admin\x00",
		"/admin\x7f",
		"/login",
		"/login?next=/admin",
		"/login/x",
		"/admin/../login",
		"/admin/%2E%2e/login",
		"/admin/.%2e/login#x",
		"/.//evil.example",
		"/%2e//evil.example",
		"/a/..//evil.example/x",
		"/admin/..",
		"/admin/%2e%2e",
		"/../x",
		"/..",
		"/%2E./x",
		"/admin/../../x",
		"/a//../../x",
		"/admin/../portal/apps",
		"/admin/./apps",
		"/ai-studio/../host-page",
		"/ai-studio/%2e%2E/x/codex/oauth/authorize",
		"/..%2f%2fevil.example",
		"/a/..%2Fx",
		"/%2fevil.example",
		"/a%5c..%5Cx",
		"/login%2Fx",
		"/admin//apps",
		"/../ai-studio/admin",
		"/reset-password?token=x",
		"/auth/reset-password?token=x",
		"/admin/" + strings.Repeat("a", maxReturnPath),
	} {
		assert.False(t, safeReturnPath(path), "%q", path)
	}
}

func getPage(api *API, path string, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	api.router.ServeHTTP(w, req)
	return w
}

const browserAccept = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"

var signedOutQuery = url.Values{
	"response_type": {"code"}, "client_id": {"c 1"}, "state": {"a+b/c=&d%20é"}, "scope": {"mcp"},
	"code_challenge": {strings.Repeat("x", 43)}, "code_challenge_method": {"S256"},
	"redirect_uri": {"https://client.example/cb?a=1&b=2"}, "resource": {"https://a.example", "https://b.example"},
}

// A signed-out browser that opens the authorization page goes to the login
// page, which leads back with every parameter as it was.
func TestOAuthAuthorize_SignedOutBrowser(t *testing.T) {
	api, _, _ := setupAuthzAPI(t)
	page := "/oauth/authorize?" + signedOutQuery.Encode()

	for _, base := range []string{"", "/ai-studio"} {
		api.basePath = base
		w := getPage(api, page, map[string]string{"Accept": browserAccept})
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		login, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		require.Empty(t, login.Host)
		require.Equal(t, base+"/login", login.Path)
		back := login.Query().Get("next")
		require.True(t, safeReturnPath(back))
		u, err := url.Parse(back)
		require.NoError(t, err)
		require.Equal(t, "/oauth/authorize", u.Path, "without the base path, which the login page adds")
		require.Equal(t, signedOutQuery, u.Query())
	}
}

// The same on a coding agent's own sign-in page; an unknown agent type gets
// its error, not a login page.
func TestOAuthAuthorize_SignedOutBrowserOfASignInClient(t *testing.T) {
	withDeviceGrant(t, true)
	api, admin, _ := setupAuthzAPI(t)
	require.NoError(t, models.EnsureSignInClients(api.config.DB))
	page := "/x/claude-code/oauth/authorize?" + url.Values{"response_type": {"code"}, "scope": {"llm"},
		"state": {"a+b"}, "redirect_uri": {"http://127.0.0.1:5000/callback"},
		"code_challenge": {strings.Repeat("x", 43)}, "code_challenge_method": {"S256"}}.Encode()
	w := getPage(api, page, map[string]string{"Accept": browserAccept})
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	login, err := url.Parse(w.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/login", login.Path)
	back, err := url.Parse(login.Query().Get("next"))
	require.NoError(t, err)
	require.Equal(t, "/x/claude-code/oauth/authorize", back.Path)
	want, err := url.Parse(page)
	require.NoError(t, err)
	params := want.Query()
	params.Set("client_id", "claude-code") // the address's own client
	require.Equal(t, params, back.Query())

	// Signed in, the page to come back to goes on to the consent page.
	w = getPage(api, back.String(), map[string]string{"Accept": browserAccept, "Authorization": "Bearer " + admin.APIKey})
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	require.Contains(t, w.Header().Get("Location"), "/oauth/consent?")

	require.Equal(t, http.StatusUnauthorized, getPage(api, page, nil).Code)

	w = getPage(api, "/x/nope/oauth/authorize?state=a", map[string]string{"Accept": browserAccept})
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestOAuthAuthorize_SignedOutOtherCallers(t *testing.T) {
	api, _, _ := setupAuthzAPI(t)
	page := "/oauth/authorize?" + signedOutQuery.Encode()
	for name, headers := range map[string]map[string]string{
		"no Accept":      nil,
		"anything":       {"Accept": "*/*"},
		"JSON":           {"Accept": "application/json"},
		"an unknown key": {"Accept": browserAccept, "Authorization": "Bearer nope"},
	} {
		w := getPage(api, page, headers)
		assert.Equal(t, http.StatusUnauthorized, w.Code, name)
		assert.JSONEq(t, `{"error":"Unauthorized"}`, w.Body.String(), name)
		assert.Empty(t, w.Header().Get("Location"), name)
	}
	// Other routes keep the 401 for browsers too.
	w := getPage(api, "/oauth/consent_details?auth_req_id=x", map[string]string{"Accept": browserAccept})
	assert.Equal(t, http.StatusUnauthorized, w.Code)
}

// Neither a signed-out nor a signed-in browser is ever sent to the redirect
// URI of a client that does not exist or does not have it.
func TestOAuthAuthorize_NeverToAnUnknownClient(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	client := &models.OAuthClient{ClientID: "known", ClientName: "Known", RedirectURIs: "https://client.example/cb", Scope: "mcp"}
	require.NoError(t, api.config.DB.Create(client).Error)
	for _, id := range []string{"unknown", "known"} {
		q := url.Values{"response_type": {"code"}, "client_id": {id}, "scope": {"mcp"}, "redirect_uri": {"https://evil.example/cb"},
			"code_challenge": {strings.Repeat("x", 43)}, "code_challenge_method": {"S256"}}
		w := getPage(api, "/oauth/authorize?"+q.Encode(), map[string]string{"Accept": browserAccept})
		require.Equal(t, http.StatusFound, w.Code)
		require.True(t, strings.HasPrefix(w.Header().Get("Location"), "/login?next="), w.Header().Get("Location"))

		w = getPage(api, "/oauth/authorize?"+q.Encode(), map[string]string{"Accept": browserAccept, "Authorization": "Bearer " + admin.APIKey})
		require.GreaterOrEqual(t, w.Code, 400, w.Body.String())
		require.Empty(t, w.Header().Get("Location"))
	}
}

// What cannot be a return path does not come along; the login page still
// opens.
func TestOAuthAuthorize_SignedOutTooLong(t *testing.T) {
	api, _, _ := setupAuthzAPI(t)
	w := getPage(api, "/oauth/authorize?state="+strings.Repeat("a", maxReturnPath), map[string]string{"Accept": browserAccept})
	require.Equal(t, http.StatusFound, w.Code)
	require.Equal(t, "/login", w.Header().Get("Location"))

	w = getPage(api, `/oauth/authorize?state=a\b`, map[string]string{"Accept": browserAccept})
	require.Equal(t, http.StatusFound, w.Code)
	require.Equal(t, "/login?next="+url.QueryEscape("/oauth/authorize?state=a%5Cb"), w.Header().Get("Location"))
}

type noHostUser struct{}

func (noHostUser) Authenticate(*http.Request) (*services.HostIdentity, error) { return nil, nil }

// Where a host application signs users in, the browser goes to its login.
func TestOAuthAuthorize_SignedOutHostLogin(t *testing.T) {
	api, _, _ := setupAuthzAPI(t)
	api.basePath = "/ai-studio"
	api.auth.Config.HostAuth, api.config.HostAuth = noHostUser{}, noHostUser{}
	open := func(loginURL string) *httptest.ResponseRecorder {
		api.config.HostLoginURL = loginURL
		return getPage(api, "/oauth/authorize?state=a%20b", map[string]string{"Accept": browserAccept})
	}
	require.Equal(t, "https://host.example/login?to=%2Fai-studio%2Foauth%2Fauthorize%3Fstate%3Da%2520b",
		open("https://host.example/login?to={return_to}").Header().Get("Location"))
	require.Equal(t, "/host-login", open("/host-login").Header().Get("Location"))
	require.Equal(t, http.StatusUnauthorized, open("").Code)
}
