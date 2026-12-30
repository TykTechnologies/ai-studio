package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
)

func policyDoc(doc string) map[string]any { return map[string]any{"policy": json.RawMessage(doc)} }

func TestPolicyPackAPI(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	p := models.Project{Name: "alpha", BudgetCode: "ALPHA", Status: models.ProjectStatusActive}
	require.NoError(t, db.Create(&p).Error)
	call := func(method, path string, body any, want int, out any) string {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, f.admin.APIKey)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &struct{ Data any }{out}))
		}
		return w.Body.String()
	}

	var pack models.PolicyPack
	call("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}, http.StatusCreated, &pack)
	assert.Equal(t, "eng", pack.ID)
	call("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Again"}, http.StatusConflict, nil)
	call("POST", "/policy-packs", map[string]any{"id": "E N G", "name": "x"}, http.StatusBadRequest, nil)
	call("PUT", "/policy-packs/eng", map[string]any{"name": "Eng", "description": "d"}, http.StatusOK, &pack)
	assert.Equal(t, "d", pack.Description)
	call("GET", "/policy-packs/nope", nil, http.StatusNotFound, nil)

	var valid PolicyValidationResponse
	call("POST", "/policy-packs/validate", policyDoc(`{"headers":{"hints":true},"schema_version":1}`), http.StatusOK, &valid)
	assert.JSONEq(t, `{"schema_version":1,"headers":{"enforcement":"default","hints":true}}`, string(valid.Policy))

	var v PolicyPackVersionResponse
	call("POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1,"headers":{"hints":true}}`), http.StatusCreated, &v)
	assert.Equal(t, "1", v.Version)
	assert.Equal(t, valid.Checksum, v.Checksum)
	assert.Equal(t, f.admin.ID, v.PublishedBy)
	call("POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1}`), http.StatusCreated, nil)

	// Every problem is its own error.
	var problems ErrorResponse
	body := call("POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1,"permissions":{"deny":["nope","read:../x"]}}`), http.StatusBadRequest, nil)
	require.NoError(t, json.Unmarshal([]byte(body), &problems))
	assert.Len(t, problems.Errors, 2)
	for _, path := range []string{"/policy-packs/validate", "/policy-packs/eng/versions"} {
		// Only the last of the two passes the schema.
		call("POST", path, policyDoc(`{"schema_version":1,"client_version":{"max":"garbage"},"client_version":{"min":"0.0.0"}}`), http.StatusBadRequest, nil)
	}
	call("POST", "/policy-packs/eng/versions", map[string]any{}, http.StatusBadRequest, nil)
	call("POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1,"x":"`+strings.Repeat("a", 3*agentpolicy.MaxSize)+`"}`), http.StatusBadRequest, nil)
	call("POST", "/policy-packs/nope/versions", policyDoc(`{"schema_version":1}`), http.StatusNotFound, nil)

	lock := policyDoc(`{"schema_version":1,"headers":{"hints":true,"enforcement":"lock"}}`)
	if config.IsEnterprise() {
		call("POST", "/policy-packs/validate", lock, http.StatusOK, nil)
	} else {
		for _, path := range []string{"/policy-packs/validate", "/policy-packs/eng/versions"} {
			assert.Contains(t, call("POST", path, lock, http.StatusPaymentRequired, nil), "Enterprise Edition")
		}
	}

	var versions []PolicyPackVersionResponse
	body = call("GET", "/policy-packs/eng/versions", nil, http.StatusOK, &versions)
	require.Len(t, versions, 2)
	assert.Equal(t, "2", versions[0].Version, "newest first")
	assert.NotContains(t, body, `"policy"`)
	call("GET", "/policy-packs/eng/versions/1", nil, http.StatusOK, &v)
	assert.JSONEq(t, string(valid.Policy), string(v.Policy))
	call("GET", "/policy-packs/eng/versions/9", nil, http.StatusNotFound, nil)

	var a models.AgentPolicyAssignment
	call("PUT", "/policy-assignments", map[string]any{"project_id": p.ID, "pack_id": "eng"}, http.StatusOK, &a)
	assert.Equal(t, "2", a.PackVersion)
	call("PUT", "/policy-assignments", map[string]any{"pack_id": "eng"}, http.StatusBadRequest, nil)
	call("PUT", "/policy-assignments", map[string]any{"agent_type": "nope", "pack_id": "eng"}, http.StatusBadRequest, nil)
	call("DELETE", "/policy-packs/eng", nil, http.StatusConflict, nil)

	call("POST", "/policy-packs/eng/rollback", map[string]any{"version": "1"}, http.StatusOK, &v)
	var as []models.AgentPolicyAssignment
	call("GET", "/policy-assignments?pack_id=eng", nil, http.StatusOK, &as)
	require.Len(t, as, 1)
	assert.Equal(t, "1", as[0].PackVersion)
	assert.Equal(t, valid.Checksum, as[0].Checksum)
	call("POST", "/policy-packs/eng/rollback", map[string]any{"version": "9"}, http.StatusNotFound, nil)

	assignment := "/policy-assignments/" + strconv.FormatUint(uint64(a.ID), 10)
	call("DELETE", "/policy-assignments/x", nil, http.StatusNotFound, nil)
	call("DELETE", assignment, nil, http.StatusNoContent, nil)
	call("DELETE", assignment, nil, http.StatusNotFound, nil)
	call("DELETE", "/policy-packs/eng", nil, http.StatusNoContent, nil)
	var packs []models.PolicyPack
	call("GET", "/policy-packs", nil, http.StatusOK, &packs)
	assert.Empty(t, packs)
	body = call("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Again"}, http.StatusConflict, nil)
	assert.Contains(t, body, services.ErrPolicyPackIDUsed.Error(), "its versions are still there")
}

// Both routes that assign a pack refuse a version that needs Enterprise or is
// no longer valid in the same way.
func TestPolicyAssignment_RefusedVersions(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	for id, content := range map[string]string{
		"locked":  `{"schema_version":1,"headers":{"enforcement":"lock","hints":true}}`,
		"invalid": `{"schema_version":2}`,
	} {
		_, err := services.NewPolicyPackService(db).Create(id, id, "")
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.PolicyPackVersion{PackID: id, Version: "1", Content: content, Checksum: id}).Error)
		require.NoError(t, db.Model(&models.PolicyPack{}).Where("id = ?", id).Update("current_version", "1").Error)
	}
	r := gin.New()
	r.PUT("/policy-assignments", f.api.assignPolicyPack)
	r.PUT("/sign-in-clients/:agentType/policies", f.api.assignSignInPolicy)
	for _, path := range []string{"/policy-assignments", "/sign-in-clients/claude-code/policies"} {
		put := func(id string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			body := `{"agent_type":"claude_code","pack_id":"` + id + `","pack_version":"1"}`
			r.ServeHTTP(w, httptest.NewRequest("PUT", path, strings.NewReader(body)))
			return w
		}
		w := put("invalid")
		assert.Equal(t, http.StatusBadRequest, w.Code, path)
		assert.Contains(t, w.Body.String(), "schema_version", path)
		w = put("locked")
		if config.IsEnterprise() {
			assert.Equal(t, http.StatusOK, w.Code, path)
			continue
		}
		assert.Equal(t, http.StatusPaymentRequired, w.Code, path)
		assert.Contains(t, w.Body.String(), "Enterprise Edition", path)
	}
}

