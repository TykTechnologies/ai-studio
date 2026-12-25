package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthredirect"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Dynamic client registration accepts https, http on loopback and
// private-use schemes, and refuses everything a browser would run or read
// locally, and http to any other host.
func TestHandleRegisterOAuthClient_RedirectPolicy(t *testing.T) {
	_, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	mockAuthSvc.SimulateAuthenticatedUser = testUserGlobal

	register := func(uri string) (*http.Response, []byte) {
		w := performOAuthRequest(router, "POST", "/oauth/register_client",
			gin.H{"client_name": "Policy Client", "redirect_uris": []string{uri}, "token_endpoint_auth_method": "none"}, nil)
		return w.Result(), w.Body.Bytes()
	}

	for _, ok := range []string{
		"https://client.example.com/callback",
		"http://localhost:7070/callback",
		"http://127.0.0.1:33418/callback",
		"http://[::1]:8080/cb",
		"cursor://anysphere.cursor-retrieval/oauth/user-x/callback",
		"vscode://vscode.github-authentication/did-authenticate",
		"com.example.app:/oauth2redirect",
	} {
		resp, body := register(ok)
		require.Equal(t, http.StatusCreated, resp.StatusCode, "%s refused: %s", ok, body)
	}

	for _, bad := range []string{
		"javascript:alert(document.cookie)",
		"data:text/html,<script>alert(1)</script>",
		"file:///etc/passwd",
		"http://attacker.example.com/callback",
		"http://192.168.1.10/cb",
		"https://client.example.com/cb#fragment",
		"/relative",
		"https://good.example.com@evil.example.com/cb",
		"web+evil:/cb",
		"wss://client.example.com/cb",
		"chrome-extension://abcdefghijklmnop/cb",
		"evil:alert(1)",
		"cursorx://anysphere.cursor-mcp/oauth/callback",
	} {
		resp, body := register(bad)
		require.Equal(t, http.StatusBadRequest, resp.StatusCode, "%s accepted: %s", bad, body)
		var oe OAuthErrorResponse
		require.NoError(t, json.Unmarshal(body, &oe))
		require.Equal(t, "invalid_redirect_uri", oe.Error, bad)
	}

	// Cursor's real registration: its private-use scheme and its loopback
	// callback in one request (TAS-89 QA D4).
	w := performOAuthRequest(router, "POST", "/oauth/register_client", gin.H{
		"client_name": "Cursor", "token_endpoint_auth_method": "none",
		"redirect_uris": []string{"cursor://anysphere.cursor-mcp/oauth/callback", "http://localhost:8787/callback"},
	}, nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
}

func TestHandleRegisterOAuthClient_Allowlist(t *testing.T) {
	_, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	mockAuthSvc.SimulateAuthenticatedUser = testUserGlobal

	policy, err := oauthredirect.ParsePolicy("allowlist", "client.example.com,localhost,cursor:", "")
	require.NoError(t, err)
	conf := config.Get("")
	saved := conf.OAuthRegistration
	conf.OAuthRegistration = policy
	defer func() { conf.OAuthRegistration = saved }()

	for uri, want := range map[string]int{
		"https://client.example.com/cb":            http.StatusCreated,
		"http://localhost:7070/cb":                 http.StatusCreated,
		"cursor://anysphere.cursor-retrieval/cb":   http.StatusCreated,
		"https://elsewhere.example.com/cb":         http.StatusBadRequest,
		"vscode://vscode.github-authentication/cb": http.StatusBadRequest,
	} {
		w := performOAuthRequest(router, "POST", "/oauth/register_client",
			gin.H{"client_name": "Allowlist Client", "redirect_uris": []string{uri}}, nil)
		require.Equal(t, want, w.Code, "%s: %s", uri, w.Body.String())
	}
}

// PKCE with S256 is required at authorize.
func TestHandleOAuthAuthorize_PKCERequired(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	user := ensureUserInDB(t, apiInstance.config.DB, testUserGlobal)
	mockAuthSvc.SimulateAuthenticatedUser = user
	client, _, err := services.NewOAuthClientService(apiInstance.config.DB).CreateClient("PKCEClient", []string{"https://client.example.com/cb"}, &user.ID, "mcp")
	require.NoError(t, err)

	base := "/oauth/authorize?response_type=code&scope=mcp&client_id=" + client.ClientID +
		"&redirect_uri=" + url.QueryEscape("https://client.example.com/cb")
	for name, tc := range map[string]struct{ query, want string }{
		"no challenge":         {"", "code_challenge is required"},
		"no method (plain)":    {"&code_challenge=" + testPKCEChallenge, "code_challenge_method must be 'S256'"},
		"plain":                {"&code_challenge=" + testPKCEChallenge + "&code_challenge_method=plain", "code_challenge_method must be 'S256'"},
		"method, no challenge": {"&code_challenge_method=S256", "code_challenge is required"},
		"malformed challenge":  {"&code_challenge=short&code_challenge_method=S256", "code_challenge must be"},
	} {
		t.Run(name, func(t *testing.T) {
			w := performOAuthRequest(router, "GET", base+tc.query, nil, nil)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			var resp map[string]string
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.Equal(t, "invalid_request", resp["error"])
			require.Contains(t, resp["error_description"], tc.want)
		})
	}

	w := performOAuthRequest(router, "GET", base+"&code_challenge="+testPKCEChallenge+"&code_challenge_method=S256", nil, nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
}

// tokenFixture is a user with an app holding an active credential and a
// tool, and a confidential OAuth client.
type tokenFixture struct {
	db           *gorm.DB
	router       *gin.Engine
	user         models.User
	appID        uint
	client       *models.OAuthClient
	clientSecret string
	auth         *AuthServiceMock
	api          *API
}

const fixtureRedirect = "https://client.example.com/cb"

func newTokenFixture(t *testing.T) *tokenFixture {
	t.Helper()
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	db := apiInstance.config.DB

	user := models.User{Email: "c1-token@example.com", Name: "C1 Token", EmailVerified: true}
	require.NoError(t, user.SetPassword("password123"))
	require.NoError(t, db.Create(&user).Error)
	tool := &models.Tool{Name: "C1 Tool", Description: "C1", ToolType: models.ToolTypeREST, PrivacyScore: 5}
	require.NoError(t, db.Create(tool).Error)
	app, err := services.NewService(db).CreateApp("C1 App", "C1", user.ID, []uint{}, []uint{}, []uint{tool.ID}, nil, nil, nil)
	require.NoError(t, err)
	require.NoError(t, db.Model(&models.Credential{}).Where("id = ?", app.CredentialID).Update("active", true).Error)

	client, secret, err := services.NewOAuthClientService(db).CreateClient("C1 Client", []string{fixtureRedirect}, &user.ID, "mcp")
	require.NoError(t, err)
	return &tokenFixture{db: db, router: router, user: user, appID: app.ID, client: client, clientSecret: secret, auth: mockAuthSvc, api: apiInstance}
}

// code issues an authorization code bound to challenge (method S256 when
// challenge is set, none otherwise).
func (f *tokenFixture) code(t *testing.T, challenge string) string {
	t.Helper()
	method := ""
	if challenge != "" {
		method = "S256"
	}
	appID := f.appID
	_, code, err := services.NewAuthCodeService(f.db).CreateAuthCode(services.CreateAuthCodeArgs{
		ClientID: f.client.ClientID, UserID: f.user.ID, RedirectURI: fixtureRedirect, Scope: "mcp",
		ExpiresIn: 10 * time.Minute, CodeChallenge: challenge, CodeChallengeMethod: method, AppID: &appID,
	})
	require.NoError(t, err)
	return code
}

func (f *tokenFixture) token(form url.Values, headers map[string]string) (int, OAuthErrorResponse, string) {
	h := map[string]string{"Content-Type": "application/x-www-form-urlencoded"}
	for k, v := range headers {
		h[k] = v
	}
	w := performOAuthRequest(f.router, "POST", "/oauth/token", form.Encode(), h)
	var oe OAuthErrorResponse
	_ = json.Unmarshal(w.Body.Bytes(), &oe)
	return w.Code, oe, w.Body.String()
}

func (f *tokenFixture) form(code, verifier string) url.Values {
	v := url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {fixtureRedirect},
		"client_id": {f.client.ClientID}, "client_secret": {f.clientSecret},
	}
	if verifier != "" {
		v.Set("code_verifier", verifier)
	}
	return v
}

func TestHandleOAuthToken_PKCERequired(t *testing.T) {
	f := newTokenFixture(t)

	status, oe, body := f.token(f.form(f.code(t, testPKCEChallenge), ""), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error, "no verifier")

	status, oe, body = f.token(f.form(f.code(t, ""), testPKCEVerifier), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error, "code issued without a challenge")

	wrong := strings.Repeat("a", 43)
	status, oe, body = f.token(f.form(f.code(t, testPKCEChallenge), wrong), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error, "wrong verifier")

	status, _, body = f.token(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), nil)
	require.Equal(t, http.StatusOK, status, body)
}

