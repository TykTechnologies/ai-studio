package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
	"github.com/TykTechnologies/midsommar/v2/services/vendorusage"
)

func TestVendorConnectors(t *testing.T) {
	t.Setenv("TYK_AI_SECRET_KEY", "vendor-connectors-unit-test")
	const path, key, newKey = "/api/v1/vendor-connectors", "sk-ant-admin01-not-a-real-key", "sk-ant-usr01-not-a-real-key"
	api, db := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	call := func(method, path string, body any, status int, out any) string {
		t.Helper()
		w := performRequest(api.router, method, path, body)
		require.Equal(t, status, w.Code, "%s %s: %s", method, path, w.Body)
		assert.NotContains(t, w.Body.String(), "not-a-real-key")
		assert.NotContains(t, w.Body.String(), "$ENC/")
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}
	input := gin.H{"vendor": "anthropic", "name": "Console", "api_key": key}

	if !config.IsEnterprise() {
		for _, r := range [][2]string{{"GET", ""}, {"POST", ""}, {"PATCH", "/1"}, {"DELETE", "/1"}, {"POST", "/1/pause"}, {"POST", "/1/resume"}, {"POST", "/1/test"}, {"POST", "/1/run"}} {
			assert.Contains(t, call(r[0], path+r[1], input, http.StatusPaymentRequired, nil), authz.CodeEnterpriseRequired)
		}
		assert.Empty(t, trail.changes)
		return
	}

	var list VendorConnectorsResponse
	call("GET", path, nil, http.StatusOK, &list)
	assert.Empty(t, list.Data)
	require.NotEmpty(t, list.Vendors)
	assert.Equal(t, "anthropic", list.Vendors[0].ID)
	assert.NotEmpty(t, list.Vendors[0].KeyHelp)
	assert.NotEmpty(t, list.Vendors[0].Notes)

	for name, body := range map[string]any{
		"no key":          gin.H{"vendor": "anthropic", "name": "a"},
		"no name":         gin.H{"vendor": "anthropic", "api_key": key},
		"unknown vendor":  gin.H{"vendor": "a", "name": "a", "api_key": key},
		"key of another":  gin.H{"vendor": "anthropic", "name": "a", "api_key": "xai-not-a-real-key"},
		"unknown setting": gin.H{"vendor": "anthropic", "name": "a", "api_key": key, "config": gin.H{"not-a-real-key": "b"}},
		"no text":         gin.H{"vendor": "anthropic", "name": "a", "api_key": key, "config": gin.H{"a": 1}},
	} {
		t.Log(name)
		call("POST", path, body, http.StatusBadRequest, nil)
	}
	assert.Empty(t, trail.changes, "nothing was changed")

	var one VendorConnectorResponse
	call("POST", path, input, http.StatusCreated, &one)
	assert.Equal(t, "Console", one.Data.Name)
	assert.Nil(t, one.Data.ImportedThrough)
	assert.Nil(t, one.Data.LastRunAt)
	assert.Equal(t, map[string]string{}, one.Data.Config)
	id := fmt.Sprintf("%s/%d", path, one.Data.ID)
	stored := func() models.VendorConnector {
		var c models.VendorConnector
		require.NoError(t, db.First(&c, one.Data.ID).Error)
		return c
	}
	ran := func() {
		require.NoError(t, db.Model(&models.VendorConnector{ID: one.Data.ID}).Updates(map[string]any{"last_run_at": time.Now(), "last_error": "a", "imported_through": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}).Error)
	}

	ran()
	call("GET", path, nil, http.StatusOK, &list)
	require.Len(t, list.Data, 1)
	assert.Equal(t, "2026-12-01", *list.Data[0].ImportedThrough)
	assert.Equal(t, "a", list.Data[0].LastError)

	// A new name alone does not start a run; a new key does.
	call("PATCH", id, gin.H{"name": "Claude Console"}, http.StatusOK, &one)
	assert.Equal(t, "Claude Console", one.Data.Name)
	assert.NotNil(t, one.Data.LastRunAt)
	call("PATCH", id, gin.H{"api_key": newKey}, http.StatusOK, nil)
	c := stored()
	assert.Nil(t, c.LastRunAt)
	got, err := c.APIKey()
	require.NoError(t, err)
	assert.Equal(t, newKey, got)
	call("PATCH", id, gin.H{"api_key": ""}, http.StatusBadRequest, nil)

	call("POST", id+"/pause", nil, http.StatusOK, &one)
	assert.True(t, one.Data.Paused)
	call("POST", id+"/run", nil, http.StatusBadRequest, nil)
	call("POST", id+"/resume", nil, http.StatusOK, &one)
	assert.False(t, one.Data.Paused)
	ran()
	call("POST", id+"/run", nil, http.StatusAccepted, nil)
	assert.Nil(t, stored().LastRunAt)

	// A secret can only be used by someone who can read it.
	secret := "$SECRET/NOT_THERE"
	call("PATCH", id, gin.H{"api_key": secret}, http.StatusForbidden, nil)
	call("POST", path, gin.H{"vendor": "anthropic", "name": "a", "api_key": secret}, http.StatusForbidden, nil)

	// A key that cannot be read is an answer of the test, not a failure of it.
	_, _, err = vendorusage.Update(db, one.Data.ID, vendorusage.Input{APIKey: &secret})
	require.NoError(t, err)
	var test VendorConnectorTest
	call("POST", id+"/test", nil, http.StatusOK, &test)
	assert.False(t, test.OK)
	assert.Contains(t, test.Error, "the key cannot be read")

	require.NoError(t, db.Create(&models.VendorUsageDay{ConnectorID: one.Data.ID, Vendor: "anthropic", Product: "claude_code", Day: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), ActorType: models.VendorActorUser, Actor: "a@example.com"}).Error)
	call("DELETE", id, nil, http.StatusNoContent, nil)
	var days int64
	require.NoError(t, db.Model(&models.VendorUsageDay{}).Count(&days).Error)
	assert.Zero(t, days, "what it imported is deleted too")
	for _, r := range [][2]string{{"PATCH", id}, {"DELETE", id}, {"POST", id + "/pause"}, {"POST", id + "/test"}, {"POST", id + "/run"}, {"DELETE", path + "/a"}} {
		call(r[0], r[1], gin.H{}, http.StatusNotFound, nil)
	}

	// Each change is on the record, with what it was before and without the key.
	require.Len(t, trail.changes, 6)
	assert.Nil(t, trail.changes[0].Old)
	assert.Nil(t, trail.changes[5].New)
	data, err := json.Marshal(trail.changes)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "not-a-real-key")
	assert.NotContains(t, string(data), "$ENC/")
}