// Writing a pack is not enough to put it in force: that needs publish.
func TestPolicyPackAPI_Permissions(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	user := func(name string, perms ...string) *models.User {
		role := &models.Role{Name: name, Slug: name, Permissions: perms}
		require.NoError(t, db.Create(role).Error)
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = name+"@tyk.io", name, "hash", true
		require.NoError(t, u.Create(db))
		require.NoError(t, db.Create(&models.RoleBinding{SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: role.ID, ScopeType: rbac.ScopeTypeGlobal}).Error)
		return u
	}
	users := map[string]*models.User{
		"read":    user("reader", "policy-packs:read"),
		"write":   user("writer", "policy-packs:read", "policy-packs:write"),
		"delete":  user("deleter", "policy-packs:read", "policy-packs:delete"),
		"publish": user("publisher", "policy-packs:read", "policy-packs:publish"),
	}
	other := user("other", "projects:read", "projects:write", "users:write")

	for _, r := range []struct{ method, path, needs string }{
		{"GET", "/policy-packs", "read"},
		{"POST", "/policy-packs", "write"},
		{"POST", "/policy-packs/validate", "read"},
		{"GET", "/policy-packs/x", "read"},
		{"PUT", "/policy-packs/x", "write"},
		{"DELETE", "/policy-packs/x", "delete"},
		{"POST", "/policy-packs/x/preview", "read"},
		{"GET", "/policy-packs/x/versions", "read"},
		{"GET", "/policy-packs/x/versions/1", "read"},
		{"POST", "/policy-packs/x/versions", "publish"},
		{"POST", "/policy-packs/x/rollback", "publish"},
		{"POST", "/policy-packs/x/versions/1/mdm-pack", "publish"},
		{"GET", "/policy-packs/x/rollouts", "read"},
		{"POST", "/policy-packs/x/rollouts", "publish"},
		{"POST", "/policy-packs/x/rollouts/1/complete", "publish"},
		{"POST", "/policy-packs/x/rollouts/1/cancel", "publish"},
		{"GET", "/policy-assignments", "read"},
		{"PUT", "/policy-assignments", "assign"},
		{"DELETE", "/policy-assignments/1", "assign"},
		{"GET", "/policy-team-assignments", "read"},
		{"PUT", "/policy-team-assignments", "assign"},
		{"DELETE", "/policy-team-assignments/1", "assign"},
	} {
		status := func(u *models.User) int {
			return apitest.PerformAuthRequest(f.router, r.method, "/api/v1"+r.path, map[string]any{}, u.APIKey).Code
		}
		for _, u := range []*models.User{f.member, other} {
			assert.Equal(t, http.StatusForbidden, status(u), "%s %s as %s", r.method, r.path, u.Name)
		}
		assert.NotEqual(t, http.StatusForbidden, status(f.admin), "%s %s as the administrator", r.method, r.path)
		// Custom roles grant only in Enterprise.
		for has, u := range users {
			// No role may assign, only full administrators.
			allowed := config.IsEnterprise() && (r.needs == "read" || r.needs == has)
			assert.Equal(t, allowed, status(u) != http.StatusForbidden, "%s %s as %s", r.method, r.path, u.Name)
		}
	}
}

