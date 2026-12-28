package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/agentkey"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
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
	api.tokenAuth = statusesService{} // min_assurance is Enterprise (znqr.288)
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
	require.NoError(t, api.service.DB.Model(&models.Credential{}).Where("id = ?", stored.CredentialID).UpdateColumn("active", true).Error)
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
	code, body = as(admin, "POST", path+"/bindings", map[string]any{"kind": "token_client", "issuer_id": 1, "tenant_id": "tenant-1", "value": "client-1"})
	assert.Equal(t, http.StatusBadRequest, code, string(body))
	assert.Contains(t, string(body), "PUT /apps/{id}/token-binding")
	code, body = as(admin, "GET", path+"/bindings", nil)
	require.Equal(t, http.StatusOK, code, string(body))
	var list AppBindingsResponse
	require.NoError(t, json.Unmarshal(body, &list))
	require.NotEmpty(t, list.Data)
	assert.Equal(t, "key", list.Data[0].Kind)
	assert.Equal(t, []string{"key"}, list.Data[0].AssuranceLevels)
	if services.EnterpriseBindingsAvailable() {
		require.Len(t, list.Data, 2)
		assert.Equal(t, []string{"attested"}, list.Data[1].AssuranceLevels)
	}
	assert.Contains(t, string(body), `"own_key":{"assurance_levels":["key"]}`, "nothing else of the key")
	assert.NotContains(t, string(body), "switched_off")
	setKey := func(on bool) {
		require.NoError(t, api.service.DB.Model(&models.Credential{}).Where("id = ?", stored.CredentialID).UpdateColumn("active", on).Error)
	}
	setKey(false)
	_, body = as(admin, "GET", path+"/bindings", nil)
	assert.Contains(t, string(body), `"own_key":{"switched_off":true,"assurance_levels":["key"]}`)
	var off AppBindingsResponse
	require.NoError(t, json.Unmarshal(body, &off))
	for _, b := range off.Data {
		assert.Equal(t, b.Kind == models.AppBindingKey, b.SwitchedOff, b.Kind)
	}
	setKey(true)
	require.NoError(t, api.service.DB.Model(&stored).UpdateColumn("credential_id", 0).Error)
	_, body = as(admin, "GET", path+"/bindings", nil)
	assert.NotContains(t, string(body), "own_key", "the App has no key")
	require.NoError(t, api.service.DB.Model(&stored).UpdateColumn("credential_id", list.Data[0].Value).Error)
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

