//go:build enterprise
// +build enterprise

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/gin-gonic/gin"
)

// E-H3: link_existing_users is off unless set, round-trips through the
// profile API, and an update that omits it keeps the stored value (a
// profile backfilled on upgrade keeps linking until an administrator turns
// it off).
func TestProfileLinkExistingUsers(t *testing.T) {
	api, r, db := setupProfileTestService(t)
	r.POST("/api/v1/sso-profiles", api.createProfile)
	r.GET("/api/v1/sso-profiles/:profile_id", api.getProfile)
	r.PUT("/api/v1/sso-profiles/:profile_id", api.updateProfile)

	attrs := profileAttrs
	link := func(body []byte) bool {
		t.Helper()
		var resp struct {
			Data ProfileResponse `json:"data"`
		}
		require.NoError(t, json.Unmarshal(body, &resp), string(body))
		return resp.Data.Attributes.LinkExistingUsers
	}
	stored := func(id string) bool {
		t.Helper()
		var p models.Profile
		require.NoError(t, db.Where("profile_id = ?", id).First(&p).Error)
		return p.LinkExistingUsers
	}

	w := performRequest(r, "POST", "/api/v1/sso-profiles", attrs("Off by default", "off-default", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.False(t, link(w.Body.Bytes()))
	assert.False(t, stored("off-default"))

	w = performRequest(r, "POST", "/api/v1/sso-profiles", attrs("Linking", "linking", map[string]interface{}{"link_existing_users": true}))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, link(w.Body.Bytes()))
	w = performRequest(r, "GET", "/api/v1/sso-profiles/linking", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, link(w.Body.Bytes()))

	// Omitted on update: kept.
	w = performRequest(r, "PUT", "/api/v1/sso-profiles/linking", attrs("Linking renamed", "linking", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, link(w.Body.Bytes()))
	assert.True(t, stored("linking"))

	// Set on update: written.
	w = performRequest(r, "PUT", "/api/v1/sso-profiles/linking", attrs("Linking renamed", "linking", map[string]interface{}{"link_existing_users": false}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, link(w.Body.Bytes()))
	assert.False(t, stored("linking"))
	w = performRequest(r, "PUT", "/api/v1/sso-profiles/off-default", attrs("Off by default", "off-default", map[string]interface{}{"link_existing_users": true}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored("off-default"))
}

func profileAttrs(name, id string, extra map[string]interface{}) map[string]interface{} {
	a := map[string]interface{}{
		"name":          name,
		"profile_id":    id,
		"action_type":   "GenerateOrLoginUserProfile",
		"type":          "redirect",
		"provider_name": "SocialProvider",
		"provider_config": map[string]interface{}{
			"CallbackBaseURL": "http://localhost:8080/",
			"UseProviders": []map[string]interface{}{
				{"Name": "gplus", "Key": "test-key", "Secret": "test-secret"},
			},
		},
		"identity_handler_config": map[string]interface{}{"DashboardCredential": "test-cred"},
		"default_user_group_id":   "1",
	}
	for k, v := range extra {
		a[k] = v
	}
	return map[string]interface{}{"data": map[string]interface{}{"type": "sso-profiles", "attributes": a}}
}

// While link_existing_users is on, the profile's identity provider may sign
// in to any unclaimed local account, an administrator's included, so
// turning it on, and any edit that leaves it on, needs a full administrator
// (as is_admin does, E-H1). sso-profiles:write alone may create profiles
// without it, edit them, and turn it off.
func TestProfileLinkExistingUsers_TurningOnNeedsFullAdmin(t *testing.T) {
	api, r, db := setupProfileTestService(t)
	r.POST("/api/v1/sso-profiles", api.createProfile)
	r.PUT("/api/v1/sso-profiles/:profile_id", api.updateProfile)
	var caller models.User
	require.NoError(t, db.First(&caller).Error)
	// The same caller holding only sso-profiles read and write.
	writer := gin.New()
	writer.Use(func(c *gin.Context) {
		c.Set("user", &caller)
		authz.WithContext(c, authz.NewContext(caller.ID, false, func() (authz.Set, error) {
			return authz.NewSet(authz.Read("sso-profiles"), authz.Write("sso-profiles")), nil
		}))
	})
	writer.POST("/api/v1/sso-profiles", api.createProfile)
	writer.PUT("/api/v1/sso-profiles/:profile_id", api.updateProfile)
	stored := func(id string) bool {
		t.Helper()
		var p models.Profile
		require.NoError(t, db.Where("profile_id = ?", id).First(&p).Error)
		return p.LinkExistingUsers
	}
	on := map[string]interface{}{"link_existing_users": true}
	off := map[string]interface{}{"link_existing_users": false}

	// Create: on refused, off or omitted allowed.
	w := performRequest(writer, "POST", "/api/v1/sso-profiles", profileAttrs("Writer on", "writer-on", on))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "full administrator")
	var n int64
	require.NoError(t, db.Model(&models.Profile{}).Where("profile_id = ?", "writer-on").Count(&n).Error)
	assert.Zero(t, n, "nothing created")
	w = performRequest(writer, "POST", "/api/v1/sso-profiles", profileAttrs("Writer", "writer", nil))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Update: off -> on refused; the stored value stays off.
	w = performRequest(writer, "PUT", "/api/v1/sso-profiles/writer", profileAttrs("Writer", "writer", on))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.False(t, stored("writer"))

	// A full administrator turns it on.
	w = performRequest(r, "PUT", "/api/v1/sso-profiles/writer", profileAttrs("Writer", "writer", on))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, stored("writer"))

	// While it is on, a non-admin edit that leaves it on is refused (sent
	// again, or omitted): pointing the provider elsewhere would take over
	// unclaimed accounts.
	moved := profileAttrs("Writer", "writer", on)
	moved["data"].(map[string]interface{})["attributes"].(map[string]interface{})["provider_config"] = map[string]interface{}{
		"CallbackBaseURL": "http://localhost:8080/",
		"UseProviders":    []map[string]interface{}{{"Name": "gplus", "Key": "attacker-key", "Secret": "attacker-secret"}},
	}
	w = performRequest(writer, "PUT", "/api/v1/sso-profiles/writer", moved)
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = performRequest(writer, "PUT", "/api/v1/sso-profiles/writer", profileAttrs("Writer renamed", "writer", nil))
	require.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	var p models.Profile
	require.NoError(t, db.Where("profile_id = ?", "writer").First(&p).Error)
	assert.Equal(t, "Writer", p.Name, "nothing written")
	assert.NotContains(t, fmt.Sprint(p.ProviderConfig), "attacker-key")
	assert.True(t, p.LinkExistingUsers)

	// Turning it off stays with sso-profiles:write, and so does any edit
	// once it is off.
	w = performRequest(writer, "PUT", "/api/v1/sso-profiles/writer", profileAttrs("Writer renamed", "writer", off))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, stored("writer"))
	w = performRequest(writer, "PUT", "/api/v1/sso-profiles/writer", profileAttrs("Writer renamed again", "writer", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, stored("writer"))

	// A full administrator creates one with it on.
	w = performRequest(r, "POST", "/api/v1/sso-profiles", profileAttrs("Admin on", "admin-on", on))
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.True(t, stored("admin-on"))
}