// Each route that changes an assignment reports the packs before and after to
// the audit trail, and a refused request reports nothing.
func TestPolicyAssignment_ReportsTheChange(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	packs := services.NewPolicyPackService(db)
	for _, id := range []string{"a", "b"} {
		_, err := packs.Create(id, id, "")
		require.NoError(t, err)
		_, err = packs.Publish(id, []byte(`{"schema_version":1}`), 1)
		require.NoError(t, err)
	}
	var change audit.Change
	var reported bool
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		change, reported = audit.ReportedChange(c)
	})
	r.PUT("/policy-assignments", f.api.assignPolicyPack)
	r.PUT("/sign-in-clients/:agentType/policies", f.api.assignSignInPolicy)
	r.DELETE("/sign-in-clients/:agentType/policies", f.api.removeSignInPolicy)
	r.DELETE("/policy-assignments/:id", f.api.removePolicyAssignment)

	const signIn = "/sign-in-clients/claude-code/policies"
	pack := func(row any) string {
		if a, ok := row.(*models.AgentPolicyAssignment); ok {
			return a.PackID
		}
		require.Nil(t, row)
		return ""
	}
	id := ""
	for _, tc := range []struct {
		method, path, body string
		status             int
		from, to           string
	}{
		{"PUT", "/policy-assignments", `{"agent_type":"claude_code","pack_id":"a"}`, http.StatusOK, "", "a"},
		{"PUT", "/policy-assignments", `{"agent_type":"claude_code","pack_id":"b"}`, http.StatusOK, "a", "b"},
		{"PUT", signIn, `{"pack_id":"a","pack_version":"1"}`, http.StatusOK, "b", "a"},
		{"PUT", signIn, `{"pack_id":"b","pack_version":"2"}`, http.StatusBadRequest, "", ""},
		{"PUT", "/policy-assignments", `{"agent_type":"claude_code","pack_id":"nope"}`, http.StatusBadRequest, "", ""},
		{"DELETE", signIn, "", http.StatusNoContent, "a", ""},
		{"DELETE", signIn, "", http.StatusNotFound, "", ""},
		{"DELETE", "/policy-assignments/", "", http.StatusNotFound, "", ""},
		{"PUT", "/policy-assignments", `{"agent_type":"claude_code","pack_id":"b"}`, http.StatusOK, "", "b"},
		{"DELETE", "/policy-assignments/", "", http.StatusNoContent, "b", ""},
	} {
		if tc.path == "/policy-assignments/" {
			tc.path += id
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		name := tc.method + " " + tc.path + " " + tc.body
		require.Equal(t, tc.status, w.Code, "%s: %s", name, w.Body.String())
		require.Equal(t, tc.status < 400, reported, name)
		if !reported {
			continue
		}
		assert.Equal(t, tc.from, pack(change.Old), name)
		assert.Equal(t, tc.to, pack(change.New), name)
		if tc.from == "" {
			id = change.ID
			require.NotEmpty(t, id)
		}
		assert.Equal(t, id, change.ID, name)
	}
}

