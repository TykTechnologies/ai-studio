package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/config"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/audit"
)

func TestVendorIdentities(t *testing.T) {
	const path = "/api/v1/vendor-identities/github_copilot"
	api, db := setupTestAPI(t)
	trail := &reportedChanges{Service: audit.NewService(nil, config.AuditConfig{})}
	api.SetAuditService(trail)
	call := func(method, path string, body any, status int, out any) string {
		t.Helper()
		w := performRequest(api.router, method, path, body)
		require.Equal(t, status, w.Code, "%s %s: %s", method, path, w.Body)
		if out != nil {
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), out))
		}
		return w.Body.String()
	}
	if !config.IsEnterprise() {
		for _, r := range [][2]string{{"GET", ""}, {"PUT", "/1"}, {"DELETE", "/1"}, {"POST", "/import"}} {
			assert.Contains(t, call(r[0], path+r[1], gin.H{"email": "a", "csv": "a"}, http.StatusPaymentRequired, nil), authz.CodeEnterpriseRequired)
		}
		return
	}

	ana, ben := models.User{Email: "ana@example.com", Name: "Ana"}, models.User{Email: "ben@example.com", Name: "Ben"}
	require.NoError(t, db.Create(&ana).Error)
	require.NoError(t, db.Create(&ben).Error)
	for _, actor := range []string{"octo-ana#1", "octo-ben#2", "octo-cat#3"} {
		require.NoError(t, db.Create(&models.VendorUsageDay{ConnectorID: 1, Vendor: "github_copilot", Product: "copilot", Day: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
			ActorType: models.VendorActorUser, Actor: actor, Currency: "credits"}).Error)
	}
	list := func(query string) VendorIdentitiesResponse {
		t.Helper()
		var out VendorIdentitiesResponse
		call("GET", path+query, nil, http.StatusOK, &out)
		return out
	}
	names := func(l VendorIdentitiesResponse) string {
		out := []string{}
		for _, v := range l.Data {
			out = append(out, v.Name)
		}
		return strings.Join(out, " ")
	}
	got := list("")
	assert.Equal(t, 3, got.Total)
	assert.Equal(t, 3, got.Unmapped)
	require.Len(t, got.Data, 3)
	assert.Nil(t, got.Data[0].User)
	assert.Equal(t, "2026-12-01", *got.Data[0].LastDay)

	call("PUT", path+"/1", gin.H{"email": "ana@example.com"}, http.StatusNoContent, nil)
	call("PUT", path+"/1", gin.H{"email": "ana@example.com"}, http.StatusNoContent, nil)
	call("PUT", path+"/1", gin.H{"email": "nobody@example.com"}, http.StatusBadRequest, nil)
	call("PUT", path+"/1", gin.H{}, http.StatusBadRequest, nil)
	call("PUT", path+"/99", gin.H{"email": "ana@example.com"}, http.StatusNotFound, nil)
	call("PUT", "/api/v1/vendor-identities/anthropic/1", gin.H{"email": "ana@example.com"}, http.StatusBadRequest, nil)
	call("GET", "/api/v1/vendor-identities/anthropic", nil, http.StatusBadRequest, nil)

	got = list("?search=ANA@")
	require.Equal(t, "octo-ana", names(got))
	assert.Equal(t, &VendorIdentityUser{ID: ana.ID, Name: "Ana", Email: "ana@example.com"}, got.Data[0].User)
	assert.Equal(t, 2, got.Unmapped, "of all users, not of those found")
	assert.Equal(t, "octo-ben octo-cat", names(list("?unmapped=true")))
	assert.Equal(t, "octo-cat", names(list("?page_size=2&page=2")))
	assert.Empty(t, names(list("?page_size=2&page=9223372036854775807")))

	var done VendorIdentityImportResponse
	call("POST", path+"/import", gin.H{"csv": "username,email\nocto-ana,ben@example.com\nocto-ben,ben@example.com\nocto-cat,nobody@example.com\n"}, http.StatusOK, &done)
	assert.Equal(t, 2, done.Mapped)
	require.Len(t, done.Refused, 1)
	assert.Equal(t, 4, done.Refused[0].Line)
	call("POST", path+"/import", gin.H{"csv": "octo-ana,ben@example.com"}, http.StatusBadRequest, nil)
	call("POST", path+"/import", gin.H{"csv": strings.Repeat("a", maxIdentityImport)}, http.StatusRequestEntityTooLarge, nil)
	var none VendorIdentityImportResponse
	assert.Contains(t, call("POST", path+"/import", gin.H{"csv": "username,email\nocto-ana,ben@example.com"}, http.StatusOK, &none), `"refused":[]`)
	assert.Equal(t, 1, none.Unchanged)

	call("DELETE", path+"/1", nil, http.StatusNoContent, nil)
	call("DELETE", path+"/1", nil, http.StatusNotFound, nil)

	// What changed is on the record, and nothing for a call that changed nothing.
	require.Len(t, trail.changes, 3)
	assert.Nil(t, trail.changes[0].Old)
	assert.Equal(t, ana.ID, trail.changes[0].New.(*models.VendorIdentity).UserID)
	before, after := trail.changes[1].Old.(*models.VendorIdentityImport), trail.changes[1].New.(*models.VendorIdentityImport)
	assert.Equal(t, models.JSONMap{"1": ana.ID}, before.Mappings)
	assert.Equal(t, models.JSONMap{"1": ben.ID, "2": ben.ID}, after.Mappings)
	assert.Nil(t, trail.changes[2].New)
}
