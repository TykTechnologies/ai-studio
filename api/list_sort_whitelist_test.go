package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
		"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// sortInjectionPayloads are ?sort= values a raw ORDER BY would run or
// choke on. Every whitelisted list answers each with 400.
var sortInjectionPayloads = []string{
	// Valid SQL that a raw ORDER BY would run (boolean-blind probes).
	"(CASE WHEN (SELECT count(*) FROM users)>0 THEN name ELSE id END)",
	"-(SELECT 1)",
	"name,id",
	"name DESC",
	// Statement and comment injection.
	"id; DROP TABLE users",
	"id--",
	// Not a listed name, or not in its plain form.
	"users.name", "Name", "password", "api_key", "-", "--name",
}

// listedNames is the names of a JSON:API list's rows, in order.
func listedNames(t *testing.T, r http.Handler, path string) []string {
	t.Helper()
	w := performRequest(r, "GET", path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var body struct {
		Data []struct {
			Attributes struct {
				Name string `json:"name"`
			} `json:"attributes"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
	out := []string{}
	for _, r := range body.Data {
		out = append(out, r.Attributes.Name)
	}
	return out
}

// GET /users takes ?sort= as a listed column with an optional leading '-';
// anything else is a 400 and never reaches ORDER BY. (GET /groups and GET
// /sso-profiles are Enterprise: list_sort_whitelist_enterprise_test.go.)
func TestUserListSortWhitelist(t *testing.T) {
	api, db := setupTestAPI(t)
	for _, n := range []string{"sorttest-b", "sorttest-a", "sorttest-c"} {
		require.NoError(t, db.Create(&models.User{Name: n, Email: n + "@example.com"}).Error)
	}
	lists := map[string]string{
		"users":        "/api/v1/users?all=true&sort=",
		"users search": "/api/v1/users?all=true&search=sorttest&sort=",
	}
	checkSortWhitelist(t, api.router, lists, "email", "-email_verified", "auth_source", "disabled", "is_admin", "account_type")
	// A user column outside the list (a secret) is refused too.
	w := performRequest(api.router, "GET", lists["users"]+"password", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code)
	assert.True(t, db.Migrator().HasTable(&models.User{}))
}

// checkSortWhitelist checks lists (path prefixes ending in "sort=") holding
// the rows sorttest-b, sorttest-a and sorttest-c, created in that order:
// the listed sorts order them, extra sorts are accepted, and every
// injection payload is a 400.
func checkSortWhitelist(t *testing.T, r http.Handler, lists map[string]string, extra ...string) {
	t.Helper()
	only := func(names []string) []string {
		out := []string{}
		for _, n := range names {
			if strings.HasPrefix(n, "sorttest-") {
				out = append(out, n)
			}
		}
		return out
	}
	for name, path := range lists {
		assert.Equal(t, []string{"sorttest-a", "sorttest-b", "sorttest-c"}, only(listedNames(t, r, path+"name")), name)
		assert.Equal(t, []string{"sorttest-c", "sorttest-b", "sorttest-a"}, only(listedNames(t, r, path+"-name")), name)
		assert.Equal(t, []string{"sorttest-c", "sorttest-a", "sorttest-b"}, only(listedNames(t, r, path+"-id")), name)
		assert.Equal(t, []string{"sorttest-b", "sorttest-a", "sorttest-c"}, only(listedNames(t, r, path)), name)
		for _, sort := range append([]string{"created_at", "-updated_at"}, extra...) {
			assert.Len(t, only(listedNames(t, r, path+sort)), 3, "%s sort=%s", name, sort)
		}
		for _, p := range sortInjectionPayloads {
			w := performRequest(r, "GET", path+url.QueryEscape(p), nil)
			assert.Equal(t, http.StatusBadRequest, w.Code, "%s sort=%s: %s", name, p, w.Body.String())
			assert.Contains(t, w.Body.String(), "sort must be one of", "%s sort=%s", name, p)
		}
	}
}
