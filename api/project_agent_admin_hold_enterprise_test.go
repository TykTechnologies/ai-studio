//go:build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A project's agent that an administrator suspended is resumed only by an
// administrator, whichever route the project's Lead takes, and archiving the
// project and unarchiving it does not resume it either.
func TestProjectAgentAdminHold(t *testing.T) {
	f := setupRBACFixture(t)
	require.NoError(t, f.api.service.DB.AutoMigrate(&models.ProxyLog{}, &models.MCPCallRecord{})) // read by the page (last seen)
	lead := f.viewer
	pid := f.leadProject(t, "Bots", "BOT-1", lead)
	const refusal = "an administrator suspended this agent, so only an administrator can resume it"

	newAgent := func(name string) uint {
		t.Helper()
		body := keyAgent(name)
		body["project_id"] = pid
		w := f.do("POST", "/common/agent-identities", body, lead)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var reg PortalAgentRegisteredBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
		w = f.do("POST", fmt.Sprintf("/api/v1/apps/%d/token-binding/approve", reg.Data.ID), nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return reg.Data.ID
	}
	id := newAgent("bot")

	// members changes the status on the members route, portal on the portal's.
	members := func(u *models.User, status string) (int, string) {
		w := f.do("PATCH", fmt.Sprintf("/api/v1/projects/%d/members/agents/%d", pid, id), map[string]interface{}{"data": map[string]interface{}{"status": status}}, u)
		return w.Code, w.Body.String()
	}
	portal := func(u *models.User, status string) (int, string) {
		verb := map[string]string{"active": "resume", "suspended": "suspend"}[status]
		w := f.do("POST", fmt.Sprintf("/common/agent-identities/%d/%s", id, verb), nil, u)
		return w.Code, w.Body.String()
	}
	type route func(*models.User, string) (int, string)
	ok := func(r route, u *models.User, status string) {
		t.Helper()
		code, body := r(u, status)
		require.Equal(t, http.StatusOK, code, body)
	}
	// is checks the App, its key, the membership and what the Lead's page says.
	is := func(status string, held bool) {
		t.Helper()
		app, err := f.api.service.GetAppByID(id)
		require.NoError(t, err)
		assert.Equal(t, status, app.AgentStatus)
		assert.Equal(t, status == models.AgentStatusActive, app.Credential.Active)
		assert.Equal(t, held, services.AgentUnderAdminHold(app))
		var m models.ProjectMember
		require.NoError(t, f.api.service.DB.Where("app_id = ?", id).First(&m).Error)
		assert.Equal(t, status, m.Status)
		w := f.do("GET", fmt.Sprintf("/common/agent-identities/%d", id), nil, lead)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var got PortalAgentBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		assert.Equal(t, held, got.Data.SuspendedByAdmin)
	}
	leadRefused := func() {
		t.Helper()
		for name, r := range map[string]route{"members": members, "portal": portal} {
			code, body := r(lead, "active")
			assert.Equal(t, http.StatusConflict, code, "%s: %s", name, body)
			assert.Contains(t, body, refusal, name)
			is(models.AgentStatusSuspended, true)
		}
	}
	is(models.AgentStatusActive, false)

	// Suspended by the Lead, on either route: the Lead and an administrator resume it.
	for _, by := range []route{members, portal} {
		ok(by, lead, "suspended")
		is(models.AgentStatusSuspended, false)
		ok(portal, lead, "active")
		is(models.AgentStatusActive, false)
		ok(by, lead, "suspended")
		ok(members, lead, "active")
		is(models.AgentStatusActive, false)
		ok(by, lead, "suspended")
		ok(members, f.owner, "active")
		is(models.AgentStatusActive, false)
	}

	// Suspended by an administrator.
	ok(members, f.owner, "suspended")
	is(models.AgentStatusSuspended, true)
	leadRefused()
	ok(portal, lead, "suspended") // the Lead suspends it too: still held
	leadRefused()
	ok(members, f.owner, "active")
	is(models.AgentStatusActive, false)

	// Suspended by the Lead first, then by an administrator.
	ok(portal, lead, "suspended")
	ok(members, f.owner, "suspended")
	leadRefused()

	// A changed allocation rewrites the App and keeps the hold.
	w := f.do("PATCH", fmt.Sprintf("/api/v1/projects/%d/members/agents/%d", pid, id), map[string]interface{}{"data": map[string]interface{}{"allocation": 5}}, lead)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	leadRefused()

	archive := func(verb string) {
		t.Helper()
		w := f.do("POST", fmt.Sprintf("/api/v1/projects/%d/%s", pid, verb), nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	archive("archive")
	archive("unarchive")
	leadRefused()
	ok(members, f.owner, "active")

	// Suspended while the project is archived, which had switched it off.
	archive("archive")
	ok(members, f.owner, "suspended")
	archive("unarchive")
	leadRefused()

	// An administrator who is a Lead of the project too.
	w = f.do("PUT", fmt.Sprintf("/api/v1/projects/%d/roles", pid), map[string]interface{}{"data": []map[string]interface{}{
		{"user_id": lead.ID, "role": "lead"}, {"user_id": f.owner.ID, "role": "lead"}}}, f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ok(members, f.owner, "active")
	is(models.AgentStatusActive, false)
	ok(members, f.owner, "suspended")
	leadRefused()

	// A held agent can be removed, by the Lead as well.
	w = f.do("DELETE", fmt.Sprintf("/api/v1/projects/%d/members/agents/%d", pid, id), nil, lead)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	app, err := f.api.service.GetAppByID(id)
	require.NoError(t, err)
	assert.Equal(t, models.AgentStatusRevoked, app.AgentStatus)
	assert.False(t, app.Credential.Active)
}
