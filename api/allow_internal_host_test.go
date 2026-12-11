package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// w4e: only an administrator may set or change an asset's
// allow_internal_host; an omitted value keeps the stored one.
func TestAllowInternalHostUpdate(t *testing.T) {
	gin.SetMode(gin.TestMode)
	ctx := func(user *models.User) (*gin.Context, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		if user != nil {
			c.Set("user", user)
		}
		return c, w
	}
	on, off := true, false
	admin, member := &models.User{IsAdmin: true}, &models.User{}

	c, _ := ctx(member)
	v, ok := allowInternalHostUpdate(c, true, nil, false)
	assert.True(t, ok)
	assert.True(t, v, "omitted keeps the stored value, for anyone")
	v, ok = allowInternalHostUpdate(c, true, &on, false)
	assert.True(t, ok)
	assert.True(t, v, "resending the stored value is no change")

	for _, tc := range []struct {
		user   *models.User
		stored bool
		req    *bool
	}{{member, false, &on}, {member, true, &off}, {nil, false, &on}} {
		c, w := ctx(tc.user)
		v, ok := allowInternalHostUpdate(c, tc.stored, tc.req, false)
		assert.False(t, ok)
		assert.Equal(t, tc.stored, v)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}

	c, _ = ctx(admin)
	v, ok = allowInternalHostUpdate(c, false, &on, false)
	assert.True(t, ok)
	assert.True(t, v)

	// C-M6: new hosts with the switch on need an administrator, who keeps
	// the switch only by setting it again.
	for _, req := range []*bool{nil, &on, &off} {
		c, w := ctx(member)
		v, ok = allowInternalHostUpdate(c, true, req, true)
		assert.False(t, ok)
		assert.True(t, v)
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
	for _, tc := range []struct {
		req  *bool
		want bool
	}{{nil, false}, {&off, false}, {&on, true}} {
		c, _ = ctx(admin)
		v, ok = allowInternalHostUpdate(c, true, tc.req, true)
		assert.True(t, ok)
		assert.Equal(t, tc.want, v)
	}
	// With the switch off, new hosts are an ordinary edit.
	c, _ = ctx(member)
	v, ok = allowInternalHostUpdate(c, false, nil, true)
	assert.True(t, ok)
	assert.False(t, v)
}

// asAdmin returns a request function authenticated as a new administrator.
func asAdmin(t *testing.T, api *API, db *gorm.DB) func(method, path string, body any) *httptest.ResponseRecorder {
	admin := createTestUserWithSettings(t, api.service, "netguard-admin@example.com", "Admin", true, true, true, true, false)
	admin.APIKey = "netguard-admin-test-key"
	require.NoError(t, db.Save(admin).Error)
	return func(method, path string, body any) *httptest.ResponseRecorder {
		var buf []byte
		if body != nil {
			buf, _ = json.Marshal(body)
		}
		req, _ := http.NewRequest(method, path, bytes.NewBuffer(buf))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+admin.APIKey)
		w := httptest.NewRecorder()
		api.router.ServeHTTP(w, req)
		return w
	}
}

// Through the tool API (an administrator): set on create, kept by an update
// that omits it, cleared by one that sends false. Without a user (no
// administrator) setting it is refused.
func TestToolAPI_AllowInternalHost(t *testing.T) {
	api, db := setupTestAPI(t)
	do := asAdmin(t, api, db)
	spec := base64.StdEncoding.EncodeToString([]byte(`{"openapi":"3.0.0","info":{"title":"t","version":"1"},"servers":[{"url":"http://ollama.internal:8080"}],"paths":{}}`))
	body := func(attrs map[string]any) map[string]any {
		a := map[string]any{"name": "Internal API", "tool_type": models.ToolTypeREST, "oas_spec": spec, "privacy_score": 1}
		for k, v := range attrs {
			a[k] = v
		}
		return map[string]any{"data": map[string]any{"type": "tools", "attributes": a}}
	}
	stored := func(id uint) bool {
		var tool models.Tool
		require.NoError(t, db.First(&tool, id).Error)
		return tool.AllowInternalHost
	}

	w := performRequest(api.router, "POST", "/api/v1/tools", body(map[string]any{"allow_internal_host": true}))
	require.Equal(t, http.StatusForbidden, w.Code, "not an administrator: %s", w.Body.String())

	w = do("POST", "/api/v1/tools", body(map[string]any{"allow_internal_host": true}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var tool models.Tool
	require.NoError(t, db.Where("name = ?", "Internal API").First(&tool).Error)
	assert.True(t, stored(tool.ID))
	assert.Contains(t, w.Body.String(), `"allow_internal_host":true`)

	w = performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/tools/%d", tool.ID), body(nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored(tool.ID), "an update that omits it keeps it")

	w = performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/tools/%d", tool.ID), body(map[string]any{"allow_internal_host": false}))
	require.Equal(t, http.StatusForbidden, w.Code, "not an administrator: %s", w.Body.String())
	assert.True(t, stored(tool.ID))

	w = do("PATCH", fmt.Sprintf("/api/v1/tools/%d", tool.ID), body(map[string]any{"allow_internal_host": false}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, stored(tool.ID))
}

// The same through the datasource API.
func TestDatasourceAPI_AllowInternalHost(t *testing.T) {
	api, db := setupTestAPI(t)
	do := asAdmin(t, api, db)
	body := func(attrs map[string]any) map[string]any {
		a := map[string]any{"name": "Internal vectors", "privacy_score": 1, "db_source_type": "pgvector",
			"db_conn_string": "postgres://u:p@pg.internal:5432/vec", "db_name": "docs",
			"embed_vendor": "openai", "embed_url": "https://api.openai.com/v1", "embed_model": "text-embedding-3-small"}
		for k, v := range attrs {
			a[k] = v
		}
		return map[string]any{"data": map[string]any{"type": "datasources", "attributes": a}}
	}
	stored := func(id uint) bool {
		var ds models.Datasource
		require.NoError(t, db.First(&ds, id).Error)
		return ds.AllowInternalHost
	}

	w := performRequest(api.router, "POST", "/api/v1/datasources", body(map[string]any{"allow_internal_host": true}))
	require.Equal(t, http.StatusForbidden, w.Code, "not an administrator: %s", w.Body.String())

	w = do("POST", "/api/v1/datasources", body(map[string]any{"allow_internal_host": true}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"allow_internal_host":true`)
	var ds models.Datasource
	require.NoError(t, db.Where("name = ?", "Internal vectors").First(&ds).Error)
	assert.True(t, stored(ds.ID))

	w = do("PATCH", fmt.Sprintf("/api/v1/datasources/%d", ds.ID), body(nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored(ds.ID), "an update that omits it keeps it")

	w = performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/datasources/%d", ds.ID), body(map[string]any{"allow_internal_host": false}))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = do("PATCH", fmt.Sprintf("/api/v1/datasources/%d", ds.ID), body(map[string]any{"allow_internal_host": false}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, stored(ds.ID))
}
