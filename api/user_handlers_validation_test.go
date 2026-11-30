package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/auth"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Regression: POST /api/v1/users with a flat JSON body (no JSON:API envelope)
// used to return 201 and create a user with an empty email and name.
func TestCreateUser_RejectsFlatBody(t *testing.T) {
	api, _, _ := setupTestAPIWithAdminUser(t)
	db := api.service.DB

	var before int64
	require.NoError(t, db.Model(&models.User{}).Count(&before).Error)

	flat := map[string]interface{}{
		"email":    "flat@example.com",
		"name":     "Flat Body",
		"password": "Passw0rd-123",
	}
	w := performRequest(api.router, "POST", "/api/v1/users", flat)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	var after int64
	require.NoError(t, db.Model(&models.User{}).Count(&after).Error)
	assert.Equal(t, before, after, "no user row must be created from a flat body")

	var empty int64
	require.NoError(t, db.Model(&models.User{}).Where("email = ''").Count(&empty).Error)
	assert.Zero(t, empty, "no user with an empty email may exist")
}

func TestCreateUser_RequiresEmailAndName(t *testing.T) {
	api, _, _ := setupTestAPIWithAdminUser(t)

	cases := map[string]map[string]interface{}{
		"missing email": {"name": "No Email", "password": "Passw0rd-123"},
		"missing name":  {"email": "noname@example.com", "password": "Passw0rd-123"},
		"bad email":     {"email": "not-an-email", "name": "Bad", "password": "Passw0rd-123"},
	}
	for name, attrs := range cases {
		t.Run(name, func(t *testing.T) {
			body := map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": attrs}}
			w := performRequest(api.router, "POST", "/api/v1/users", body)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		})
	}
}

// PATCH with a flat body must not blank the user's email and name.
func TestUpdateUser_RejectsFlatBody(t *testing.T) {
	api, _, admin := setupTestAPIWithAdminUser(t)
	db := api.service.DB

	flat := map[string]interface{}{"name": "Renamed"}
	w := performRequest(api.router, "PATCH", fmt.Sprintf("/api/v1/users/%d", admin.ID), flat)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	var fresh models.User
	require.NoError(t, db.First(&fresh, admin.ID).Error)
	assert.Equal(t, admin.Email, fresh.Email)
	assert.Equal(t, admin.Name, fresh.Name)
}

// TAS-22: an admin-created user gets the same password policy as sign-up
// and reset. A weak password is refused with the policy message and no user
// is created.
func TestCreateUser_EnforcesPasswordPolicy(t *testing.T) {
	api, _, _ := setupTestAPIWithAdminUser(t)
	db := api.service.DB

	const classes = "password must contain at least one uppercase letter, one lowercase letter, one number, and one special character"
	weak := []struct{ pw, want string }{
		{"qwe123", "password must be at least 8 characters long"},
		{"password", classes},
		{"Password1", classes},
		{"qweASD123", classes},
		{"PASSWORD123!", classes},
		{"", "password must be at least 8 characters long"},
	}
	for i, tc := range weak {
		t.Run("weak "+tc.pw, func(t *testing.T) {
			email := fmt.Sprintf("weak-%d@example.com", i)
			body := map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": map[string]interface{}{
				"email": email, "name": "Weak", "password": tc.pw,
			}}}
			w := performRequest(api.router, "POST", "/api/v1/users", body)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), tc.want)

			var n int64
			require.NoError(t, db.Model(&models.User{}).Where("email = ?", email).Count(&n).Error)
			assert.Zero(t, n, "no user may be created with a weak password")
		})
	}

	for i, pw := range []string{"qweASD123_", "Passw0rd-123", "Sp ace 9aA", "Eur0€sign"} {
		t.Run("compliant "+pw, func(t *testing.T) {
			email := fmt.Sprintf("ok-%d@example.com", i)
			body := map[string]interface{}{"data": map[string]interface{}{"type": "users", "attributes": map[string]interface{}{
				"email": email, "name": "Ok", "password": pw,
			}}}
			w := performRequest(api.router, "POST", "/api/v1/users", body)
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

			var u models.User
			require.NoError(t, db.Where("email = ?", email).First(&u).Error)
			assert.True(t, u.DoesPasswordMatch(pw), "the user signs in with the password given")
		})
	}
}

// TAS-22: /auth/config serves the enforced password policy, without a
// session, so every console form checks what the server checks.
func TestAuthConfig_ServesPasswordPolicy(t *testing.T) {
	api, _, _ := setupTestAPIWithAdminUser(t)

	w := performRequest(api.router, "GET", "/auth/config", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	// The wire shape the console reads: exactly these five fields, with the
	// values of the policy the server enforces.
	var body struct {
		PasswordPolicy map[string]interface{} `json:"password_policy"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	policy := auth.DefaultPasswordPolicy()
	assert.Equal(t, map[string]interface{}{
		"min_length":      float64(policy.MinLength),
		"require_upper":   policy.RequireUpper,
		"require_lower":   policy.RequireLower,
		"require_digit":   policy.RequireDigit,
		"require_special": policy.RequireSpecial,
	}, body.PasswordPolicy)

	var cfg FrontendConfig
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &cfg))
	assert.Equal(t, auth.DefaultPasswordPolicy(), cfg.PasswordPolicy, "the served policy is the enforced one")
}