func basicHeader(id, secret string) map[string]string {
	raw := url.QueryEscape(id) + ":" + url.QueryEscape(secret)
	return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(raw))}
}

func TestHandleOAuthToken_ClientSecretBasic(t *testing.T) {
	f := newTokenFixture(t)
	// The fixture's client registered client_secret_post; this one uses Basic.
	require.NoError(t, f.db.Model(f.client).Update("token_endpoint_auth_method", "client_secret_basic").Error)

	basicForm := func(code string, withClientID bool) url.Values {
		v := f.form(code, testPKCEVerifier)
		v.Del("client_secret")
		if !withClientID {
			v.Del("client_id")
		}
		return v
	}

	// Accepted, with or without client_id repeated in the body.
	status, _, body := f.token(basicForm(f.code(t, testPKCEChallenge), false), basicHeader(f.client.ClientID, f.clientSecret))
	require.Equal(t, http.StatusOK, status, body)
	status, _, body = f.token(basicForm(f.code(t, testPKCEChallenge), true), basicHeader(f.client.ClientID, f.clientSecret))
	require.Equal(t, http.StatusOK, status, body)

	// Wrong secret.
	status, oe, body := f.token(basicForm(f.code(t, testPKCEChallenge), false), basicHeader(f.client.ClientID, "wrong"))
	require.Equal(t, http.StatusUnauthorized, status, body)
	require.Equal(t, "invalid_client", oe.Error)

	// Two methods at once.
	status, oe, body = f.token(f.form(f.code(t, testPKCEChallenge), testPKCEVerifier), basicHeader(f.client.ClientID, f.clientSecret))
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_request", oe.Error)

	// client_id in the body naming another client.
	other := basicForm(f.code(t, testPKCEChallenge), true)
	other.Set("client_id", "someone-else")
	status, oe, body = f.token(other, basicHeader(f.client.ClientID, f.clientSecret))
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_request", oe.Error)

	// Undecodable Basic credentials.
	status, oe, body = f.token(basicForm(f.code(t, testPKCEChallenge), true), map[string]string{"Authorization": "Basic !!!"})
	require.Equal(t, http.StatusUnauthorized, status, body)
	require.Equal(t, "invalid_client", oe.Error)
}