// Without a key to encrypt with, nothing is stored.
func TestVendorConnectors_NoEncryptionKey(t *testing.T) {
	if !config.IsEnterprise() {
		t.Skip("Enterprise only")
	}
	t.Setenv("TYK_AI_SECRET_KEY", "")
	api, db := setupTestAPI(t)
	w := performRequest(api.router, "POST", "/api/v1/vendor-connectors", gin.H{"vendor": "anthropic", "name": "a", "api_key": "sk-ant-admin01-not-a-real-key"})
	assert.Equal(t, http.StatusConflict, w.Code, w.Body)
	assert.Contains(t, w.Body.String(), "TYK_AI_SECRET_KEY")
	var n int64
	require.NoError(t, db.Model(&models.VendorConnector{}).Count(&n).Error)
	assert.Zero(t, n)
}

func TestVendorConnectorRoutes_Annotated(t *testing.T) {
	api, _ := setupTestAPI(t)
	for key, perm := range map[string]authz.Permission{
		"GET /api/v1/vendor-connectors":             authz.Read("vendor-usage"),
		"POST /api/v1/vendor-connectors":            authz.Write("vendor-usage"),
		"PATCH /api/v1/vendor-connectors/:id":       authz.Write("vendor-usage"),
		"DELETE /api/v1/vendor-connectors/:id":      authz.Delete("vendor-usage"),
		"POST /api/v1/vendor-connectors/:id/pause":  authz.Write("vendor-usage"),
		"POST /api/v1/vendor-connectors/:id/resume": authz.Write("vendor-usage"),
		"POST /api/v1/vendor-connectors/:id/test":   authz.Execute("vendor-usage"),
		"POST /api/v1/vendor-connectors/:id/run":    authz.Execute("vendor-usage"),

		"GET /api/v1/vendor-seat-prices":                authz.Read("vendor-usage"),
		"PUT /api/v1/vendor-seat-prices":                authz.Write("vendor-usage"),
		"DELETE /api/v1/vendor-seat-prices/:id":         authz.Delete("vendor-usage"),
		"GET /api/v1/analytics/developer-costs":         authz.Read("vendor-usage"),
		"GET /api/v1/analytics/developer-costs/entries": authz.Read("vendor-usage"),

		"GET /api/v1/vendor-identities/:vendor":         authz.Read("vendor-usage"),
		"PUT /api/v1/vendor-identities/:vendor/:id":     authz.Write("vendor-usage"),
		"DELETE /api/v1/vendor-identities/:vendor/:id":  authz.Write("vendor-usage"),
		"POST /api/v1/vendor-identities/:vendor/import": authz.Write("vendor-usage"),
	} {
		e, ok := api.routePerms[key]
		require.True(t, ok, key)
		assert.Equal(t, perm, e.perm, key)
	}
}
