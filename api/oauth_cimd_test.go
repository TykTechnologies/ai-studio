package api

import (
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthcimd"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/require"
)

// cimdServer serves client metadata documents over TLS on loopback: one
// per path, naming the path's URL as its client_id.
type cimdServer struct {
	srv      *httptest.Server
	fetches  atomic.Int32
	mu       sync.Mutex
	redirect string         // the redirect URI documents list
	grants   []string       // grant_types of the documents; none: left out
	template string         // a document file served instead, under the path's URL
	fail     bool           // answer 500
	keys     map[string]any // members of a private_key_jwt document; none: a public client
}

func newCIMDServer(t *testing.T, a *API) *cimdServer {
	s := &cimdServer{redirect: "https://agent.example.com/cb"}
	s.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.fetches.Add(1)
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.fail {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		doc := map[string]any{
			"client_id":     s.srv.URL + r.URL.Path,
			"client_name":   "Doc Agent",
			"redirect_uris": []string{s.redirect},
		}
		if s.grants != nil {
			doc["grant_types"] = s.grants
		}
		if s.keys != nil {
			doc["token_endpoint_auth_method"] = oauthcimd.AuthMethodPrivateKeyJWT
			for k, v := range s.keys {
				doc[k] = v
			}
		}
		if s.template != "" {
			doc = map[string]any{}
			b, err := os.ReadFile(s.template)
			if err != nil || json.Unmarshal(b, &doc) != nil {
				t.Errorf("document %s: %v", s.template, err)
			}
			doc["client_id"] = s.srv.URL + r.URL.Path
		}
		_ = json.NewEncoder(w).Encode(doc)
	}))
	t.Cleanup(s.srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(s.srv.Certificate())
	a.cimdFetcher = oauthcimd.NewFetcherWithOptions(oauthcimd.FetcherOptions{AllowInternal: true, RootCAs: pool})
	return s
}

func (s *cimdServer) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func cimdAuthorizeURL(clientID, redirect string) string {
	return "/oauth/authorize?response_type=code&scope=mcp&client_id=" + url.QueryEscape(clientID) +
		"&redirect_uri=" + url.QueryEscape(redirect) +
		"&code_challenge=" + testPKCEChallenge + "&code_challenge_method=S256"
}

func oauthErr(t *testing.T, body []byte) map[string]string {
	var resp map[string]string
	require.NoError(t, json.Unmarshal(body, &resp), string(body))
	return resp
}