// A code is exchanged once: of concurrent token requests with the same
// code exactly one gets a token, and a later replay gets invalid_grant.
func TestHandleOAuthToken_CodeRedeemedOnce(t *testing.T) {
	f := newTokenFixture(t)
	code := f.code(t, testPKCEChallenge)

	const n = 8
	statuses := make([]int, n)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			statuses[i], _, _ = f.token(f.form(code, testPKCEVerifier), nil)
		}(i)
	}
	close(start)
	wg.Wait()

	ok := 0
	for _, s := range statuses {
		if s == http.StatusOK {
			ok++
		} else {
			require.Equal(t, http.StatusBadRequest, s)
		}
	}
	require.Equal(t, 1, ok, "statuses: %v", statuses)

	status, oe, body := f.token(f.form(code, testPKCEVerifier), nil)
	require.Equal(t, http.StatusBadRequest, status, body)
	require.Equal(t, "invalid_grant", oe.Error)
}

// The token endpoint's logs never carry the code, the verifier, the
// challenge or the redirect URI, whatever path a request takes.
func TestHandleOAuthToken_LogsNoSecrets(t *testing.T) {
	f := newTokenFixture(t)

	var buf bytes.Buffer
	savedOut, savedFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(savedOut); log.SetFlags(savedFlags) }()

	code := f.code(t, testPKCEChallenge)
	wrongVerifier := strings.Repeat("v", 50)
	f.token(f.form(code, wrongVerifier), nil)                            // PKCE failure
	f.token(f.form(code, testPKCEVerifier), nil)                         // success
	f.token(f.form(code, testPKCEVerifier), nil)                         // replay
	f.token(f.form("not-a-real-code-0123456789", testPKCEVerifier), nil) // unknown code
	mismatch := f.form(f.code(t, testPKCEChallenge), testPKCEVerifier)
	mismatch.Set("redirect_uri", "https://client.example.com/other-cb")
	f.token(mismatch, nil)                                // redirect mismatch
	f.token(f.form(f.code(t, ""), testPKCEVerifier), nil) // no challenge on the code

	logs := buf.String()
	require.NotEmpty(t, logs, "the failing paths should have logged something")
	for _, secret := range []string{code, testPKCEVerifier, wrongVerifier, testPKCEChallenge, "not-a-real-code-0123456789", fixtureRedirect, "other-cb"} {
		require.NotContains(t, logs, secret)
	}
}

