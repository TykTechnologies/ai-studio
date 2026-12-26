//go:build enterprise
// +build enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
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

// A project's revoked agent member, removed or declined, is not in the license count
// (models.LicensedApps), so no route may bring it or its App back: only a new
// App, which passes the App limit, replaces it. It is in this file because it
// needs the real projects service: tests of the project_* files, which run
// later, unregister it.
func TestProjectAgentRevokedStaysRevoked(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	require.NoError(t, db.AutoMigrate(&models.ProxyLog{}, &models.MCPCallRecord{})) // read by the pages (last seen)
	lead := f.viewer
	pid := f.leadProject(t, "Bots", "BOT-1", lead)
	project := fmt.Sprintf("/api/v1/projects/%d", pid)
	data := func(v interface{}) map[string]interface{} { return map[string]interface{}{"data": v} }
	type fields = map[string]interface{}

	call := func(want int, method, path string, body interface{}, u *models.User) []byte {
		t.Helper()
		w := f.do(method, path, body, u)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		return w.Body.Bytes()
	}
	register := func(name string) uint {
		t.Helper()
		body := keyAgent(name)
		body["project_id"] = pid
		var reg PortalAgentRegisteredBody
		require.NoError(t, json.Unmarshal(call(http.StatusCreated, "POST", "/common/agent-identities", body, lead), &reg))
		return reg.Data.ID
	}
	count := func() int64 {
		t.Helper()
		n, err := (&models.Apps{}).GetAppCount(db)
		require.NoError(t, err)
		return n
	}

	before := count()
	removed, declined := register("removed"), register("declined")
	call(http.StatusOK, "POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/approve", removed), nil, f.owner)
	require.Equal(t, before+2, count())
	call(http.StatusNoContent, "DELETE", fmt.Sprintf("%s/members/agents/%d", project, removed), nil, lead)
	w := f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/reject", declined), nil, f.owner)
	require.Less(t, w.Code, 300, w.Body.String())
	require.Equal(t, before, count())

	for name, id := range map[string]uint{"removed": removed, "declined": declined} {
		// still checks the App as stored.
		still := func(after string) {
			t.Helper()
			app, err := f.api.service.GetAppByID(id)
			require.NoError(t, err, after)
			assert.Equal(t, models.AgentStatusRevoked, app.AgentStatus, after)
			assert.Equal(t, models.AppKindAgent, app.Kind, after)
			assert.True(t, app.ManagedByProject, after)
			assert.False(t, app.Credential.Active, after)
			assert.Equal(t, before, count(), after)
		}
		app, err := f.api.service.GetAppByID(id)
		require.NoError(t, err)
		admin, portal := fmt.Sprintf("/api/v1/apps/%d", id), fmt.Sprintf("/common/agent-identities/%d", id)
		member := fmt.Sprintf("%s/members/agents/%d", project, id)

		for _, r := range []struct {
			method, path string
			body         interface{}
		}{
			{"PATCH", member, data(fields{"status": "active"})},
			{"PATCH", member, data(fields{"status": "suspended"})},
			{"PATCH", member, data(fields{"allocation": 5})},
			{"POST", admin + "/reactivate", nil},
			{"POST", admin + "/suspend", nil},
			{"POST", admin + "/deactivate", nil},
			{"POST", admin + "/activate-credential", nil},
			{"POST", admin + "/token-binding/approve", nil},
			{"PATCH", admin, data(fields{"type": "app", "attributes": fields{"name": "again", "user_id": lead.ID, "is_active": true}})},
			{"PATCH", fmt.Sprintf("/api/v1/credentials/%d", app.CredentialID), data(fields{"type": "credentials", "attributes": fields{"active": true}})},
			{"POST", fmt.Sprintf("/api/v1/credentials/%d/activate", app.CredentialID), nil},
			{"DELETE", admin, nil},
			{"DELETE", fmt.Sprintf("/api/v1/credentials/%d", app.CredentialID), nil},
			{"POST", portal + "/resume", nil},
			{"POST", portal + "/suspend", nil},
		} {
			for who, u := range map[string]*models.User{"administrator": f.owner, "lead": lead} {
				what := fmt.Sprintf("%s agent: %s %s as %s", name, r.method, r.path, who)
				w := f.do(r.method, r.path, r.body, u)
				assert.GreaterOrEqual(t, w.Code, 400, "%s: %s", what, w.Body.String())
				if u == f.owner {
					assert.NotEqual(t, http.StatusForbidden, w.Code, what)
				}
				assert.Less(t, w.Code, 500, "%s: %s", what, w.Body.String())
				still(what)
			}
		}

		// The App itself was never switched off, so this changes nothing.
		call(http.StatusOK, "POST", admin+"/activate", nil, f.owner)
		still("activate")

		// What the project does to its members' Apps.
		ctx := context.Background()
		assert.ErrorIs(t, f.api.service.SetMemberAppActive(ctx, id, true, ""), models.ErrAgentRevoked)
		still("the member's key switched on")
		pending, ok := f.api.service.ProjectsService().(projects.PendingAgentMembers)
		require.True(t, ok)
		assert.ErrorIs(t, pending.ApprovePendingAgentMember(ctx, id), projects.ErrConflict)
		still("approval")
		for _, verb := range []string{"archive", "unarchive"} {
			call(http.StatusOK, "POST", project+"/"+verb, nil, f.owner)
			still(verb)
		}
	}

	// An agent of the same name is a new App, and counts.
	again := register("removed")
	assert.NotContains(t, []uint{removed, declined}, again)
	assert.Equal(t, before+1, count())
}
