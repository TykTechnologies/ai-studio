//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Workspace-checked object routes (Workspaces B4), through the real
// middleware chain with the Enterprise evaluator: an Editor scoped to W1,
// one scoped to W1 and W2, and a global Owner.

type wsB4Fixture struct {
	*rbacFixture
	def, w1, w2 uint
	inW1        *models.User // Editor in W1
	inW1W2      *models.User // Editor in W1 and W2
}

func setupWSB4(t *testing.T) *wsB4Fixture {
	t.Helper()
	f := setupRBACFixture(t)
	db := f.api.service.DB
	def, err := models.EnsureDefaultWorkspace(db)
	require.NoError(t, err)
	w1 := &models.Workspace{Name: "W1"}
	w2 := &models.Workspace{Name: "W2"}
	require.NoError(t, db.Create(w1).Error)
	require.NoError(t, db.Create(w2).Error)
	user := func(email string, workspaces ...uint) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		for _, ws := range workspaces {
			require.NoError(t, db.Create(&models.RoleBinding{
				SubjectType: models.RoleBindingSubjectUser, SubjectID: u.ID, RoleID: f.roles[models.SystemRoleEditor],
				ScopeType: rbac.ScopeTypeWorkspace, ScopeID: rbac.WorkspaceScopeID(ws),
			}).Error)
		}
		return u
	}
	return &wsB4Fixture{rbacFixture: f, def: def.ID, w1: w1.ID, w2: w2.ID,
		inW1: user("w1@tyk.io", w1.ID), inW1W2: user("w12@tyk.io", w1.ID, w2.ID)}
}

func body(attrs map[string]any) map[string]any {
	return map[string]any{"data": map[string]any{"attributes": attrs}}
}

func (f *wsB4Fixture) created(t *testing.T, w *httptest.ResponseRecorder) (uint, uint) {
	t.Helper()
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	type object struct {
		ID         string
		Attributes struct {
			WorkspaceID uint `json:"workspace_id"`
		}
	}
	var resp struct{ Data object }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	if resp.Data.ID == "" { // some create routes answer the object itself
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp.Data))
	}
	return uintFromString(t, resp.Data.ID), resp.Data.Attributes.WorkspaceID
}

func (f *wsB4Fixture) stored(t *testing.T, model interface{}, id uint) (uint, time.Time) {
	t.Helper()
	var row struct {
		WorkspaceID uint
		UpdatedAt   time.Time
	}
	require.NoError(t, f.api.service.DB.Model(model).Select("workspace_id", "updated_at").Where("id = ?", id).Scan(&row).Error)
	return row.WorkspaceID, row.UpdatedAt
}

func assertCode(t *testing.T, w *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	if code != "" {
		assert.Equal(t, code, decodeErrorCode(t, w.Body.Bytes()))
	}
}

