package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type agentAppBody struct {
	Data struct {
		ID         string `json:"id"`
		Attributes struct {
			Kind         string `json:"kind"`
			OwnerType    string `json:"owner_type"`
			AgentType    string `json:"agent_type"`
			AgentStatus  string `json:"agent_status"`
			MinAssurance string `json:"min_assurance"`
			IsActive     bool   `json:"is_active"`
		} `json:"attributes"`
	} `json:"data"`
}

// Agent Apps through the Apps API (TAS-118): create, read, update, list by
// kind, suspend, reactivate and revoke, with identity bindings; the real
// authorization chain runs, and a user without App permissions is refused
// on every new route.
func TestAgentAppsAPI(t *testing.T) {
	api, admin, member := setupAuthzAPI(t)
	as := func(u *models.User, method, path string, body any) (int, []byte) {
		w := apitest.PerformAuthRequest(api.router, method, path, body, u.APIKey)
		return w.Code, w.Body.Bytes()
	}
	app := func(attrs map[string]any) map[string]any {
		attrs["user_id"] = admin.ID
		return map[string]any{"data": map[string]any{"type": "apps", "attributes": attrs}}
	}

	code, body := as(admin, "POST", "/api/v1/apps", app(map[string]any{"name": "coder", "kind": "agent", "agent_type": "coding", "min_assurance": "jwt"}))
	require.Equal(t, http.StatusCreated, code, string(body))
	var created agentAppBody
	require.NoError(t, json.Unmarshal(body, &created))
	attrs := created.Data.Attributes
	assert.Equal(t, "agent", attrs.Kind)
	assert.Equal(t, "user", attrs.OwnerType)
	assert.Equal(t, "coding", attrs.AgentType)
	assert.Equal(t, "active", attrs.AgentStatus)
	assert.Equal(t, "jwt", attrs.MinAssurance)
	path := "/api/v1/apps/" + created.Data.ID

	for name, attrs := range map[string]map[string]any{
		"unknown kind":           {"name": "x", "kind": "robot"},
		"member kind":            {"name": "x", "kind": "project_member"},
		"agent fields on an app": {"name": "x", "agent_type": "coding"},
		"bad assurance":          {"name": "x", "kind": "agent", "min_assurance": "high"},
		"project owner, no pin":  {"name": "x", "kind": "agent", "owner_type": "project"},
	} {
		code, body := as(admin, "POST", "/api/v1/apps", app(attrs))
		assert.Equal(t, http.StatusBadRequest, code, "%s: %s", name, body)
	}
	code, body = as(admin, "POST", "/api/v1/apps", app(map[string]any{"name": "plain"}))
	require.Equal(t, http.StatusCreated, code, string(body))
	var plain agentAppBody
	require.NoError(t, json.Unmarshal(body, &plain))
	assert.Equal(t, "app", plain.Data.Attributes.Kind)
	assert.Empty(t, plain.Data.Attributes.AgentStatus)

	code, body = as(admin, "PATCH", path, app(map[string]any{"name": "coder", "min_assurance": "delegated"}))
	require.Equal(t, http.StatusOK, code, string(body))
	code, body = as(admin, "GET", path, nil)
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Contains(t, string(body), `"min_assurance":"delegated"`)
	assert.Contains(t, string(body), `"agent_type":"coding"`)
	code, body = as(admin, "PATCH", path, app(map[string]any{"name": "coder", "kind": "app"}))
	assert.Equal(t, http.StatusBadRequest, code, "the kind never changes: %s", body)
	code, body = as(admin, "PATCH", "/api/v1/apps/"+plain.Data.ID, app(map[string]any{"name": "plain", "agent_type": "x"}))
	assert.Equal(t, http.StatusBadRequest, code, string(body))

	code, body = as(admin, "GET", "/api/v1/apps?kind=agent", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	assert.Contains(t, string(body), `"name":"coder"`)
	assert.NotContains(t, string(body), `"name":"plain"`)
	code, _ = as(admin, "GET", "/api/v1/apps?kind=robot", nil)
	assert.Equal(t, http.StatusBadRequest, code)

	status := func(action string) (int, string) {
		code, body := as(admin, "POST", path+"/"+action, nil)
		var got agentAppBody
		_ = json.Unmarshal(body, &got)
		return code, got.Data.Attributes.AgentStatus
	}
	code, st := status("suspend")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, "suspended", st)
	_, st = status("reactivate")
	assert.Equal(t, "active", st)
	_, st = status("revoke")
	assert.Equal(t, "revoked", st)
	code, _ = status("reactivate")
	assert.Equal(t, http.StatusConflict, code, "revoked is final")
	code, _ = as(admin, "POST", "/api/v1/apps/"+plain.Data.ID+"/suspend", nil)
	assert.Equal(t, http.StatusBadRequest, code, "not an agent")

	// Bindings: the App's own key works in every edition; token, SPIFFE
	// and CIMD bindings need the Enterprise Edition.
	var stored models.App
	require.NoError(t, api.service.DB.First(&stored, created.Data.ID).Error)
	code, body = as(admin, "POST", path+"/bindings", map[string]any{"kind": "key", "value": fmt.Sprint(stored.CredentialID)})
	require.Equal(t, http.StatusCreated, code, string(body))
	code, body = as(admin, "POST", path+"/bindings", map[string]any{"kind": "key", "value": fmt.Sprint(stored.CredentialID)})
	assert.Equal(t, http.StatusConflict, code, string(body))
	code, body = as(admin, "POST", path+"/bindings", map[string]any{"kind": "spiffe", "value": "spiffe://td/agent"})
	if services.EnterpriseBindingsAvailable() {
		assert.Equal(t, http.StatusCreated, code, string(body))
	} else {
		assert.Equal(t, http.StatusPaymentRequired, code, string(body))
		assert.Contains(t, string(body), "Enterprise Edition")
	}
	// The token client is set with PUT token-binding, which runs the
	// enterprise checks; this route refuses it in either edition.
	code, body = as(admin, "POST", path+"/bindings", map[string]any{"kind": "token_client", "issuer_id": 1, "value": "client-1"})
	assert.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Contains(t, string(body), "PUT /apps/{id}/token-binding")
	code, body = as(admin, "GET", path+"/bindings", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var list AppBindingsResponse
	require.NoError(t, json.Unmarshal(body, &list))
	require.NotEmpty(t, list.Data)
	assert.Equal(t, "key", list.Data[0].Kind)
	code, _ = as(admin, "DELETE", fmt.Sprintf("%s/bindings/%d", path, list.Data[0].ID), nil)
	assert.Equal(t, http.StatusNoContent, code)

	// RBAC is the App's: a user without App permissions is refused.
	for _, r := range []struct{ method, path string }{
		{"POST", path + "/suspend"}, {"POST", path + "/reactivate"}, {"POST", path + "/revoke"},
		{"GET", path + "/bindings"}, {"POST", path + "/bindings"}, {"DELETE", path + "/bindings/1"},
		{"GET", "/api/v1/apps?kind=agent"},
	} {
		code, _ := as(member, r.method, r.path, map[string]any{"kind": "key", "value": "1"})
		assert.Equal(t, http.StatusForbidden, code, "%s %s", r.method, r.path)
	}
}

// POST /apps/{id}/bindings, kind oauth_client (znqr.11, x0wu): a binding
// resolves the client to one App only, so only the client's owner or an
// admin may bind it; anyone else with apps:write gets 403 and the client
// stays free for its owner.
func TestCreateAppBinding_OAuthClientOwnership(t *testing.T) {
	api, db := setupTestAPI(t)
	user := func(email string, admin bool) *models.User {
		u := &models.User{Email: email, Name: email, IsAdmin: admin}
		require.NoError(t, db.Create(u).Error)
		return u
	}
	owner, writer, admin := user("client-owner@tyk.io", false), user("app-writer@tyk.io", false), user("admin@tyk.io", true)
	app := func(u *models.User) uint {
		a, err := api.service.CreateApp("app of "+u.Email, "", u.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		return a.ID
	}
	ownerApp, writerApp, adminApp := app(owner), app(writer), app(admin)
	for _, id := range []string{"owned-1", "owned-2"} {
		require.NoError(t, db.Create(&models.OAuthClient{ClientID: id, ClientName: id, UserID: &owner.ID}).Error)
	}
	require.NoError(t, db.Create(&models.OAuthClient{ClientID: "system", ClientName: "system"}).Error)

	bind := func(u *models.User, appID uint, client string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body, _ := json.Marshal(map[string]any{"kind": models.AppBindingOAuthClient, "value": client})
		c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(appID)}}
		c.Set("user", u)
		api.createAppBinding(c)
		return w
	}

	w := bind(owner, ownerApp, "owned-1")
	assert.Equal(t, http.StatusCreated, w.Code, "the owner binds its client: %s", w.Body.String())

	w = bind(writer, writerApp, "owned-2")
	assert.Equal(t, http.StatusForbidden, w.Code, "another owner's client: %s", w.Body.String())
	w = bind(writer, writerApp, "system")
	assert.Equal(t, http.StatusForbidden, w.Code, "a client without an owner is for admins: %s", w.Body.String())
	bs, err := api.service.ListAppBindings(writerApp)
	require.NoError(t, err)
	assert.Empty(t, bs, "nothing was bound")

	w = bind(admin, adminApp, "owned-2")
	assert.Equal(t, http.StatusCreated, w.Code, "an admin binds any client: %s", w.Body.String())
}