// An https client_id names a metadata document: authorize fetches it,
// stores the client as a public, self-registered one, and uses the stored
// client until it goes stale.
func TestOAuthAuthorize_CIMDClient(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	db := apiInstance.config.DB
	user := ensureUserInDB(t, db, testUserGlobal)
	mockAuthSvc.SimulateAuthenticatedUser = user
	docs := newCIMDServer(t, apiInstance)
	clientID := docs.srv.URL + "/agent/client.json"

	w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://agent.example.com/cb"), nil, nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	require.EqualValues(t, 1, docs.fetches.Load())

	client, err := services.NewOAuthClientService(db).GetClient(clientID)
	require.NoError(t, err)
	require.Equal(t, "Doc Agent", client.ClientName)
	require.Equal(t, "", client.ClientSecret)
	require.Equal(t, "none", client.TokenEndpointAuthMethod)
	require.True(t, client.SelfRegistered)
	require.Nil(t, client.UserID)
	require.True(t, client.AllowsGrantType("refresh_token"))

	t.Run("cached while fresh", func(t *testing.T) {
		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://agent.example.com/cb"), nil, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		require.EqualValues(t, 1, docs.fetches.Load(), "a fresh client is not fetched again")
	})

	t.Run("redirect not in the document", func(t *testing.T) {
		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://evil.example.com/cb"), nil, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	})

	t.Run("stale: fetched again and updated", func(t *testing.T) {
		require.NoError(t, db.Model(&models.OAuthClient{}).Where("client_id = ?", clientID).
			UpdateColumn("updated_at", time.Now().Add(-2*services.CIMDClientTTL)).Error)
		docs.set(func() { docs.redirect = "https://agent.example.com/new-cb" })

		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://agent.example.com/cb"), nil, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, "the old redirect is gone from the document: %s", w.Body.String())
		require.EqualValues(t, 2, docs.fetches.Load())

		w = performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://agent.example.com/new-cb"), nil, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
		require.EqualValues(t, 2, docs.fetches.Load())
		var n int64
		require.NoError(t, db.Model(&models.OAuthClient{}).Where("client_id = ?", clientID).Count(&n).Error)
		require.EqualValues(t, 1, n)
	})

	t.Run("stale and the fetch fails: refused", func(t *testing.T) {
		require.NoError(t, db.Model(&models.OAuthClient{}).Where("client_id = ?", clientID).
			UpdateColumn("updated_at", time.Now().Add(-2*services.CIMDClientTTL)).Error)
		docs.set(func() { docs.fail = true })
		t.Cleanup(func() { docs.set(func() { docs.fail = false }) })

		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, "https://agent.example.com/new-cb"), nil, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		resp := oauthErr(t, w.Body.Bytes())
		require.Equal(t, "invalid_client", resp["error"])
		require.Equal(t, oauthcimd.ErrFetch.Error()+" at the client_id URL.", resp["error_description"], "the fetch detail is logged, not returned")
	})

	t.Run("consent shows the document host", func(t *testing.T) {
		pending, err := services.NewPendingAuthRequestService(db).StorePendingAuthRequest(services.StorePendingAuthRequestArgs{
			ClientID: clientID, UserID: user.ID, RedirectURI: "https://agent.example.com/new-cb", Scope: "mcp",
			ExpiresIn: 5 * time.Minute, CodeChallenge: testPKCEChallenge, CodeChallengeMethod: "S256",
		})
		require.NoError(t, err)
		w := performOAuthRequest(router, "GET", "/oauth/consent_details?auth_req_id="+pending.ID, nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var resp ConsentDetailsResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
		require.Equal(t, strings.TrimPrefix(docs.srv.URL, "https://"), resp.ClientHost)
		require.Equal(t, "Doc Agent", resp.ClientName)
	})
}

// A document that also names the device grant, as VS Code's does, is
// accepted without it: the client cannot start a device sign-in (znqr.100).
func TestOAuthAuthorize_CIMDClientNamingTheDeviceGrant(t *testing.T) {
	withDeviceGrant(t, true)
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	mockAuthSvc.SimulateAuthenticatedUser = ensureUserInDB(t, apiInstance.config.DB, testUserGlobal)
	docs := newCIMDServer(t, apiInstance)
	docs.template = "../pkg/oauthcimd/testdata/vscode.json"
	clientID := docs.srv.URL + "/oauth/client-metadata.json"

	// Both redirects of the document, the loopback one on any port.
	for _, redirect := range []string{"https://vscode.dev/redirect", "http://127.0.0.1:33418/", "http://127.0.0.1:51234/"} {
		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(clientID, redirect), nil, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	}
	client, err := services.NewOAuthClientService(apiInstance.config.DB).GetClient(clientID)
	require.NoError(t, err)
	require.Equal(t, "authorization_code refresh_token", client.GrantTypes)

	for path, form := range map[string]url.Values{
		"/oauth/device_authorization": {"client_id": {clientID}},
		"/oauth/token":                {"client_id": {clientID}, "grant_type": {services.DeviceCodeGrantType}, "device_code": {"x"}},
	} {
		w := performOAuthRequest(router, "POST", path, form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		require.Equal(t, http.StatusBadRequest, w.Code, "%s: %s", path, w.Body.String())
		require.Equal(t, "unauthorized_client", oauthErr(t, w.Body.Bytes())["error"], path)
	}
}

// Refusals before any fetch: a client_id URL the draft does not allow.
func TestOAuthAuthorize_CIMDInvalidClientID(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	mockAuthSvc.SimulateAuthenticatedUser = ensureUserInDB(t, apiInstance.config.DB, testUserGlobal)
	docs := newCIMDServer(t, apiInstance)

	for _, id := range []string{docs.srv.URL, docs.srv.URL + "/a/../client.json", docs.srv.URL + "/client.json#x"} {
		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(id, "https://agent.example.com/cb"), nil, nil)
		require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	require.EqualValues(t, 0, docs.fetches.Load())
}

// Fetches are throttled per user; a cached client does not count.
func TestOAuthAuthorize_CIMDFetchThrottle(t *testing.T) {
	apiInstance, router, _, _, _, _, mockAuthSvc := setupTestAPIWithMocks(t)
	apiInstance.authThrottle = newAuthThrottle()
	user := ensureUserInDB(t, apiInstance.config.DB, testUserGlobal)
	mockAuthSvc.SimulateAuthenticatedUser = user
	docs := newCIMDServer(t, apiInstance)

	for i := 0; i < limitCIMDFetchUser.Max; i++ {
		w := performOAuthRequest(router, "GET", cimdAuthorizeURL(fmt.Sprintf("%s/c%d", docs.srv.URL, i), "https://agent.example.com/cb"), nil, nil)
		require.Equal(t, http.StatusFound, w.Code, w.Body.String())
	}
	// A cached client is still served.
	w := performOAuthRequest(router, "GET", cimdAuthorizeURL(docs.srv.URL+"/c0", "https://agent.example.com/cb"), nil, nil)
	require.Equal(t, http.StatusFound, w.Code, w.Body.String())

	w = performOAuthRequest(router, "GET", cimdAuthorizeURL(docs.srv.URL+"/one-more", "https://agent.example.com/cb"), nil, nil)
	require.Equal(t, http.StatusTooManyRequests, w.Code, w.Body.String())
	require.EqualValues(t, limitCIMDFetchUser.Max, docs.fetches.Load(), "the refused request fetched nothing")
}

// The metadata says client_id URLs are accepted.
func TestOAuthMetadata_CIMDSupported(t *testing.T) {
	_, router, _, _, _, _, _ := setupTestAPIWithMocks(t)
	w := performOAuthRequest(router, "GET", "/.well-known/oauth-authorization-server", nil, nil)
	require.Equal(t, http.StatusOK, w.Code)
	var md map[string]any
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &md))
	require.Equal(t, true, md["client_id_metadata_document_supported"])
}