// POST and DELETE /apps/{id}/bindings for token identities (znqr.11,
// #1603 review; spiffe and cimd znqr.121): a token_subject, entra_agent,
// spiffe or cimd binding is approved at once, so only an admin may add
// one; the same token identity under another tenant of
// the issuer is taken; and the token_client binding is only removed on its
// own route (its approval flow), never through the bindings sub-resource.
func TestAppBindings_TokenIdentitiesAdminOnly(t *testing.T) {
	api, db := setupTestAPI(t)
	defer func(prev func() bool) { services.EnterpriseBindingsAvailable = prev }(services.EnterpriseBindingsAvailable)
	services.EnterpriseBindingsAvailable = func() bool { return true }
	user := func(email string, admin bool) *models.User {
		u := &models.User{Email: email, Name: email, IsAdmin: admin}
		require.NoError(t, db.Create(u).Error)
		return u
	}
	writer, admin := user("subject-writer@tyk.io", false), user("subject-admin@tyk.io", true)
	app := func(u *models.User) uint {
		a, err := api.service.CreateApp("app of "+u.Email, "", u.ID, nil, nil, nil, nil, nil, nil)
		require.NoError(t, err)
		return a.ID
	}
	writerApp, adminApp, otherApp := app(writer), app(admin), app(admin)
	iss := &models.TokenIssuer{Name: "Entra", Slug: "entra-subjects", IssuerURL: "https://login.example.com/subjects"}
	require.NoError(t, db.Create(iss).Error)

	call := func(u *models.User, method string, appID uint, binding string, body any) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		raw, _ := json.Marshal(body)
		c.Request = httptest.NewRequest(method, "/", bytes.NewReader(raw))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(appID)}}
		c.Set("user", u)
		if method == http.MethodDelete {
			c.Params = append(c.Params, gin.Param{Key: "bindingId", Value: binding})
			api.deleteAppBinding(c)
		} else {
			api.createAppBinding(c)
		}
		return w
	}
	bind := func(u *models.User, appID uint, kind, tenant, value string) *httptest.ResponseRecorder {
		return call(u, http.MethodPost, appID, "", map[string]any{"kind": kind, "issuer_id": iss.ID, "tenant_id": tenant, "value": value})
	}

	for _, kind := range []string{models.AppBindingTokenSubject, models.AppBindingEntraAgent} {
		w := bind(writer, writerApp, kind, "t1", "id-"+kind)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s by a non-admin: %s", kind, w.Body.String())
		assert.Equal(t, "only an admin may add "+kind+" bindings", errorDetail(t, w.Body.Bytes()), "exactly, without the owner-or-admin prefix (znqr.136)")
		w = bind(admin, adminApp, kind, " ", "id-"+kind)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%s without a tenant: %s", kind, w.Body.String())
		assert.Contains(t, errorDetail(t, w.Body.Bytes()), "needs a tenant")
		w = bind(admin, adminApp, kind, "t1", "id-"+kind)
		assert.Equal(t, http.StatusCreated, w.Code, "%s by an admin: %s", kind, w.Body.String())
		w = bind(admin, otherApp, kind, "t2", "id-"+kind)
		assert.Equal(t, http.StatusConflict, w.Code, "%s already bound under another tenant: %s", kind, w.Body.String())
	}
	// SPIFFE IDs and CIMD URLs are approved at once too (znqr.121).
	for kind, value := range map[string]string{models.AppBindingSPIFFE: "spiffe://td/writer", models.AppBindingCIMD: "https://writer.example/c.json"} {
		w := call(writer, http.MethodPost, writerApp, "", map[string]any{"kind": kind, "value": value})
		assert.Equal(t, http.StatusForbidden, w.Code, "%s by a non-admin: %s", kind, w.Body.String())
		assert.Equal(t, "only an admin may add "+kind+" bindings", errorDetail(t, w.Body.Bytes()), "exactly, without the owner-or-admin prefix (znqr.136)")
		w = call(admin, http.MethodPost, adminApp, "", map[string]any{"kind": kind, "value": value})
		assert.Equal(t, http.StatusCreated, w.Code, "%s by an admin: %s", kind, w.Body.String())
	}
	bs, err := api.service.ListAppBindings(writerApp)
	require.NoError(t, err)
	assert.Empty(t, bs, "nothing was bound for the non-admin")

	// A pending token client is removed only with DELETE token-binding.
	tc := &models.AppTokenBinding{AppID: writerApp, Kind: models.AppBindingTokenClient, IssuerID: iss.ID, TenantID: "t1",
		ClientID: "pending-client", ApprovalStatus: models.TokenBindingPending}
	require.NoError(t, db.Create(tc).Error)
	w := call(writer, http.MethodDelete, writerApp, fmt.Sprint(tc.ID), nil)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "token-binding")
	var n int64
	require.NoError(t, db.Model(&models.AppTokenBinding{}).Where("id = ?", tc.ID).Count(&n).Error)
	assert.Equal(t, int64(1), n, "the token client binding is still there")
}

