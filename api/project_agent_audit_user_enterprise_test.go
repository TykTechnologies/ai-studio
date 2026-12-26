//go:build enterprise

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentStatusTrail keeps the records of agents' status changes.
type agentStatusTrail struct {
	audit.Service
	mu   sync.Mutex
	recs []*models.AuditRecord
}

func (r *agentStatusTrail) Record(_ context.Context, rec *models.AuditRecord) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if rec.Route == "agent/status" {
		r.recs = append(r.recs, rec)
	}
	return nil
}

// Every request that changes the status of a project's agent is recorded with
// its user.
func TestProjectAgentStatusAudit_NamesTheUser(t *testing.T) {
	f := setupRBACFixture(t)
	require.NoError(t, f.api.service.DB.AutoMigrate(&models.ProxyLog{}, &models.MCPCallRecord{})) // read by the page (last seen)
	trail := &agentStatusTrail{Service: f.api.service.Audit()}
	f.api.service.SetAuditService(trail)
	lead, admin := f.viewer, f.owner
	pid := f.leadProject(t, "Bots", "BOT-1", lead)

	register := func(name string) uint {
		t.Helper()
		body := keyAgent(name)
		body["project_id"] = pid
		w := f.do("POST", "/common/agent-identities", body, lead)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		var reg PortalAgentRegisteredBody
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &reg))
		return reg.Data.ID
	}
	// approve makes an agent run. The approval has a record of its own.
	approve := func(method, path string, data map[string]any) {
		t.Helper()
		var body any
		if data != nil {
			body = map[string]any{"data": data}
		}
		w := f.do(method, path, body, admin)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	// do makes the request and checks its one record.
	do := func(u *models.User, method, path string, data map[string]any, action string) {
		t.Helper()
		var body any
		if data != nil {
			body = map[string]any{"data": data}
		}
		trail.recs = nil
		w := f.do(method, path, body, u)
		require.Less(t, w.Code, 300, w.Body.String())
		require.Len(t, trail.recs, 1, path)
		rec := trail.recs[0]
		assert.Equal(t, action, rec.Action, path)
		assert.Equal(t, u.ID, rec.UserID, path)
		assert.Equal(t, []string{u.Email, u.Name, u.AuditActorType(), "verified"},
			[]string{rec.UserEmail, rec.UserName, rec.ActorType, rec.ActorVerification}, path)
		assert.Contains(t, string(rec.Diff), `"changed_through"`, path)
	}
	const suspended, reactivated, revoked = "Agent suspended", "Agent reactivated", "Agent revoked"
	status := func(s string) map[string]any { return map[string]any{"status": s} }
	member := func(id uint) string { return fmt.Sprintf("/api/v1/projects/%d/members/agents/%d", pid, id) }
	portal := func(id uint, verb string) string { return fmt.Sprintf("/common/agent-identities/%d/%s", id, verb) }
	app := func(id uint, verb string) string { return fmt.Sprintf("/api/v1/apps/%d/token-binding/%s", id, verb) }
	project := func(verb string) string { return fmt.Sprintf("/api/v1/projects/%d/%s", pid, verb) }

	id := register("bot")
	assert.Empty(t, trail.recs, "an agent awaiting approval was never on")
	approve("POST", app(id, "approve"), nil)
	do(lead, "POST", portal(id, "suspend"), nil, suspended)
	do(lead, "POST", portal(id, "resume"), nil, reactivated)
	do(lead, "PATCH", member(id), status("suspended"), suspended)
	do(admin, "PATCH", member(id), status("active"), reactivated)
	do(admin, "POST", project("archive"), nil, suspended)
	do(admin, "POST", project("unarchive"), nil, reactivated)
	do(lead, "DELETE", member(id), nil, revoked)

	byPatch := register("approved by patch")
	approve("PATCH", member(byPatch), status("active"))
	do(admin, "DELETE", member(byPatch), nil, revoked)

	do(admin, "POST", app(register("declined"), "reject"), nil, revoked)
	do(admin, "DELETE", member(register("declined by removal")), nil, revoked)
}
