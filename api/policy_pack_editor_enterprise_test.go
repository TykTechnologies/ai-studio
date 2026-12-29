//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

// A policy pack can run hooks on developers' machines, so with the system
// roles as seeded only full administrators change what is in force: Editor
// and Viewer read. This holds for whatever enterprise commit is pinned,
// because core withholds the permissions (authz.Resource.ReadByDefault).
func TestPolicyPacks_SystemRolesOnlyRead(t *testing.T) {
	f := setupRBACFixture(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	policy := map[string]any{"policy": map[string]any{"schema_version": 1}}
	setUp := func(method, path string, body any) {
		t.Helper()
		w := f.do(method, "/api/v1"+path, body, f.owner)
		require.Less(t, w.Code, http.StatusBadRequest, w.Body.String())
	}
	setUp("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"})
	setUp("POST", "/policy-packs/eng/versions", policy)
	setUp("PUT", "/policy-assignments", map[string]any{"agent_type": "codex", "pack_id": "eng"})
	state := func() string {
		t.Helper()
		var packs []models.PolicyPack
		var versions []models.PolicyPackVersion
		var assignments []models.AgentPolicyAssignment
		require.NoError(t, db.Find(&packs).Error)
		require.NoError(t, db.Find(&versions).Error)
		require.NoError(t, db.Find(&assignments).Error)
		b, err := json.Marshal([]any{packs, versions, assignments})
		require.NoError(t, err)
		return string(b)
	}
	before := state()

	// Named by a custom role, publish works without full administration.
	custom := func(name string, permissions ...string) *models.User {
		t.Helper()
		role := &models.Role{Name: name, Slug: name, Permissions: permissions}
		require.NoError(t, db.Create(role).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		return u
	}
	publisher := custom("publisher", string(authz.Publish("policy-packs")))

	signIn := "/sign-in-clients/claude-code/policies"
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/policy-packs", map[string]any{"id": "new", "name": "New"}},
		{"PUT", "/policy-packs/eng", map[string]any{"name": "Changed"}},
		{"DELETE", "/policy-packs/eng", nil},
		{"POST", "/policy-packs/eng/versions", policy},
		{"POST", "/policy-packs/eng/rollback", map[string]any{"version": "1"}},
		{"PUT", "/policy-assignments", map[string]any{"agent_type": "claude_code", "pack_id": "eng"}},
		{"DELETE", "/policy-assignments/1", nil},
		{"PUT", "/policy-team-assignments", map[string]any{"agent_type": "claude_code", "group_id": 1, "pack_id": "eng"}},
		{"DELETE", "/policy-team-assignments/1", nil},
		{"PUT", signIn, map[string]any{"pack_id": "eng", "pack_version": "1"}},
		{"DELETE", signIn, nil},
	} {
		for _, u := range []*models.User{f.editor, f.viewer} {
			w := f.do(r.method, "/api/v1"+r.path, r.body, u)
			assert.Equal(t, http.StatusForbidden, w.Code, "%s %s as %s: %s", r.method, r.path, u.Name, w.Body.String())
		}
	}
	assert.Equal(t, before, state(), "nothing changed")

	for _, path := range []string{"/policy-packs", "/policy-packs/eng", "/policy-packs/eng/versions", "/policy-packs/eng/versions/1", "/policy-assignments", "/policy-team-assignments"} {
		for _, u := range []*models.User{f.editor, f.viewer} {
			assert.Equal(t, http.StatusOK, f.do("GET", "/api/v1"+path, nil, u).Code, "%s as %s", path, u.Name)
		}
	}
	assert.Equal(t, http.StatusOK, f.do("POST", "/api/v1/policy-packs/validate", policy, f.editor).Code, "stores nothing")

	// The settings for a project take read access to that project too.
	project := &models.Project{Name: "Payments", BudgetCode: "PAY-1"}
	require.NoError(t, db.Create(project).Error)
	preview := func(u *models.User, projectID any) (int, string) {
		w := f.do("POST", "/api/v1/policy-packs/eng/preview", map[string]any{"project_id": projectID}, u)
		return w.Code, w.Body.String()
	}
	reader := custom("reader", string(authz.Read("policy-packs")))
	code, _ := preview(reader, nil)
	assert.Equal(t, http.StatusOK, code)
	code, hidden := preview(reader, project.ID)
	assert.Equal(t, http.StatusNotFound, code)
	_, missing := preview(reader, project.ID+100)
	assert.Equal(t, missing, hidden)
	for _, u := range []*models.User{f.owner, f.editor, f.viewer, custom("both", string(authz.Read("policy-packs")), string(authz.Read("projects")))} {
		code, _ := preview(u, project.ID)
		assert.Equal(t, http.StatusOK, code, u.Name)
	}
	assert.Equal(t, http.StatusForbidden, f.do("GET", "/api/v1/sign-in-clients", nil, f.editor).Code)

	assert.Equal(t, http.StatusCreated, f.do("POST", "/api/v1/policy-packs/eng/versions", policy, publisher).Code)
	// Assigning takes a full administrator, on both routes.
	for path, body := range map[string]any{
		signIn:                map[string]any{"pack_id": "eng", "pack_version": "2"},
		"/policy-assignments": map[string]any{"agent_type": "claude_code", "pack_id": "eng"},
	} {
		w := f.do("PUT", "/api/v1"+path, body, publisher)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", path, w.Body.String())
	}
}