// The audit trail gets the agent types that a request confirmed, if the
// request succeeds.
func TestPolicyPackAPI_ReportsTheConfirmation(t *testing.T) {
	f := setupLifecycleAPI(t)
	db := f.api.service.DB
	require.NoError(t, models.EnsureAgentTypes(db))
	require.NoError(t, models.EnsureSignInClients(db))
	_, err := services.NewPolicyPackService(db).Create("eng", "Engineering", "")
	require.NoError(t, err)
	var change audit.Change
	var reported bool
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		change, reported = audit.ReportedChange(c)
	})
	r.POST("/policy-packs/:id/versions", f.api.publishPolicyPackVersion)
	r.POST("/policy-packs/:id/rollback", f.api.rollbackPolicyPack)
	r.PUT("/policy-assignments", f.api.assignPolicyPack)
	r.PUT("/sign-in-clients/:agentType/policies", f.api.assignSignInPolicy)
	const confirmed = `"confirmed_agent_types":["codex","generic"]`
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/policy-packs/eng/versions", `"policy":{"schema_version":1}`, http.StatusCreated},
		{"POST", "/policy-packs/eng/versions", `"policy":{"schema_version":2}`, http.StatusBadRequest},
		{"POST", "/policy-packs/eng/rollback", `"version":"1"`, http.StatusOK},
		{"POST", "/policy-packs/eng/rollback", `"version":"9"`, http.StatusNotFound},
		{"PUT", "/policy-assignments", `"agent_type":"codex","pack_id":"eng"`, http.StatusOK},
		{"PUT", "/sign-in-clients/codex/policies", `"pack_id":"eng","pack_version":"1"`, http.StatusOK},
	} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader("{"+tc.body+","+confirmed+"}")))
		require.Equal(t, tc.status, w.Code, "%s %s: %s", tc.path, tc.body, w.Body.String())
		require.Equal(t, tc.status < 400, reported, "%s %s", tc.path, tc.body)
		if reported {
			assert.Equal(t, []string{"codex", "generic"}, change.Confirmed, tc.path)
		}
	}
}