// The consent details carry where the code will be sent, flagging
// loopback and custom-scheme redirects.
func TestHandleGetConsentDetails_RedirectHost(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	db := apiInstance.config.DB
	user := ensureUserInDB(t, db, testUserGlobal)
	mockAuthSvc.SimulateAuthenticatedUser = user

	for _, tc := range []struct {
		uri, host, kind string
		warn            bool
	}{
		{"https://client.example.com/cb", "client.example.com", "https", false},
		{"http://127.0.0.1:33418/callback", "127.0.0.1:33418", "loopback", true},
		{"cursor://anysphere.cursor-retrieval/oauth/cb", "cursor://anysphere.cursor-retrieval", "custom_scheme", true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			client, _, err := services.NewOAuthClientService(db).CreateClient("Consent "+tc.kind, []string{tc.uri}, &user.ID, "mcp")
			require.NoError(t, err)
			pending, err := services.NewPendingAuthRequestService(db).StorePendingAuthRequest(services.StorePendingAuthRequestArgs{
				ClientID: client.ClientID, UserID: user.ID, RedirectURI: tc.uri, Scope: "mcp",
				ExpiresIn: 5 * time.Minute, CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256",
			})
			require.NoError(t, err)

			w := performOAuthRequest(router, "GET", "/oauth/consent_details?auth_req_id="+pending.ID, nil, nil)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var resp ConsentDetailsResponse
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
			require.Equal(t, tc.uri, resp.RedirectURI)
			require.Equal(t, tc.host, resp.RedirectHost)
			require.Equal(t, tc.kind, resp.RedirectKind)
			require.Equal(t, tc.warn, resp.RedirectWarning)
		})
	}
}

// A client registered before the redirect policy, with a redirect URI the
// policy refuses, is refused at authorize (never redirected to) and at the
// token endpoint.
func TestOAuth_ExistingClientWithRefusedRedirect(t *testing.T) {
	f := newTokenFixture(t)
	apiUser := f.user
	f.auth.SimulateAuthenticatedUser = &apiUser
	for _, bad := range []string{"javascript:alert(document.cookie)", "data:text/html;x", "http://legacy.example.com/cb"} {
		t.Run(bad, func(t *testing.T) {
			legacy := &models.OAuthClient{ClientID: "legacy-" + strings.SplitN(bad, ":", 2)[0], ClientName: "Legacy", RedirectURIs: bad, UserID: &apiUser.ID, Scope: "mcp"}
			require.NoError(t, f.db.Create(legacy).Error)

			authURL := "/oauth/authorize?response_type=code&scope=mcp&client_id=" + legacy.ClientID +
				"&redirect_uri=" + url.QueryEscape(bad) + "&code_challenge=" + testPKCEChallenge + "&code_challenge_method=S256"
			w := performOAuthRequest(f.router, "GET", authURL, nil, nil)
			require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			require.Empty(t, w.Header().Get("Location"))
			require.Contains(t, w.Body.String(), "re-register the client")

			appID := f.appID
			_, code, err := services.NewAuthCodeService(f.db).CreateAuthCode(services.CreateAuthCodeArgs{
				ClientID: legacy.ClientID, UserID: apiUser.ID, RedirectURI: bad, Scope: "mcp",
				ExpiresIn: time.Minute, CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256", AppID: &appID,
			})
			require.NoError(t, err)
			status, oe, body := f.token(url.Values{
				"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {bad},
				"client_id": {legacy.ClientID}, "code_verifier": {testPKCEVerifier},
			}, nil)
			require.Equal(t, http.StatusBadRequest, status, body)
			require.Equal(t, "invalid_grant", oe.Error)
		})
	}
}