func llmAttrs(name string, extra map[string]any) map[string]any {
	a := map[string]any{"name": name, "vendor": "openai", "api_endpoint": "https://api.openai.example", "privacy_score": 10}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

func TestWorkspaceB4_LLMs(t *testing.T) {
	f := setupWSB4(t)

	// Landing rule.
	mine, ws := f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Mine", nil)), f.inW1))
	assert.Equal(t, f.w1, ws, "one Workspace: lands there")
	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Elsewhere", map[string]any{"workspace_id": f.w2})), f.inW1),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Ambiguous", nil)), f.inW1W2),
		http.StatusUnprocessableEntity, authz.CodeWorkspaceRequired)
	_, ws = f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Global", nil)), f.owner))
	assert.Equal(t, f.def, ws, "a global writer lands in Default")
	theirs, ws := f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Theirs", map[string]any{"workspace_id": f.w2})), f.owner))
	assert.Equal(t, f.w2, ws)

	// Reads are global (D4); actions need the object's Workspace.
	path := func(id uint, suffix string) string { return fmt.Sprintf("/api/v1/llms/%d%s", id, suffix) }
	assert.Equal(t, http.StatusOK, f.do("GET", path(theirs, ""), nil, f.inW1).Code)
	w := f.do("GET", "/api/v1/llms?all=true", nil, f.inW1)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"Theirs"`)
	for _, req := range []struct{ method, path string }{
		{"PATCH", path(theirs, "")}, {"DELETE", path(theirs, "")},
		{"POST", path(theirs, "/activate")}, {"POST", path(theirs, "/deactivate")},
		{"POST", path(theirs, "/resource-signing-key/rotate")},
		{"PUT", path(theirs, "/plugins")},
	} {
		var b any
		if req.method == "PATCH" {
			b = body(map[string]any{"short_description": "x"})
		}
		if req.method == "PUT" {
			b = map[string]any{"plugin_ids": []uint{}}
		}
		assertCode(t, f.do(req.method, req.path, b, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	}
	assert.Equal(t, http.StatusOK, f.do("PATCH", path(mine, ""), body(map[string]any{"short_description": "edited"}), f.inW1).Code)
	assert.Equal(t, http.StatusOK, f.do("POST", path(mine, "/activate"), nil, f.inW1).Code)

	// ?workspace_id= filters the list.
	w = f.do("GET", fmt.Sprintf("/api/v1/llms?all=true&workspace_id=%d", f.w2), nil, f.owner)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"Theirs"`)
	assert.NotContains(t, w.Body.String(), `"Mine"`)

	// Moves need write in both Workspaces, and bump updated_at.
	assertCode(t, f.do("PATCH", path(mine, ""), body(map[string]any{"workspace_id": f.w2}), f.inW1),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	ws, before := f.stored(t, &models.LLM{}, mine)
	assert.Equal(t, f.w1, ws, "a refused move changes nothing")
	time.Sleep(10 * time.Millisecond)
	w = f.do("PATCH", path(mine, ""), body(map[string]any{"workspace_id": f.w2}), f.inW1W2)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ws, after := f.stored(t, &models.LLM{}, mine)
	assert.Equal(t, f.w2, ws, "moved")
	assert.True(t, after.After(before), "updated_at advanced")

	// Delete in the own Workspace.
	assert.Equal(t, http.StatusNoContent, f.do("DELETE", path(mine, ""), nil, f.inW1W2).Code)
}

// Secret references on a Workspace object (.38): the secret must be in the
// object's Workspace and covered by the caller's secrets:read there; $ENV/
// needs it globally; an unknown name is the same 403; a move re-checks.
func TestWorkspaceB4_SecretReferences(t *testing.T) {
	f := setupWSB4(t)
	db := f.api.service.DB
	secret := func(name string, ws uint) {
		s := &secrets.Secret{VarName: name, Value: "v", WorkspaceID: ws}
		require.NoError(t, secrets.CreateSecret(db, s))
	}
	secret("W1KEY", f.w1)
	secret("W2KEY", f.w2)

	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Cross", map[string]any{"api_key": "$SECRET/W2KEY"})), f.inW1),
		http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Unknown", map[string]any{"api_key": "$SECRET/NOPE"})), f.inW1),
		http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Env", map[string]any{"api_key": "$ENV/HOME"})), f.inW1),
		http.StatusForbidden, authz.CodePermissionDenied)
	id, _ := f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Same", map[string]any{"api_key": "$SECRET/W1KEY"})), f.inW1))

	// Even a global writer cannot point a W2 object at a W1 secret.
	assertCode(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Owner cross", map[string]any{"api_key": "$SECRET/W1KEY", "workspace_id": f.w2})), f.owner),
		http.StatusForbidden, authz.CodePermissionDenied)

	// Moving the provider to W2 would leave it pointing at a W1 secret.
	assertCode(t, f.do("PATCH", fmt.Sprintf("/api/v1/llms/%d", id), body(map[string]any{"workspace_id": f.w2}), f.inW1W2),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	ws, _ := f.stored(t, &models.LLM{}, id)
	assert.Equal(t, f.w1, ws)
}