// znqr.121, znqr.132: POST /apps/{id}/activate-credential, POST
// /credentials/{id}/activate and PATCH /credentials/{id} with active=true
// answer 409 for a revoked or suspended agent App.
func TestActivateCredential_RevokedAgent409(t *testing.T) {
	api, db := setupTestAPI(t)
	owner := &models.User{Email: "revoked-api@tyk.io", Name: "Owner", IsAdmin: true}
	require.NoError(t, db.Create(owner).Error)
	agent, err := api.service.CreateApp("revoked", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	_, err = api.service.SetAgentStatus(agent.ID, models.AgentStatusRevoked, owner.ID)
	require.NoError(t, err)

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
	c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.ID)}}
	c.Set("user", owner)
	api.activateAppCredential(c)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// znqr.132: the credential routes refuse it too, and the key stays off.
	call := func(method string, body string, h func(*gin.Context)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(method, "/", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.CredentialID)}}
		c.Set("user", owner)
		h(c)
		return w
	}
	w = call(http.MethodPost, "", api.activateCredential)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	w = call(http.MethodPatch, `{"data":{"type":"credentials","attributes":{"active":true}}}`, api.updateCredential)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	var cred models.Credential
	require.NoError(t, db.First(&cred, agent.CredentialID).Error)
	assert.False(t, cred.Active, "the revoked agent's key stays off")

	// A suspended agent's key is refused too, and the answer says what to do.
	other, err := api.service.CreateApp("suspended", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	_, err = api.service.SetAgentStatus(other.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	agent = other
	w = call(http.MethodPost, "", api.activateCredential)
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "resume the agent instead")
	var suspended models.Credential
	require.NoError(t, db.First(&suspended, other.CredentialID).Error)
	assert.False(t, suspended.Active)

	// PATCH writes the switch only: one that leaves a suspended agent's key
	// off keeps the reason, so resuming the agent switches it on.
	require.NoError(t, db.Model(&suspended).UpdateColumn("suspended_reason", models.CredentialSuspendedAgent).Error)
	for _, attrs := range []string{`{"active":false}`, `{}`} {
		w = call(http.MethodPatch, `{"data":{"type":"credentials","attributes":`+attrs+`}}`, api.updateCredential)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	_, err = api.service.SetAgentStatus(other.ID, models.AgentStatusActive, owner.ID)
	require.NoError(t, err)
	require.NoError(t, db.First(&suspended, other.CredentialID).Error)
	assert.True(t, suspended.Active)
	w = call(http.MethodPatch, `{"data":{"type":"credentials","attributes":{"active":false}}}`, api.updateCredential)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"active":false`)
	suspended = models.Credential{}
	require.NoError(t, db.First(&suspended, other.CredentialID).Error)
	assert.False(t, suspended.Active)
}

// A switch-off whose follow-up failed is completed by repeating the PATCH:
// the App's MCP OAuth tokens end, and the reason the key is off stays.
func TestUpdateCredential_RepeatedSwitchOffEndsTheTokens(t *testing.T) {
	api, db := setupTestAPI(t)
	owner := &models.User{Email: "repeat-off@tyk.io", Name: "Owner", IsAdmin: true}
	require.NoError(t, db.Create(owner).Error)
	agent, err := api.service.CreateApp("agent", "", owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	require.NoError(t, agentkey.Approve(api.service, agent.ID))
	switchOff := func() int {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"data":{"attributes":{"active":false}}}`))
		c.Request.Header.Set("Content-Type", "application/json")
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(agent.CredentialID)}}
		c.Set("user", owner)
		api.updateCredential(c)
		return w.Code
	}
	token := func(value string) {
		t.Helper()
		require.NoError(t, db.Create(&models.AccessToken{Token: value, ClientID: "client", UserID: owner.ID, AppID: &agent.ID,
			ExpiresAt: time.Now().Add(time.Hour)}).Error)
	}
	tokens := func() (n int64) {
		t.Helper()
		require.NoError(t, db.Unscoped().Model(&models.AccessToken{}).Where("app_id = ?", agent.ID).Count(&n).Error)
		return n
	}
	key := func() models.Credential {
		t.Helper()
		var c models.Credential
		require.NoError(t, db.First(&c, agent.CredentialID).Error)
		return c
	}

	token("one")
	require.NoError(t, db.Callback().Delete().Before("gorm:delete").Register("test:fail", func(tx *gorm.DB) {
		if tx.Statement.Table == "access_tokens" {
			_ = tx.AddError(errors.New("injected"))
		}
	}))
	require.Equal(t, http.StatusInternalServerError, switchOff())
	require.NoError(t, db.Callback().Delete().Remove("test:fail"))
	require.False(t, key().Active)
	require.Equal(t, int64(1), tokens())
	require.Equal(t, http.StatusOK, switchOff())
	assert.Zero(t, tokens(), "the repeat ends them")

	// A suspended agent's: the reason stays.
	require.NoError(t, agentkey.Approve(api.service, agent.ID))
	_, err = api.service.SetAgentStatus(agent.ID, models.AgentStatusSuspended, owner.ID)
	require.NoError(t, err)
	token("two")
	require.Equal(t, http.StatusOK, switchOff())
	assert.Zero(t, tokens())
	assert.Equal(t, models.CredentialSuspendedAgent, key().SuspendedReason)
}

// unconfirmedKey has one key of every App, which Tyk has not confirmed to be
// off.
type unconfirmedKey struct{ tykmcp.Service }

func (unconfirmedKey) SyncAppGrants(context.Context, uint) error { return nil }

func (unconfirmedKey) ListCredentials(context.Context, tykmcp.CredentialFilter) (*tykmcp.CredentialList, error) {
	return &tykmcp.CredentialList{Total: 1, Credentials: []models.MCPCredentialResponse{{
		Status: models.MCPCredentialSuspended, TykConfirmed: new(bool), KeyHint: "wxyz", ConnectionName: "Prod", LastError: "no answer",
	}}}, nil
}

// Suspending and revoking an agent name the keys that may still be on;
// reactivating does not.
func TestAgentStatus_NamesTheUnconfirmedKeys(t *testing.T) {
	api, admin, _ := setupAuthzAPI(t)
	agent, err := api.service.CreateApp("bot", "", admin.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	api.service.TykMCP = unconfirmedKey{}
	for _, step := range []struct {
		action string
		named  bool
	}{{"suspend", true}, {"reactivate", false}, {"revoke", true}} {
		w := apitest.PerformAuthRequest(api.router, http.MethodPost, fmt.Sprintf("/api/v1/apps/%d/%s", agent.ID, step.action), nil, admin.APIKey)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out struct {
			Warnings []string `json:"warnings"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		if !step.named {
			assert.Empty(t, out.Warnings, step.action)
			continue
		}
		require.Len(t, out.Warnings, 1, step.action)
		assert.Contains(t, out.Warnings[0], "wxyz on Prod")
		assert.Contains(t, out.Warnings[0], "no answer", "a full administrator reads why")
	}
}
