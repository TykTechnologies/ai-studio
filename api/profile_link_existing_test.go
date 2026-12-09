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

	attrs := func(name, id string, extra map[string]interface{}) map[string]interface{} {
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