func toolAttrs(name string, extra map[string]any) map[string]any {
	a := map[string]any{"name": name, "tool_type": models.ToolTypeREST, "privacy_score": 10,
		"oas_spec": "eyJvcGVuYXBpIjoiMy4wLjAiLCJpbmZvIjp7InRpdGxlIjoidCIsInZlcnNpb24iOiIxIn0sInNlcnZlcnMiOlt7InVybCI6Imh0dHBzOi8vYXBpLmV4YW1wbGUifV0sInBhdGhzIjp7fX0="}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

func TestWorkspaceB4_Tools(t *testing.T) {
	f := setupWSB4(t)

	mine, ws := f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Mine", nil)), f.inW1))
	assert.Equal(t, f.w1, ws)
	assertCode(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Elsewhere", map[string]any{"workspace_id": f.w2})), f.inW1),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	assertCode(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Ambiguous", nil)), f.inW1W2),
		http.StatusUnprocessableEntity, authz.CodeWorkspaceRequired)
	_, ws = f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Global", nil)), f.owner))
	assert.Equal(t, f.def, ws)
	theirs, _ := f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Theirs", map[string]any{"workspace_id": f.w2})), f.owner))

	path := func(id uint, suffix string) string { return fmt.Sprintf("/api/v1/tools/%d%s", id, suffix) }
	assert.Equal(t, http.StatusOK, f.do("GET", path(theirs, ""), nil, f.inW1).Code)
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"PATCH", path(theirs, ""), body(map[string]any{"description": "x"})},
		{"DELETE", path(theirs, ""), nil},
		{"POST", path(theirs, "/deactivate"), nil},
		{"POST", path(theirs, "/operations"), map[string]any{"operation": "x"}},
		{"PUT", path(theirs, "/filters"), map[string]any{"data": []any{}}},
		{"POST", path(theirs, "/call-operation"), map[string]any{}},
	} {
		assertCode(t, f.do(req.method, req.path, req.body, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	}
	assert.Equal(t, http.StatusOK, f.do("PATCH", path(mine, ""), body(map[string]any{"description": "edited"}), f.inW1).Code)
	assert.Equal(t, http.StatusOK, f.do("POST", path(mine, "/deactivate"), nil, f.inW1).Code)

	for _, q := range []string{"/api/v1/tools?all=true", "/api/v1/tools/search?query=Theirs", "/api/v1/tools/by-type?type=" + models.ToolTypeREST} {
		w := f.do("GET", fmt.Sprintf("%s&workspace_id=%d", q, f.w1), nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, q)
		assert.NotContains(t, w.Body.String(), `"Theirs"`, q)
	}

	assertCode(t, f.do("PATCH", path(mine, ""), body(map[string]any{"workspace_id": f.w2}), f.inW1),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	_, before := f.stored(t, &models.Tool{}, mine)
	time.Sleep(10 * time.Millisecond)
	require.Equal(t, http.StatusOK, f.do("PATCH", path(mine, ""), body(map[string]any{"workspace_id": f.w2}), f.inW1W2).Code)
	ws, after := f.stored(t, &models.Tool{}, mine)
	assert.Equal(t, f.w2, ws)
	assert.True(t, after.After(before))
}

func dsAttrs(name string, extra map[string]any) map[string]any {
	a := map[string]any{"name": name, "privacy_score": 10, "db_source_type": "pinecone", "db_conn_string": "https://vec.example", "db_name": "idx"}
	for k, v := range extra {
		a[k] = v
	}
	return a
}

// Datasources are read-global (D4), so reads carry no credentials: a
// password in the connection string reaches a reader in another Workspace
// redacted, and sending the redacted form back keeps it (.58).
func TestWorkspaceB4_DatasourceConnStringRedacted(t *testing.T) {
	f := setupWSB4(t)
	const conn = "https://svc:s3cretPW@vec.example/idx?api_key=k3yval&region=eu"
	theirs, _ := f.created(t, f.do("POST", "/api/v1/datasources",
		body(dsAttrs("Theirs", map[string]any{"workspace_id": f.w2, "db_conn_string": conn})), f.owner))
	stored := func() string {
		var ds models.Datasource
		require.NoError(t, f.api.service.DB.First(&ds, theirs).Error)
		return ds.DBConnString
	}
	require.Equal(t, conn, stored())

	path := fmt.Sprintf("/api/v1/datasources/%d", theirs)
	for _, q := range []string{path, "/api/v1/datasources?all=true", "/api/v1/datasources/search?query=Theirs"} {
		w := f.do("GET", q, nil, f.inW1)
		require.Equal(t, http.StatusOK, w.Code, q)
		assert.Contains(t, w.Body.String(), "Theirs", q)
		assert.NotContains(t, w.Body.String(), "s3cretPW", q)
		assert.NotContains(t, w.Body.String(), "k3yval", q)
	}
	w := f.do("GET", path, nil, f.inW1)
	var got struct {
		Data DatasourceResponse `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	shown := got.Data.Attributes.DBConnString
	assert.Equal(t, "https://svc:[redacted]@vec.example/idx?api_key=[redacted]&region=eu", shown)

	// The redacted form sent back means unchanged.
	require.Equal(t, http.StatusOK,
		f.do("PATCH", path, body(map[string]any{"db_conn_string": shown, "short_description": "edited"}), f.owner).Code)
	assert.Equal(t, conn, stored())

	// The stored password never follows a changed host.
	w = f.do("PATCH", path, body(map[string]any{"db_conn_string": "https://svc:[redacted]@evil.example/idx"}), f.owner)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	assert.Equal(t, conn, stored())

	// A clone's response is redacted too.
	w = f.do("POST", path+"/clone", nil, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "s3cretPW")
	assert.NotContains(t, w.Body.String(), "k3yval")

	// A new value is taken.
	require.Equal(t, http.StatusOK,
		f.do("PATCH", path, body(map[string]any{"db_conn_string": "https://vec.example/idx"}), f.owner).Code)
	assert.Equal(t, "https://vec.example/idx", stored())

	// A $SECRET/ reference is shown as it is, and an unchanged PATCH keeps it.
	require.NoError(t, secrets.CreateSecret(f.api.service.DB, &secrets.Secret{VarName: "W2DSCONN", Value: "postgres://u:p@h/db", WorkspaceID: f.w2}))
	require.Equal(t, http.StatusOK,
		f.do("PATCH", path, body(map[string]any{"db_conn_string": "$SECRET/W2DSCONN"}), f.owner).Code)
	w = f.do("GET", path, nil, f.inW1)
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "$SECRET/W2DSCONN", got.Data.Attributes.DBConnString)
	require.Equal(t, http.StatusOK,
		f.do("PATCH", path, body(map[string]any{"db_conn_string": got.Data.Attributes.DBConnString, "short_description": "again"}), f.owner).Code)
	assert.Equal(t, "$SECRET/W2DSCONN", stored())
}

func TestWorkspaceB4_Datasources(t *testing.T) {
	f := setupWSB4(t)

	mine, ws := f.created(t, f.do("POST", "/api/v1/datasources", body(dsAttrs("Mine", nil)), f.inW1))
	assert.Equal(t, f.w1, ws)
	assertCode(t, f.do("POST", "/api/v1/datasources", body(dsAttrs("Elsewhere", map[string]any{"workspace_id": f.w2})), f.inW1),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	theirs, _ := f.created(t, f.do("POST", "/api/v1/datasources", body(dsAttrs("Theirs", map[string]any{"workspace_id": f.w2})), f.owner))

	path := func(id uint, suffix string) string { return fmt.Sprintf("/api/v1/datasources/%d%s", id, suffix) }
	assert.Equal(t, http.StatusOK, f.do("GET", path(theirs, ""), nil, f.inW1).Code)
	for _, req := range []struct{ method, path string }{
		{"PATCH", path(theirs, "")}, {"DELETE", path(theirs, "")}, {"POST", path(theirs, "/activate")},
		{"POST", path(theirs, "/process-embeddings")},
	} {
		var b any
		if req.method == "PATCH" {
			b = body(map[string]any{"short_description": "x"})
		}
		assertCode(t, f.do(req.method, req.path, b, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	}
	assert.Equal(t, http.StatusOK, f.do("PATCH", path(mine, ""), body(map[string]any{"short_description": "edited"}), f.inW1).Code)

	// Clone: write on the source's Workspace; the copy lands by the landing
	// rule.
	assertCode(t, f.do("POST", path(theirs, "/clone"), nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	_, ws = f.created(t, f.do("POST", path(mine, "/clone"), nil, f.inW1))
	assert.Equal(t, f.w1, ws, "a clone of a W1 datasource lands in W1")
	_, ws = f.created(t, f.do("POST", path(theirs, "/clone"), nil, f.owner))
	assert.Equal(t, f.def, ws, "a global writer's clone lands by the landing rule, not in the source's Workspace")

	for _, q := range []string{"/api/v1/datasources?all=true", "/api/v1/datasources/search?query=Theirs"} {
		w := f.do("GET", fmt.Sprintf("%s&workspace_id=%d", q, f.w1), nil, f.owner)
		require.Equal(t, http.StatusOK, w.Code, q)
		assert.NotContains(t, w.Body.String(), `"Theirs"`, q)
	}

	_, before := f.stored(t, &models.Datasource{}, mine)
	time.Sleep(10 * time.Millisecond)
	require.Equal(t, http.StatusOK, f.do("PATCH", path(mine, ""), body(map[string]any{"workspace_id": f.w2}), f.inW1W2).Code)
	ws, after := f.stored(t, &models.Datasource{}, mine)
	assert.Equal(t, f.w2, ws)
	assert.True(t, after.After(before))

	// A connection string referencing another Workspace's secret.
	require.NoError(t, secrets.CreateSecret(f.api.service.DB, &secrets.Secret{VarName: "W2CONN", Value: "v", WorkspaceID: f.w2}))
	assertCode(t, f.do("POST", "/api/v1/datasources", body(dsAttrs("Cross", map[string]any{"db_conn_api_key": "$SECRET/W2CONN"})), f.inW1),
		http.StatusForbidden, authz.CodePermissionDenied)
}

// The landing, write and move rules on filters, embedders and secrets.
func TestWorkspaceB4_FiltersEmbeddersSecrets(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "workspace-b4-test-key")
	f := setupWSB4(t)
	cases := []struct {
		name, base string
		model      interface{}
		attrs      func(name string) map[string]any
		patch      map[string]any
	}{
		{"filters", "/api/v1/filters", &models.Filter{},
			func(n string) map[string]any {
				return map[string]any{"name": n, "description": "d", "script": "ZmlsdGVyID0gdHJ1ZQ=="}
			},
			map[string]any{"description": "edited"}},
		{"embedders", "/api/v1/embedders", &models.Embedder{},
			func(n string) map[string]any {
				return map[string]any{"name": n, "vendor": "openai", "endpoint": "https://embed.example", "model": "m", "privacy_score": 10}
			},
			map[string]any{"description": "edited"}},
		{"secrets", "/api/v1/secrets", &secrets.Secret{},
			func(n string) map[string]any { return map[string]any{"var_name": n, "value": "v"} },
			map[string]any{"value": "new"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mine, ws := f.created(t, f.do("POST", tc.base, body(tc.attrs("MINE_"+tc.name)), f.inW1))
			assert.Equal(t, f.w1, ws)
			elsewhere := tc.attrs("ELSE_" + tc.name)
			elsewhere["workspace_id"] = f.w2
			assertCode(t, f.do("POST", tc.base, body(elsewhere), f.inW1), http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
			assertCode(t, f.do("POST", tc.base, body(tc.attrs("AMB_"+tc.name)), f.inW1W2), http.StatusUnprocessableEntity, authz.CodeWorkspaceRequired)
			theirsAttrs := tc.attrs("THEIRS_" + tc.name)
			theirsAttrs["workspace_id"] = f.w2
			theirs, _ := f.created(t, f.do("POST", tc.base, body(theirsAttrs), f.owner))

			at := func(id uint) string { return fmt.Sprintf("%s/%d", tc.base, id) }
			assert.Equal(t, http.StatusOK, f.do("GET", at(theirs), nil, f.inW1).Code, "reads are global")
			assertCode(t, f.do("PATCH", at(theirs), body(tc.patch), f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
			assertCode(t, f.do("DELETE", at(theirs), nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
			assert.Equal(t, http.StatusOK, f.do("PATCH", at(mine), body(tc.patch), f.inW1).Code)

			w := f.do("GET", fmt.Sprintf("%s?all=true&workspace_id=%d", tc.base, f.w1), nil, f.owner)
			require.Equal(t, http.StatusOK, w.Code)
			assert.NotContains(t, w.Body.String(), "THEIRS_"+tc.name)
			assert.Contains(t, w.Body.String(), "MINE_"+tc.name)

			_, before := f.stored(t, tc.model, mine)
			time.Sleep(10 * time.Millisecond)
			move := map[string]any{"workspace_id": f.w2}
			assertCode(t, f.do("PATCH", at(mine), body(move), f.inW1), http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
			require.Equal(t, http.StatusOK, f.do("PATCH", at(mine), body(move), f.inW1W2).Code)
			ws, after := f.stored(t, tc.model, mine)
			assert.Equal(t, f.w2, ws)
			assert.True(t, after.After(before))
		})
	}
}

// A referenced secret does not move: its references would point across
// Workspaces.
func TestWorkspaceB4_ReferencedSecretDoesNotMove(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "workspace-b4-test-key")
	f := setupWSB4(t)
	id, _ := f.created(t, f.do("POST", "/api/v1/secrets", body(map[string]any{"var_name": "USED", "value": "v"}), f.inW1))
	f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("User", map[string]any{"api_key": "$SECRET/USED"})), f.inW1))
	assertCode(t, f.do("PATCH", fmt.Sprintf("/api/v1/secrets/%d", id), body(map[string]any{"workspace_id": f.w2}), f.inW1W2),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	ws, _ := f.stored(t, &secrets.Secret{}, id)
	assert.Equal(t, f.w1, ws)
}

// Plugin config and key material on a Workspace object (.46): an LLM's
// plugin config_override and its resource-signing key need write in the
// LLM's Workspace; plugins listed on an object show their own config only
// to a caller who may read plugins (global).
func TestWorkspaceB4_PluginConfigAndSigningKey(t *testing.T) {
	f := setupWSB4(t)
	db := f.api.service.DB
	mine, _ := f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Mine", nil)), f.inW1))
	theirs, _ := f.created(t, f.do("POST", "/api/v1/llms", body(llmAttrs("Theirs", map[string]any{"workspace_id": f.w2})), f.owner))
	plugin := &models.Plugin{Name: "Guard", Command: "file:///bin/true", HookType: "post_auth", IsActive: true,
		Config: map[string]interface{}{"token": "plugin-secret", "mode": "plugin-mode"}}
	require.NoError(t, db.Create(plugin).Error)
	for _, llm := range []uint{mine, theirs} {
		require.NoError(t, db.Create(&models.LLMPlugin{LLMID: llm, PluginID: plugin.ID, ConfigOverride: map[string]interface{}{"token": "override-secret", "mode": "override-mode"}}).Error)
	}

	cfg := func(id uint) string { return fmt.Sprintf("/api/v1/llms/%d/plugins/%d/config", id, plugin.ID) }
	key := func(id uint) string { return fmt.Sprintf("/api/v1/llms/%d/resource-signing-key", id) }
	assertCode(t, f.do("GET", cfg(theirs), nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	assertCode(t, f.do("GET", key(theirs), nil, f.inW1), http.StatusForbidden, authz.CodePermissionDenied)
	w := f.do("GET", cfg(mine), nil, f.inW1)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	// The LLM's writer reads the override; its secret fields are redacted
	// for every reader (midsommar-clean-6bg5.9).
	assert.Contains(t, w.Body.String(), "override-mode")
	assert.NotContains(t, w.Body.String(), "override-secret")
	assert.Equal(t, http.StatusOK, f.do("GET", key(mine), nil, f.inW1).Code)

	// The plugin list on an LLM: readable, without the plugin's config.
	w = f.do("GET", fmt.Sprintf("/api/v1/llms/%d/plugins", theirs), nil, f.inW1)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"Guard"`)
	assert.NotContains(t, w.Body.String(), "plugin-mode")
	assert.NotContains(t, w.Body.String(), "plugin-secret")
	w = f.do("GET", fmt.Sprintf("/api/v1/llms/%d/plugins", theirs), nil, f.owner)
	assert.Contains(t, w.Body.String(), "plugin-mode", "a plugins reader sees the config")
	assert.NotContains(t, w.Body.String(), "plugin-secret", "but never a secret field")
}

// An embedder a datasource update creates for new embedding settings lands
// in the datasource's Workspace, where its writer can manage it.
func TestWorkspaceB4_InlineEmbedderLandsWithTheDatasource(t *testing.T) {
	f := setupWSB4(t)
	id, _ := f.created(t, f.do("POST", "/api/v1/datasources", body(dsAttrs("Embeds", nil)), f.inW1))
	w := f.do("PATCH", fmt.Sprintf("/api/v1/datasources/%d", id), body(map[string]any{
		"embed_vendor": "openai", "embed_url": "https://embed.example", "embed_model": "text-embedding-3-small",
	}), f.inW1)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var ds models.Datasource
	require.NoError(t, f.api.service.DB.First(&ds, id).Error)
	require.NotNil(t, ds.EmbedderID, "the update created an embedder")
	ws, _ := f.stored(t, &models.Embedder{}, *ds.EmbedderID)
	assert.Equal(t, f.w1, ws)
}

// A move goes first and is undone when the rest of the update fails, so the
// object never stays moved with its update refused.
func TestWorkspaceB4_FailedUpdateUndoesTheMove(t *testing.T) {
	f := setupWSB4(t)
	a, _ := f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Alpha", nil)), f.inW1))
	f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Beta", nil)), f.inW1))
	// Renaming to an existing tool's name fails after the move was made.
	w := f.do("PATCH", fmt.Sprintf("/api/v1/tools/%d", a), body(map[string]any{"name": "Beta", "workspace_id": f.w2}), f.inW1W2)
	require.NotEqual(t, http.StatusOK, w.Code, w.Body.String())
	ws, _ := f.stored(t, &models.Tool{}, a)
	assert.Equal(t, f.w1, ws, "the move was undone")
}

// A move checked against the object's stored Workspace must not land when
// a concurrent request moved the object in between: the move matches only
// while the row is still where it was checked (409, nothing written), and
// the undo after a failed update only while the row is still where the
// move put it.
func TestWorkspaceB4_ConcurrentMoveConflicts(t *testing.T) {
	f := setupWSB4(t)
	db := f.api.service.DB
	id, _ := f.created(t, f.do("POST", "/api/v1/tools", body(toolAttrs("Raced", nil)), f.inW1))
	gin.SetMode(gin.TestMode)

	// The caller checked the tool in the Default Workspace, but a concurrent
	// request has since moved it to W1.
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	assert.False(t, f.api.moveObject(c, &models.Tool{}, id, f.def, f.w2))
	assert.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	ws, _ := f.stored(t, &models.Tool{}, id)
	assert.Equal(t, f.w1, ws, "the concurrent move stands")

	// Moved W1 -> W2, then a concurrent request moves it to the Default
	// before the failed update's undo runs: the undo leaves it there.
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	to := f.w2
	finish, ok := f.api.beginMove(c, &models.Tool{}, id, f.w1, &to)
	require.True(t, ok, w.Body.String())
	require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", id).UpdateColumn("workspace_id", f.def).Error)
	finish(false)
	ws, _ = f.stored(t, &models.Tool{}, id)
	assert.Equal(t, f.def, ws, "the undo does not overwrite a later move")

	// Without a concurrent move the undo puts it back.
	finish, ok = f.api.beginMove(c, &models.Tool{}, id, f.def, &to)
	require.True(t, ok)
	finish(false)
	ws, _ = f.stored(t, &models.Tool{}, id)
	assert.Equal(t, f.def, ws, "undone")

	// A row still at 0 (the Default, before the backfill) moves: the guard
	// compares the raw column.
	require.NoError(t, db.Model(&models.Tool{}).Where("id = ?", id).UpdateColumn("workspace_id", 0).Error)
	w = httptest.NewRecorder()
	c, _ = gin.CreateTestContext(w)
	require.True(t, f.api.moveObject(c, &models.Tool{}, id, 0, f.w1), w.Body.String())
	ws, _ = f.stored(t, &models.Tool{}, id)
	assert.Equal(t, f.w1, ws)
}

// onObject on a read-scoped (workspace_full) resource answers 404 before
// any 403: a caller who may not see the object never learns it exists; one
// who sees it but lacks the action gets 403.
func TestWorkspaceB4_OnObjectHidesReadScopedObjects(t *testing.T) {
	f := setupWSB4(t)
	db := f.api.service.DB
	viewerW1 := models.NewUser()
	viewerW1.Email, viewerW1.Name, viewerW1.Password, viewerW1.EmailVerified = "v1@tyk.io", "v1", "hash", true
	require.NoError(t, viewerW1.Create(db))
	require.NoError(t, db.Create(&models.RoleBinding{
		SubjectType: models.RoleBindingSubjectUser, SubjectID: viewerW1.ID, RoleID: f.roles[models.SystemRoleViewer],
		ScopeType: rbac.ScopeTypeWorkspace, ScopeID: rbac.WorkspaceScopeID(f.w1),
	}).Error)
	inW1 := &models.App{Name: "Mine", UserID: f.owner.ID, WorkspaceID: f.w1}
	inW2 := &models.App{Name: "Theirs", UserID: f.owner.ID, WorkspaceID: f.w2}
	require.NoError(t, db.Create(inW1).Error)
	require.NoError(t, db.Create(inW2).Error)

	f.api.router.POST("/ws-onobject-test/apps/:id", f.api.auth.AuthMiddleware(), f.api.rbacContext(),
		f.api.onObject(&models.App{}, authz.Write("apps")), func(c *gin.Context) { c.Status(http.StatusOK) })
	call := func(id uint, as *models.User) int {
		return f.do("POST", fmt.Sprintf("/ws-onobject-test/apps/%d", id), nil, as).Code
	}
	assert.Equal(t, http.StatusNotFound, call(inW2.ID, f.inW1), "hidden: 404, not 403")
	assert.Equal(t, http.StatusNotFound, call(inW2.ID, viewerW1))
	assert.Equal(t, http.StatusForbidden, call(inW1.ID, viewerW1), "visible without write: 403")
	assert.Equal(t, http.StatusOK, call(inW1.ID, f.inW1))
	assert.Equal(t, http.StatusOK, call(inW2.ID, f.owner))
}

// Testing with a saved filter's stored connection is executing that filter:
// execute in its Workspace.
func TestWorkspaceB4_FilterTestOfAnotherWorkspacesFilter(t *testing.T) {
	f := setupWSB4(t)
	theirs, _ := f.created(t, f.do("POST", "/api/v1/filters",
		body(map[string]any{"name": "Theirs", "description": "d", "script": "ZmlsdGVyID0gdHJ1ZQ==", "workspace_id": f.w2}), f.owner))
	assertCode(t, f.do("POST", "/api/v1/filters/test", map[string]any{"script": "filter = true", "filter_id": theirs, "input": map[string]any{"text": "x"}}, f.inW1),
		http.StatusForbidden, authz.CodePermissionDenied)
}

// A secret a token issuer references (issuers are global: they hold it in
// the Default Workspace) does not move to another Workspace; a write that
// keeps it in the Default is not a move and goes through.
func TestWorkspaceB4_IssuerReferencedSecretDoesNotMove(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "workspace-b4-test-key")
	f := setupWSB4(t)
	id, ws := f.created(t, f.do("POST", "/api/v1/secrets", body(map[string]any{"var_name": "JWKS_TOKEN", "value": "v", "workspace_id": f.def}), f.owner))
	require.Equal(t, f.def, ws)
	require.NoError(t, f.api.service.DB.Create(&models.TokenIssuer{Name: "IdP", Slug: "idp", IssuerURL: "https://idp.example.com", Enabled: true,
		RequestHeaders: map[string]string{"Authorization": "$SECRET/JWKS_TOKEN"}}).Error)

	assertCode(t, f.do("PATCH", fmt.Sprintf("/api/v1/secrets/%d", id), body(map[string]any{"workspace_id": f.w2}), f.owner),
		http.StatusUnprocessableEntity, authz.CodeInvalidWorkspace)
	ws, _ = f.stored(t, &secrets.Secret{}, id)
	assert.Equal(t, f.def, ws)

	w := f.do("PATCH", fmt.Sprintf("/api/v1/secrets/%d", id), body(map[string]any{"workspace_id": f.def, "value": "v2"}), f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	ws, _ = f.stored(t, &secrets.Secret{}, id)
	assert.Equal(t, f.def, ws)
}
