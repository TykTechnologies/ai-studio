//go:build enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A project's revoked agent, removed or declined, is not in the license count
// (models.LicensedApps), so no route may bring it or its App back: only a new
// App, which passes the App limit, replaces it.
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
				assert.Less(t, w.Code, 500, "%s: %s", what, w.Body.String())
				still(what)
			}
		}

		// The App itself was never switched off, so this changes nothing.
		call(http.StatusOK, "POST", admin+"/activate", nil, f.owner)
		still("activate")

		// What the project does to its members' Apps.
		ctx := context.Background()
		assert.Error(t, f.api.service.SetMemberAppActive(ctx, id, true, ""))
		still("the member's key switched on")
		pending, ok := f.api.service.ProjectsService().(projects.PendingAgentMembers)
		require.True(t, ok)
		assert.Error(t, pending.ApprovePendingAgentMember(ctx, id))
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
