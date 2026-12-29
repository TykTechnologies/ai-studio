//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// leadProject creates a project with lead as its Lead.
func (f *rbacFixture) leadProject(t *testing.T, name, code string, lead *models.User) uint {
	t.Helper()
	w := f.do("POST", "/api/v1/projects", map[string]interface{}{"data": map[string]interface{}{"attributes": map[string]interface{}{"name": name, "budget_code": code}}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var created struct {
		Data struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	w = f.do("PUT", "/api/v1/projects/"+created.Data.ID+"/roles", map[string]interface{}{
		"data": []map[string]interface{}{{"user_id": lead.ID, "role": "lead"}}}, f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return uintFromString(t, created.Data.ID)
}

// Agents registered in the portal without a token client, through the real
// projects service and the approval routes (znqr.275): the approvals list
// shows them, approving answers the SPIFFE ID's binding (null for a
// generated key) and makes them live, rejecting deletes a standalone agent
// and revokes a project's.
func TestPortalAgentApproval_WithoutTokenClient(t *testing.T) {
	f := setupRBACFixture(t)
	projectID := f.leadProject(t, "Bots", "BOT-1", f.viewer)

	listed := func(name string) bool {
		w := f.do("GET", "/api/v1/apps?all=true&token_approval=pending", nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data []struct {
				Attributes struct {
					Name     string `json:"name"`
					Awaiting bool   `json:"awaiting_portal_approval"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		for _, a := range body.Data {
			if a.Attributes.Name == name {
				assert.True(t, a.Attributes.Awaiting, name)
				return true
			}
		}
		return false
	}

	for _, tc := range []struct {
		name   string
		spiffe bool
		member bool
	}{
		{"standalone, SPIFFE", true, false},
		{"member, SPIFFE", true, true},
		{"member, key", false, true},
	} {
		for _, verb := range []string{"approve", "reject"} {
			t.Run(tc.name+": "+verb, func(t *testing.T) {
				name := tc.name + ": " + verb
				id := fmt.Sprintf("spiffe://example.org/%s/%t", verb, tc.member)
				body := keyAgent(name)
				if tc.spiffe {
					body = spiffeAgent(name, id, nil)
				}
				if tc.member {
					body["project_id"] = projectID
				}
				w := f.do("POST", "/common/agent-identities", body, f.viewer)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				var reg PortalAgentRegisteredBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
				assert.Equal(t, !tc.spiffe, reg.Key != nil)
				require.True(t, listed(name))
				appID := reg.Data.ID

				w = f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/%s", appID, verb), nil, f.owner)
				app, err := f.api.service.GetAppByID(appID)
				if verb == "reject" {
					require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
					if !tc.member {
						assert.Error(t, err, "deleted")
						return
					}
					require.NoError(t, err)
					assert.Equal(t, models.AgentStatusRevoked, app.AgentStatus)
					assert.False(t, app.Credential.Active)
				} else {
					require.Equal(t, http.StatusOK, w.Code, w.Body.String())
					require.NoError(t, err)
					assert.True(t, app.IsActive)
					assert.True(t, app.Credential.Active)
					assert.Equal(t, models.AgentStatusActive, app.AgentStatus)
					var got struct {
						Data *models.AppTokenBinding `json:"data"`
					}
					require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
					if tc.spiffe {
						require.NotNil(t, got.Data)
						assert.Equal(t, id, got.Data.ClientID)
						assert.Equal(t, models.TokenBindingApproved, got.Data.ApprovalStatus)
					} else {
						assert.Nil(t, got.Data)
					}
				}
				assert.False(t, services.IsPortalAgentRegistered(app))
				assert.False(t, listed(name))
				w = f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/%s", appID, verb), nil, f.owner)
				assert.Equal(t, http.StatusConflict, w.Code, "decided already: %s", w.Body.String())
			})
		}
	}
}

// Approving a SPIFFE ID takes an administrator on every path that approves
// an agent: publish on apps (the Editor) is refused with the reason, and
// changes nothing. The same Editor approves an agent with a generated key.
func TestPortalAgentApproval_SPIFFENeedsAnAdministrator(t *testing.T) {
	f := setupRBACFixture(t)
	projectID := f.leadProject(t, "Bots", "BOT-1", f.viewer)
	svc := f.api.service
	const refusal = "an administrator must approve a SPIFFE ID"

	register := func(t *testing.T, name string, spiffe, member bool) uint {
		body := keyAgent(name)
		if spiffe {
			body = spiffeAgent(name, "spiffe://example.org/"+strings.ReplaceAll(name, " ", "-"), nil)
		}
		if member {
			body["project_id"] = projectID
		}
		w := f.do("POST", "/common/agent-identities", body, f.viewer)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var reg PortalAgentRegisteredBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
		return reg.Data.ID
	}
	spiffeStatus := func(t *testing.T, appID uint) string {
		var b models.AppTokenBinding
		require.NoError(t, svc.DB.Where("app_id = ? AND kind = ?", appID, models.AppBindingSPIFFE).First(&b).Error)
		return b.ApprovalStatus
	}
	waiting := func(t *testing.T, appID uint, name string, member bool) {
		app, err := svc.GetAppByID(appID)
		require.NoError(t, err)
		assert.Equal(t, name, app.Name, "nothing is saved")
		assert.Equal(t, member, app.IsActive)
		assert.False(t, app.Credential.Active)
		if member {
			assert.Equal(t, models.AgentStatusSuspended, app.AgentStatus)
		}
		flags, _ := app.Metadata[services.AppGovernanceFlagsKey].(map[string]interface{})
		assert.Len(t, flags, 2)
		assert.Contains(t, flags, services.TokenClientPendingApprovalFlag)
		assert.Contains(t, flags, services.PortalAgentRegisteredFlag)
		assert.Equal(t, models.TokenBindingPending, spiffeStatus(t, appID))
	}
	live := func(t *testing.T, appID uint) {
		app, err := svc.GetAppByID(appID)
		require.NoError(t, err)
		assert.True(t, app.IsActive)
		assert.True(t, app.Credential.Active)
		assert.Equal(t, models.AgentStatusActive, app.AgentStatus)
		assert.NotContains(t, app.Metadata, services.AppGovernanceFlagsKey)
	}
	attrs := func(m map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"data": map[string]interface{}{"type": "apps", "attributes": m}}
	}

	type path struct {
		name   string
		member bool
		do     func(appID uint, as *models.User) *httptest.ResponseRecorder
		bulk   bool // 200 with the result per App
	}
	post := func(suffix string) func(uint, *models.User) *httptest.ResponseRecorder {
		return func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("POST", fmt.Sprintf("/api/v1/apps/%d/%s", appID, suffix), nil, as)
		}
	}
	for _, p := range []path{
		{name: "approve", do: post("token-binding/approve")},
		{name: "approve a member", member: true, do: post("token-binding/approve")},
		{name: "set a member active", member: true, do: func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("PATCH", fmt.Sprintf("/api/v1/projects/%d/members/agents/%d", projectID, appID),
				map[string]interface{}{"data": map[string]interface{}{"status": "active"}}, as)
		}},
		{name: "activate", do: post("activate")},
		{name: "update", do: func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("PATCH", fmt.Sprintf("/api/v1/apps/%d", appID), attrs(map[string]interface{}{"name": "Renamed", "is_active": true}), as)
		}},
		{name: "bulk activate", bulk: true, do: func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("POST", "/api/v1/apps/bulk", map[string]interface{}{"action": "activate", "ids": []uint{appID}}, as)
		}},
	} {
		t.Run(p.name, func(t *testing.T) {
			appID := register(t, p.name, true, p.member)
			w := p.do(appID, f.editor)
			assert.Contains(t, w.Body.String(), refusal)
			if p.bulk {
				assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
			} else {
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			}
			waiting(t, appID, p.name, p.member)

			w = p.do(appID, f.owner)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), refusal)
			live(t, appID)
			assert.Equal(t, models.TokenBindingApproved, spiffeStatus(t, appID))
		})
	}

	// A plugin has no administrator behind it. Neither flag goes, and the
	// one it raises with the activation is not raised.
	t.Run("plugin", func(t *testing.T) {
		appID := register(t, "plugin", true, false)
		active := true
		for _, flags := range []map[string]string{nil, {"reviewed": "yes"}, {services.TokenClientPendingApprovalFlag: ""}} {
			_, _, err := svc.SetAppGovernanceState(appID, &active, flags, "reviewed", "plugin:1")
			assert.ErrorIs(t, err, services.ErrSPIFFEApprovalNeedsAdmin)
			waiting(t, appID, "plugin", false)
		}
	})

	t.Run("a generated key", func(t *testing.T) {
		appID := register(t, "key", false, true)
		w := post("token-binding/approve")(appID, f.editor)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		live(t, appID)
	})
}

// An agent that awaits approval is shown and listed as that, in the portal
// and for administrators, never as active (how a user's agent is stored until
// then) or suspended (a project's). Reactivating it is refused; approving and
// rejecting it moves it on.
func TestPortalAgentApproval_ShownAndListedAsAwaiting(t *testing.T) {
	f := setupRBACFixture(t)
	require.NoError(t, f.api.service.DB.AutoMigrate(&models.ProxyLog{}, &models.MCPCallRecord{}))
	projectID := f.leadProject(t, "Bots", "BOT-1", f.viewer)

	ids := map[string]uint{}
	register := func(name string, body map[string]interface{}) {
		w := f.do("POST", "/common/agent-identities", body, f.viewer)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var reg PortalAgentRegisteredBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
		ids[name] = reg.Data.ID
	}
	inProject := func(body map[string]interface{}) map[string]interface{} {
		body["project_id"] = projectID
		return body
	}
	register("own key", keyAgent("own key"))
	register("own SPIFFE", spiffeAgent("own SPIFFE", "spiffe://example.org/own", nil))
	register("member key", inProject(keyAgent("member key")))
	register("member SPIFFE", inProject(spiffeAgent("member SPIFFE", "spiffe://example.org/member", nil)))

	// listed reads a status in pages of one, and checks the total and that
	// each agent says whether it awaits approval.
	type item struct {
		name     string
		awaiting bool
	}
	read := func(path string, portal bool) (int, []item) {
		w := f.do("GET", path, nil, map[bool]*models.User{true: f.viewer, false: f.owner}[portal])
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var out []item
		if portal {
			var body PortalAgentsBody
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
			for _, a := range body.Data {
				out = append(out, item{a.Name, a.AwaitingApproval})
			}
			return int(body.Meta.Total), out
		}
		var body struct {
			Data []struct {
				Attributes struct {
					Name     string `json:"name"`
					Awaiting bool   `json:"awaiting_approval"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		for _, a := range body.Data {
			out = append(out, item{a.Attributes.Name, a.Attributes.Awaiting})
		}
		total, err := strconv.Atoi(w.Header().Get("X-Total-Count"))
		require.NoError(t, err)
		return total, out
	}
	assertListed := func(when, status string, want ...string) {
		t.Helper()
		for path, portal := range map[string]bool{
			"/common/agent-identities?page_size=1&status=":      true,
			"/api/v1/apps?kind=agent&page_size=1&agent_status=": false,
		} {
			got := []string{}
			for page := 1; page <= len(want)+1; page++ {
				total, items := read(fmt.Sprintf("%s%s&page=%d", path, status, page), portal)
				assert.Equal(t, len(want), total, "%s: %s%s", when, path, status)
				for _, i := range items {
					got = append(got, i.name)
					assert.Equal(t, status == "awaiting_approval", i.awaiting, "%s: %s%s: %s", when, path, status, i.name)
				}
			}
			assert.ElementsMatch(t, want, got, "%s: %s%s", when, path, status)
		}
	}
	shown := func(name string) (awaiting bool, status string) {
		t.Helper()
		w := f.do("GET", fmt.Sprintf("/api/v1/apps/%d", ids[name]), nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data AppResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return body.Data.Attributes.AwaitingApproval, body.Data.Attributes.AgentStatus
	}
	post := func(name, action string) *httptest.ResponseRecorder {
		return f.do("POST", fmt.Sprintf("/api/v1/apps/%d/%s", ids[name], action), nil, f.owner)
	}

	assertListed("registered", "awaiting_approval", "own key", "own SPIFFE", "member key", "member SPIFFE")
	assertListed("registered", "active")
	assertListed("registered", "suspended")
	for name := range ids {
		awaiting, status := shown(name)
		assert.True(t, awaiting, name)
		w := post(name, "reactivate")
		assert.Equal(t, http.StatusConflict, w.Code, "%s: %s", name, w.Body.String())
		if !strings.HasPrefix(name, "member") {
			assert.Contains(t, w.Body.String(), "awaits approval", name)
		}
		stillAwaiting, after := shown(name)
		assert.True(t, stillAwaiting, name)
		assert.Equal(t, status, after, name)
	}

	// Suspended before it was approved: suspended first, and reactivated it
	// awaits approval again.
	require.Equal(t, http.StatusOK, post("own SPIFFE", "suspend").Code)
	assertListed("suspended", "suspended", "own SPIFFE")
	assertListed("suspended", "awaiting_approval", "own key", "member key", "member SPIFFE")
	assert.Equal(t, http.StatusConflict, post("own SPIFFE", "token-binding/approve").Code)
	// The answers to a change say so too, not only a read after it.
	answered := func(w *httptest.ResponseRecorder) AppResponse {
		t.Helper()
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body AgentStatusResponse
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		return body.Data
	}
	assert.True(t, answered(post("own SPIFFE", "reactivate")).Attributes.AwaitingApproval)
	awaiting, _ := shown("own SPIFFE")
	assert.True(t, awaiting)
	patched := answered(f.do("PATCH", fmt.Sprintf("/api/v1/apps/%d", ids["own SPIFFE"]), map[string]interface{}{
		"data": map[string]interface{}{"type": "apps", "attributes": map[string]interface{}{"agent_type": "support"}}}, f.owner))
	assert.Equal(t, "support", patched.Attributes.AgentType)
	assert.True(t, patched.Attributes.AwaitingApproval)

	require.Equal(t, http.StatusNoContent, post("own key", "activate-credential").Code)
	require.Equal(t, http.StatusOK, post("own SPIFFE", "token-binding/approve").Code)
	require.Equal(t, http.StatusOK, post("member key", "token-binding/approve").Code)
	require.Equal(t, http.StatusNoContent, post("member SPIFFE", "token-binding/reject").Code)
	assertListed("decided", "awaiting_approval")
	assertListed("decided", "active", "own key", "own SPIFFE", "member key")
	assertListed("decided", "suspended")
	assertListed("decided", "revoked", "member SPIFFE")
	assert.False(t, answered(post("own key", "reactivate")).Attributes.AwaitingApproval, "an approved agent that is active: nothing to do")
}

// An agent outside a project whose pending SPIFFE ID an administrator removes,
// or replaces with an approved one, still awaits approval, and is still
// approved or rejected: approving it switches on both the App and its key.
func TestPortalAgentApproval_PendingSPIFFERemoved(t *testing.T) {
	f := setupRBACFixture(t)
	for _, replaced := range []bool{false, true} {
		for _, verb := range []string{"approve", "reject"} {
			t.Run(fmt.Sprintf("%s, replaced %t", verb, replaced), func(t *testing.T) {
				id := fmt.Sprintf("spiffe://example.org/%s/%t", verb, replaced)
				w := f.do("POST", "/common/agent-identities", spiffeAgent("Agent", id, nil), f.viewer)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				var reg PortalAgentRegisteredBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
				path := fmt.Sprintf("/api/v1/apps/%d", reg.Data.ID)

				var binding models.AppTokenBinding
				require.NoError(t, f.api.service.DB.Where("app_id = ? AND kind = ?", reg.Data.ID, models.AppBindingSPIFFE).First(&binding).Error)
				w = f.do("DELETE", fmt.Sprintf("%s/bindings/%d", path, binding.ID), nil, f.owner)
				require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
				if replaced {
					w = f.do("POST", path+"/bindings", map[string]interface{}{"kind": models.AppBindingSPIFFE, "value": id + "/new"}, f.owner)
					require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				}
				w = f.do("GET", path, nil, f.owner)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				var got struct {
					Data AppResponse `json:"data"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
				require.True(t, got.Data.Attributes.AwaitingApproval)

				w = f.do("POST", path+"/token-binding/"+verb, nil, f.owner)
				app, err := f.api.service.GetAppByID(reg.Data.ID)
				if verb == "reject" {
					require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
					assert.Error(t, err, "deleted")
					return
				}
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.NoError(t, err)
				assert.True(t, app.IsActive)
				assert.True(t, app.Credential.Active)
				awaiting, err := models.AgentsAwaitingApproval(f.api.service.DB, []models.App{*app})
				require.NoError(t, err)
				assert.False(t, awaiting[app.ID])
				for _, again := range []string{"approve", "reject"} {
					w = f.do("POST", path+"/token-binding/"+again, nil, f.owner)
					assert.Equal(t, http.StatusConflict, w.Code, "%s: decided already: %s", again, w.Body.String())
				}
			})
		}
	}
}

// An agent that registered with a Workload Authorization Grant is approved by
// an administrator on every route: publish on apps (the Editor) is refused
// with the reason, and changes nothing (TAS-154).
func TestWAGAgentApproval_NeedsAnAdministrator(t *testing.T) {
	f := setupRBACFixture(t)
	svc := f.api.service
	refusal := services.ErrWAGApprovalNeedsAdmin.Error()
	inactive := false
	waiting := func(t *testing.T, client string) uint {
		app, err := svc.CreateApp(client, "", f.owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
		require.NoError(t, err)
		_, _, err = svc.SetAppGovernanceState(app.ID, &inactive,
			map[string]string{services.TokenClientPendingApprovalFlag: services.TokenClientPendingApprovalValue}, "pending", "test")
		require.NoError(t, err)
		require.NoError(t, svc.DB.Create(&models.AppTokenBinding{AppID: app.ID, Kind: models.AppBindingTokenClient, IssuerID: 1, ClientID: client,
			ApprovalStatus: models.TokenBindingPending, AutoProvisioned: true, Origin: models.TokenBindingOriginWAG}).Error)
		return app.ID
	}
	stored := func(t *testing.T, appID uint) (*models.App, string) {
		app, err := svc.GetAppByID(appID)
		require.NoError(t, err)
		b, err := models.GetAppTokenBinding(svc.DB, appID)
		require.NoError(t, err)
		return app, b.ApprovalStatus
	}
	for name, do := range map[string]func(appID uint, as *models.User) *httptest.ResponseRecorder{
		"approve": func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/approve", appID), nil, as)
		},
		"activate": func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("POST", fmt.Sprintf("/api/v1/apps/%d/activate", appID), nil, as)
		},
		"update": func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("PATCH", fmt.Sprintf("/api/v1/apps/%d", appID), map[string]interface{}{"data": map[string]interface{}{
				"type": "apps", "attributes": map[string]interface{}{"name": "Renamed", "is_active": true}}}, as)
		},
		"bulk activate": func(appID uint, as *models.User) *httptest.ResponseRecorder {
			return f.do("POST", "/api/v1/apps/bulk", map[string]interface{}{"action": "activate", "ids": []uint{appID}}, as)
		},
	} {
		t.Run(name, func(t *testing.T) {
			client := "wag " + name
			appID := waiting(t, client)
			w := do(appID, f.editor)
			assert.Contains(t, w.Body.String(), refusal)
			if name != "bulk activate" { // 200 with the result per App
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			}
			app, status := stored(t, appID)
			assert.Equal(t, client, app.Name, "nothing is saved")
			assert.False(t, app.IsActive)
			assert.False(t, app.Credential.Active)
			assert.Equal(t, models.TokenBindingPending, status)

			w = do(appID, f.owner)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			app, status = stored(t, appID)
			assert.True(t, app.IsActive)
			assert.True(t, app.Credential.Active)
			assert.Equal(t, models.TokenBindingApproved, status)
		})
	}
}

// wagTestIssuer is an issuer of the fixture that does or does not accept WAGs.
func (f *rbacFixture) wagTestIssuer(t *testing.T, accept bool) uint {
	t.Helper()
	slug := fmt.Sprintf("idp-%t", accept)
	iss := &models.TokenIssuer{Name: slug, Slug: slug, IssuerURL: "https://" + slug + ".example.com", Enabled: true, AcceptWAG: accept}
	require.NoError(t, f.api.service.DB.Create(iss).Error)
	return iss.ID
}

// Binding a client by hand approves it, so for an issuer that accepts WAGs it
// takes an administrator, for a new binding and a changed one: write on apps
// (the Editor) is refused and changes nothing. Other issuers are as before.
func TestSetAppTokenBinding_WAGIssuerNeedsAnAdministrator(t *testing.T) {
	f := setupRBACFixture(t)
	wag, plain := f.wagTestIssuer(t, true), f.wagTestIssuer(t, false)
	app, err := f.api.service.CreateApp("Agent", "", f.owner.ID, nil, nil, nil, nil, nil, nil, services.WithAgent(services.AgentSpec{}))
	require.NoError(t, err)
	put := func(as *models.User, issuer uint, client string) *httptest.ResponseRecorder {
		return f.do("PUT", fmt.Sprintf("/api/v1/apps/%d/token-binding", app.ID),
			map[string]interface{}{"issuer_id": issuer, "tenant_id": "t", "client_id": client}, as)
	}
	bound := func() (out []string) {
		var rows []models.AppTokenBinding
		require.NoError(t, f.api.service.DB.Where("app_id = ?", app.ID).Find(&rows).Error)
		for _, b := range rows {
			out = append(out, fmt.Sprintf("%d %s %s", b.IssuerID, b.ClientID, b.ApprovalStatus))
		}
		return out
	}

	w := put(f.editor, wag, "sub")
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), services.ErrWAGApprovalNeedsAdmin.Error())
	assert.Empty(t, bound())

	w = put(f.editor, plain, "sub")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	want := []string{fmt.Sprintf("%d sub approved", plain)}
	assert.Equal(t, want, bound())
	w = put(f.editor, wag, "sub")
	assert.Equal(t, http.StatusForbidden, w.Code, "changing it to the issuer: %s", w.Body.String())
	assert.Equal(t, want, bound())

	w = put(f.owner, wag, "sub")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, []string{fmt.Sprintf("%d sub approved", wag)}, bound())
}

// An agent registered in the portal, on its own or into a project, with a
// client of an issuer that accepts WAGs would have its grants accepted once
// approved: that takes an administrator. With another issuer, publish on apps
// is enough, as before.
func TestPortalAgentApproval_WAGIssuerNeedsAnAdministrator(t *testing.T) {
	f := setupRBACFixture(t)
	projectID := f.leadProject(t, "Bots", "BOT-1", f.viewer)
	issuers := map[bool]uint{true: f.wagTestIssuer(t, true), false: f.wagTestIssuer(t, false)}
	for _, member := range []bool{false, true} {
		for accepts, issuer := range issuers {
			t.Run(fmt.Sprintf("member %t, accepts WAGs %t", member, accepts), func(t *testing.T) {
				var project *uint
				if member {
					project = &projectID
				}
				w := f.do("POST", "/common/agent-identities", idpAgent(fmt.Sprintf("Agent %t %t", member, accepts), issuer, fmt.Sprintf("sub-%t", member), project), f.viewer)
				require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
				var reg PortalAgentRegisteredBody
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
				approve := func(as *models.User) *httptest.ResponseRecorder {
					return f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/approve", reg.Data.ID), nil, as)
				}
				status := func() string {
					b, err := models.GetAppTokenBinding(f.api.service.DB, reg.Data.ID)
					require.NoError(t, err)
					return b.ApprovalStatus
				}
				w = approve(f.editor)
				if accepts {
					assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
					assert.Equal(t, models.TokenBindingPending, status())
					w = approve(f.owner)
				}
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				assert.Equal(t, models.TokenBindingApproved, status())
			})
		}
	}
}