func TestPolicyPackAPI_Preview(t *testing.T) {
	f := setupLifecycleAPI(t)
	require.NoError(t, models.EnsureAgentTypes(f.api.service.DB))
	call := func(method, path string, body any, want int, out any) string {
		t.Helper()
		w := apitest.PerformAuthRequest(f.router, method, "/api/v1"+path, body, f.admin.APIKey)
		require.Equal(t, want, w.Code, "%s %s: %s", method, path, w.Body.String())
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &struct{ Data any }{out}))
		}
		return w.Body.String()
	}
	call("POST", "/policy-packs", map[string]any{"id": "eng", "name": "Engineering"}, http.StatusCreated, nil)
	draft := json.RawMessage(`{"schema_version":1,"permissions":{"deny":["shell:rm *"]}}`)

	var p services.PolicyPreview
	call("POST", "/policy-packs/eng/preview", map[string]any{"policy": draft}, http.StatusOK, &p)
	require.Len(t, p.Agents, 2)
	assert.Equal(t, models.AgentTypeClaudeCode, p.Agents[0].AgentType)
	assert.NotEmpty(t, p.Agents[0].Files)
	assert.NotEmpty(t, p.Agents[0].Changes)
	body := call("POST", "/policy-packs/eng/preview", map[string]any{"policy": draft, "agent_types": []string{"codex"}, "delivery": "user"}, http.StatusOK, &p)
	assert.Contains(t, body, `"needs_confirmation":false`)
	assert.Contains(t, body, `"not_enforced":[]`, "never null")
	call("POST", "/policy-packs/eng/preview", map[string]any{}, http.StatusBadRequest, nil)
	body = call("POST", "/policy-packs/eng/preview", map[string]any{"policy": draft, "agent_types": []string{"opencode"}}, http.StatusBadRequest, nil)
	assert.Contains(t, body, "not offered yet")
	call("POST", "/policy-packs/eng/preview", policyDoc(`{"schema_version":1,"permissions":{"deny":["nope"]}}`), http.StatusBadRequest, nil)
	call("POST", "/policy-packs/nope/preview", map[string]any{"policy": draft}, http.StatusNotFound, nil)

	// Publishing answers with what becomes of it where the pack is assigned.
	var v PolicyPackVersionResponse
	call("POST", "/policy-packs/eng/versions", map[string]any{"policy": draft}, http.StatusCreated, &v)
	assert.Empty(t, v.Agents)
	assert.Contains(t, call("PUT", "/policy-assignments", map[string]any{"agent_type": "opencode", "pack_id": "eng"}, http.StatusBadRequest, nil), "not offered yet")
	call("PUT", "/policy-assignments", map[string]any{"agent_type": "claude_code", "pack_id": "eng"}, http.StatusOK, nil)
	call("POST", "/policy-packs/eng/versions", policyDoc(`{"schema_version":1,"sandbox":{"mode":"workspace_write"}}`), http.StatusCreated, &v)
	require.Len(t, v.Agents, 1)
	assert.Equal(t, "claude_code", v.Agents[0].AgentType)
	assert.NotEmpty(t, v.Agents[0].Warnings)
	assert.False(t, v.Agents[0].NeedsConfirmation, "a default")
	note := ""
	if !config.IsEnterprise() {
		note = services.CommunityPolicyNote
	}
	assert.Equal(t, note, v.Note)

	// To a whole project, the answers say which types get no settings.
	project := &models.Project{Name: "Payments", BudgetCode: "PAY-1"}
	require.NoError(t, f.api.service.DB.Create(project).Error)
	body = call("PUT", "/policy-assignments", map[string]any{"project_id": project.ID, "pack_id": "eng"}, http.StatusOK, nil)
	assert.Contains(t, body, `"note":"The pack is assigned to all agent types of a project`)
	assert.Contains(t, body, `"pack_id":"eng"`)
	call("POST", "/policy-packs/eng/versions", map[string]any{"policy": draft}, http.StatusCreated, &v)
	assert.Len(t, v.Agents, 2)
	assert.Equal(t, strings.TrimSpace(note+" "+services.WholeProjectNote), v.Note)
}
