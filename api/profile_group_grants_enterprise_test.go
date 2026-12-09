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
)

// A profile's default team and group mapping decide which teams its
// sign-ins join, so with sso-profiles:write alone a caller could map their
// own identity provider onto an Administrator team and sign in as a new
// user (2bg6). Saving a profile that maps a team holding roles beyond the
// caller's own needs a full administrator, as adding members does (A3).
func TestProfileGroupMappingWithinOwnGrants(t *testing.T) {
	f := setupGrantGuardFixture(t)
	db := f.api.service.DB
	require.NoError(t, models.MigrateProfiles(db))

	writer := models.NewUser()
	writer.Email, writer.Name, writer.Password, writer.EmailVerified = "ssowriter@tyk.io", "SSO writer", "hash", true
	require.NoError(t, writer.Create(db))
	w := f.do("POST", "/api/v1/rbac/roles", RoleInput{Name: "SSO writer",
		Permissions: []string{"sso-profiles:read", "sso-profiles:write", "llms:read", "llms:write"}}, f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var role struct{ Data RoleResponse }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &role))
	f.bind(t, "user", writer.ID, uintFromString(t, role.Data.ID))
	// The default team every sign-in joins carries no roles here.
	plain := &models.Group{Name: "Plain"}
	require.NoError(t, db.Create(plain).Error)

	id := func(g uint) string { return fmt.Sprint(g) }
	attrs := func(name, pid string, def uint, mapping map[string]string) map[string]interface{} {
		return profileAttrs(name, pid, map[string]interface{}{
			"default_user_group_id": id(def),
			"user_group_mapping":    mapping,
		})
	}
	stored := func(pid string) *models.Profile {
		t.Helper()
		var p models.Profile
		if err := db.Where("profile_id = ?", pid).First(&p).Error; err != nil {
			return nil
		}
		return &p
	}

	// Create: a mapping or default team beyond the caller's grants is refused.
	for name, body := range map[string]map[string]interface{}{
		"mapped admin team":   attrs("A", "map-admin", plain.ID, map[string]string{"idp-admins": id(f.adminTeam)}),
		"default admin team":  attrs("B", "def-admin", f.adminTeam, nil),
		"mapped beyond grant": attrs("C", "map-read", plain.ID, map[string]string{"readers": id(f.readTeam)}),
	} {
		w := f.do("POST", "/api/v1/sso-profiles", body, writer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", name, w.Body.String())
	}
	for _, pid := range []string{"map-admin", "def-admin", "map-read"} {
		assert.Nil(t, stored(pid), "%s not created", pid)
	}

	// Within the caller's grants: allowed.
	w = f.do("POST", "/api/v1/sso-profiles", attrs("Mine", "mine", plain.ID, map[string]string{"llm": id(f.llmTeam)}), writer)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	// Update: re-pointing a mapping, or the default team, at the Administrator
	// team is refused and nothing is written.
	w = f.do("PUT", "/api/v1/sso-profiles/mine", attrs("Mine", "mine", plain.ID, map[string]string{"llm": id(f.adminTeam)}), writer)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	w = f.do("PUT", "/api/v1/sso-profiles/mine", attrs("Mine", "mine", f.adminTeam, map[string]string{"llm": id(f.llmTeam)}), writer)
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	p := stored("mine")
	require.NotNil(t, p)
	assert.Equal(t, id(plain.ID), p.DefaultUserGroupID)
	assert.Equal(t, id(f.llmTeam), p.UserGroupMapping["llm"])

	// Edits that keep the profile within the caller's grants are allowed.
	w = f.do("PUT", "/api/v1/sso-profiles/mine", attrs("Mine renamed", "mine", plain.ID, map[string]string{"llm-team": id(f.llmTeam)}), writer)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "Mine renamed", stored("mine").Name)

	// A full administrator maps the Administrator team. The writer may not
	// edit that profile at all: pointing it at their own identity provider,
	// or re-keying the mapping so everyone lands in that team, adds no new
	// team but signs new users into it.
	w = f.do("POST", "/api/v1/sso-profiles", attrs("Admins", "admins", plain.ID, map[string]string{"idp-admins": id(f.adminTeam)}), f.owner)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	moved := attrs("Admins", "admins", plain.ID, map[string]string{"idp-admins": id(f.adminTeam)})
	moved["data"].(map[string]interface{})["attributes"].(map[string]interface{})["provider_config"] = map[string]interface{}{
		"CallbackBaseURL": "http://localhost:8080/",
		"UseProviders":    []map[string]interface{}{{"Name": "gplus", "Key": "attacker-key", "Secret": "attacker-secret"}},
	}
	for name, body := range map[string]map[string]interface{}{
		"provider re-pointed": moved,
		"mapping re-keyed":    attrs("Admins", "admins", plain.ID, map[string]string{"everyone": id(f.adminTeam)}),
		"renamed only":        attrs("Admins renamed", "admins", plain.ID, map[string]string{"idp-admins": id(f.adminTeam)}),
	} {
		w = f.do("PUT", "/api/v1/sso-profiles/admins", body, writer)
		assert.Equal(t, http.StatusForbidden, w.Code, "%s: %s", name, w.Body.String())
	}
	p = stored("admins")
	assert.Equal(t, "Admins", p.Name, "nothing written")
	assert.NotContains(t, fmt.Sprint(p.ProviderConfig), "attacker-key")
	assert.Equal(t, map[string]string{"idp-admins": id(f.adminTeam)}, map[string]string(p.UserGroupMapping))

	// The full administrator may map anything.
	w = f.do("PUT", "/api/v1/sso-profiles/mine", attrs("Mine", "mine", f.adminTeam, map[string]string{"llm": id(f.adminTeam)}), f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
