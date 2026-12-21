package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/oauthscope"
	"github.com/TykTechnologies/midsommar/v2/services"
)

// setAppActiveRetrying flips the app's live switch, retrying the SQLite
// "database table is locked" error the shared-cache test database raises
// while the analytics goroutine for the previous request is still writing.
// The same contention is handled the same way in unregisterTestTool.
func setAppActiveRetrying(t *testing.T, service *services.Service, appID uint, active bool, userID uint) {
	t.Helper()
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		_, err = service.SetAppActive(appID, active, userID)
		if err == nil {
			return
		}
		if !strings.Contains(err.Error(), "locked") {
			break
		}
		t.Logf("Database locked during SetAppActive, retrying... (attempt %d/5)", attempt+1)
		time.Sleep(time.Duration(200*(attempt+1)) * time.Millisecond)
	}
	require.NoError(t, err)
}

// The app's live switch (apps:publish) must be enforced by the embedded
// gateway exactly as the microgateway enforces it. Before this test the
// credential validator only looked at the credential's own Active flag, so an
// app "deactivated" through the publish routes kept serving traffic on Studio.
func TestInactiveAppIsRefusedByEmbeddedGateway(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)

	f := newOAuthACLFixture(t, db)
	cred, err := f.service.GetCredentialByID(f.appA.CredentialID)
	require.NoError(t, err)

	// Active app: the app-secret bearer path reaches the tool.
	rr := httptest.NewRecorder()
	f.handler.ServeHTTP(rr, restToolRequest(t, f.toolA.Slug, cred.Secret))
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())

	setAppActiveRetrying(t, f.service, f.appA.ID, false, f.userA.ID)

	// Bearer (app secret) path.
	rr = httptest.NewRecorder()
	f.handler.ServeHTTP(rr, restToolRequest(t, f.toolA.Slug, cred.Secret))
	require.Equal(t, http.StatusForbidden, rr.Code, "body: %s", rr.Body.String())
	require.Contains(t, rr.Body.String(), "app is inactive")

	// API key path (CheckAPICredential).
	req := restToolRequest(t, f.toolA.Slug, "")
	req.Header.Set("Authorization", cred.Secret)
	rr = httptest.NewRecorder()
	f.handler.ServeHTTP(rr, req)
	require.NotEqual(t, http.StatusOK, rr.Code, "inactive app must not be served via API key; body: %s", rr.Body.String())

	// Switching it back on restores service.
	setAppActiveRetrying(t, f.service, f.appA.ID, true, f.userA.ID)
	rr = httptest.NewRecorder()
	f.handler.ServeHTTP(rr, restToolRequest(t, f.toolA.Slug, cred.Secret))
	require.Equal(t, http.StatusOK, rr.Code, "body: %s", rr.Body.String())
}

// An agent App whose agent is suspended or revoked keeps its key on when
// the key-off after the status write fails (obku). The embedded gateway
// refuses it by its agent status, as a Microgateway does, on the
// app-secret bearer path, the API key path and the OAuth token path (an
// MCP token consented for the App); an active agent and an App that is not
// an agent are served.
func TestAgentStatusIsEnforcedByEmbeddedGateway(t *testing.T) {
	db, cancel := setupTest(t)
	defer tearDownTest(db, cancel)

	f := newOAuthACLFixture(t, db)
	cred, err := f.service.GetCredentialByID(f.appA.CredentialID)
	require.NoError(t, err)

	bearer := func() *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, restToolRequest(t, f.toolA.Slug, cred.Secret))
		return rr
	}
	apiKey := func() *httptest.ResponseRecorder {
		req := restToolRequest(t, f.toolA.Slug, "")
		req.Header.Set("Authorization", cred.Secret)
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, req)
		return rr
	}
	token := f.mintOAuthToken(t, "token-agent-status", f.userA.ID, &f.appA.ID, oauthscope.MCP)
	oauth := func() *httptest.ResponseRecorder {
		// An MCP initialize: the transport answers 200 once the token is
		// let through.
		req := mcpRequest(t, f.toolA.Slug, token, map[string]interface{}{
			"jsonrpc": "2.0", "id": 0, "method": "initialize",
			"params": map[string]interface{}{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]interface{}{},
				"clientInfo":      map[string]interface{}{"name": "agent-status-test", "version": "1.0.0"},
			},
		})
		rr := httptest.NewRecorder()
		f.handler.ServeHTTP(rr, req)
		return rr
	}
	paths := map[string]func() *httptest.ResponseRecorder{"bearer": bearer, "api key": apiKey, "oauth": oauth}

	// Not an agent: served (the key is on, the App active).
	for name, call := range paths {
		rr := call()
		require.Equal(t, http.StatusOK, rr.Code, "%s, not an agent: %s", name, rr.Body.String())
	}

	for _, c := range []struct {
		status string
		served bool
	}{
		{models.AgentStatusActive, true},
		{models.AgentStatusSuspended, false},
		{models.AgentStatusRevoked, false},
		{models.AgentStatusActive, true}, // reactivated
	} {
		// The key stays on: the state a failed key-off leaves.
		require.NoError(t, db.Model(&models.App{}).Where("id = ?", f.appA.ID).UpdateColumns(map[string]any{
			"kind": models.AppKindAgent, "agent_status": c.status}).Error)
		for name, call := range paths {
			rr := call()
			if c.served {
				require.Equal(t, http.StatusOK, rr.Code, "%s, agent %s: %s", name, c.status, rr.Body.String())
				continue
			}
			require.Equal(t, http.StatusForbidden, rr.Code, "%s, agent %s: %s", name, c.status, rr.Body.String())
			// The Microgateway's answer: the identity refusal's code.
			var body ErrorResponse
			require.NoError(t, json.Unmarshal(rr.Body.Bytes(), &body))
			require.Equal(t, "agent_suspended", body.Error, "%s, agent %s: %s", name, c.status, rr.Body.String())
		}
	}
}