// A consent request stored before the policy was enforced at authorize is
// never redirected to a refused URI.
func TestHandleSubmitConsent_RefusedRedirectNotFollowed(t *testing.T) {
	f := newTokenFixture(t)
	user := f.user
	f.auth.SimulateAuthenticatedUser = &user
	pending, err := services.NewPendingAuthRequestService(f.db).StorePendingAuthRequest(services.StorePendingAuthRequestArgs{
		ClientID: f.client.ClientID, UserID: user.ID, RedirectURI: "javascript:alert(1)", Scope: "mcp",
		ExpiresIn: 5 * time.Minute, CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)

	w := performOAuthRequest(f.router, "POST", "/oauth/submit_consent",
		url.Values{"auth_req_id": {pending.ID}, "decision": {"denied"}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	require.Empty(t, w.Header().Get("Location"))
}

// consent stores an authorization request of the fixture's client, runs
// before (nil: nothing) and submits the decision.
func (f *tokenFixture) consent(t *testing.T, state string, form url.Values, before func()) *httptest.ResponseRecorder {
	t.Helper()
	user := f.user
	f.auth.SimulateAuthenticatedUser = &user
	pending, err := services.NewPendingAuthRequestService(f.db).StorePendingAuthRequest(services.StorePendingAuthRequestArgs{
		ClientID: f.client.ClientID, UserID: user.ID, RedirectURI: fixtureRedirect, Scope: "mcp", State: state,
		ExpiresIn: 5 * time.Minute, CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256",
	})
	require.NoError(t, err)
	if before != nil {
		before()
	}
	form.Set("auth_req_id", pending.ID)
	return performOAuthRequest(f.router, "POST", "/oauth/submit_consent", form.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
}

// Every refusal sent to the client carries its state (RFC 6749 4.1.2.1).
func TestHandleSubmitConsent_ErrorsCarryState(t *testing.T) {
	app := func(id uint) string { return strconv.FormatUint(uint64(id), 10) }
	for name, tc := range map[string]struct {
		// prepare returns the form; before runs once the request is stored.
		prepare   func(t *testing.T, f *tokenFixture) url.Values
		before    func(t *testing.T, f *tokenFixture)
		code, say string
	}{
		"denied": {
			prepare: func(*testing.T, *tokenFixture) url.Values { return url.Values{"decision": {"denied"}} },
			code:    "access_denied", say: "denied the request",
		},
		"no App chosen": {
			prepare: func(*testing.T, *tokenFixture) url.Values { return url.Values{"decision": {"approved"}} },
			code:    "invalid_request", say: "App selection is required",
		},
		"unknown App": {
			prepare: func(*testing.T, *tokenFixture) url.Values {
				return url.Values{"decision": {"approved"}, "selected_app_id": {"99999"}}
			},
			code: "invalid_request", say: "not found",
		},
		"App of another user": {
			prepare: func(t *testing.T, f *tokenFixture) url.Values {
				other := models.User{Email: "c1-other@example.com", Name: "Other"}
				require.NoError(t, f.db.Create(&other).Error)
				require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("user_id", other.ID).Error)
				return url.Values{"decision": {"approved"}, "selected_app_id": {app(f.appID)}}
			},
			code: "access_denied", say: "permission",
		},
		"inactive App": {
			prepare: func(t *testing.T, f *tokenFixture) url.Values {
				require.NoError(t, f.db.Model(&models.App{}).Where("id = ?", f.appID).Update("is_active", false).Error)
				return url.Values{"decision": {"approved"}, "selected_app_id": {app(f.appID)}}
			},
			code: "invalid_request", say: "inactive",
		},
		"App without tools": {
			prepare: func(t *testing.T, f *tokenFixture) url.Values {
				require.NoError(t, f.db.Exec("DELETE FROM app_tools WHERE app_id = ?", f.appID).Error)
				return url.Values{"decision": {"approved"}, "selected_app_id": {app(f.appID)}}
			},
			code: "invalid_request", say: "no tools",
		},
		"project outside a sign-in": {
			prepare: func(_ *testing.T, f *tokenFixture) url.Values {
				return url.Values{"decision": {"approved"}, "selected_app_id": {app(f.appID)}, "project_id": {"1"}}
			},
			code: "invalid_request", say: "project_id",
		},
		"code not stored": {
			prepare: func(_ *testing.T, f *tokenFixture) url.Values {
				return url.Values{"decision": {"approved"}, "selected_app_id": {app(f.appID)}}
			},
			before: func(t *testing.T, f *tokenFixture) {
				require.NoError(t, f.db.Migrator().DropTable(&models.AuthCode{}))
			},
			code: "server_error", say: "authorization code",
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newTokenFixture(t)
			w := f.consent(t, "xyz 1&2", tc.prepare(t, f), func() {
				if tc.before != nil {
					tc.before(t, f)
				}
			})
			require.Equal(t, http.StatusFound, w.Code, w.Body.String())
			loc, err := url.Parse(w.Header().Get("Location"))
			require.NoError(t, err)
			q := loc.Query()
			loc.RawQuery = ""
			require.Equal(t, fixtureRedirect, loc.String())
			require.Equal(t, tc.code, q.Get("error"))
			require.Contains(t, q.Get("error_description"), tc.say)
			require.Equal(t, []string{"xyz 1&2"}, q["state"])
			require.False(t, q.Has("code"))
		})
	}

	t.Run("no state sent, none returned", func(t *testing.T) {
		f := newTokenFixture(t)
		w := f.consent(t, "", url.Values{"decision": {"denied"}}, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		loc, err := url.Parse(w.Header().Get("Location"))
		require.NoError(t, err)
		require.False(t, loc.Query().Has("state"))
	})
}

// Neither an approval nor a refusal is sent to an address that is not, or
// cannot be checked to be, on the client's current list.
func TestHandleSubmitConsent_UnvalidatedRedirectNotFollowed(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(t *testing.T, f *tokenFixture)
		want   int
	}{
		"address taken off the list": {func(t *testing.T, f *tokenFixture) {
			require.NoError(t, f.db.Model(&models.OAuthClient{}).Where("client_id = ?", f.client.ClientID).
				Update("redirect_uris", "https://client.example.com/other").Error)
		}, http.StatusBadRequest},
		"client removed": {func(t *testing.T, f *tokenFixture) {
			require.NoError(t, f.db.Where("client_id = ?", f.client.ClientID).Delete(&models.OAuthClient{}).Error)
		}, http.StatusBadRequest},
		"client unreadable": {func(t *testing.T, f *tokenFixture) {
			require.NoError(t, f.db.Migrator().DropTable(&models.OAuthClient{}))
		}, http.StatusInternalServerError},
	} {
		for _, decision := range []string{"approved", "denied"} {
			t.Run(name+", "+decision, func(t *testing.T) {
				f := newTokenFixture(t)
				w := f.consent(t, "s", url.Values{"decision": {decision}, "selected_app_id": {strconv.FormatUint(uint64(f.appID), 10)}},
					func() { tc.before(t, f) })
				require.Equal(t, tc.want, w.Code, w.Body.String())
				require.Empty(t, w.Header().Get("Location"))
			})
		}
	}
}
