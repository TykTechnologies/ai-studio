package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The App lists take ?sort= as a whitelisted column with an optional leading
// '-'. Anything else, an SQL expression above all, is a 400 on every list
// that takes it, and never reaches ORDER BY.
func TestAppListSortWhitelist(t *testing.T) {
	api, db := setupTestAPI(t)
	user := &models.User{Email: "sorter@example.com", Name: "Sorter", IsAdmin: true, EmailVerified: true}
	require.NoError(t, user.Create(db))
	for _, n := range []string{"sorttest-b", "sorttest-a", "sorttest-c"} {
		require.NoError(t, db.Create(&models.App{Name: n, UserID: user.ID}).Error)
	}

	names := func(w *httptest.ResponseRecorder) []string {
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var body struct {
			Data []struct {
				Attributes struct {
					Name string `json:"name"`
				} `json:"attributes"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &body))
		out := make([]string, 0, len(body.Data))
		for _, a := range body.Data {
			out = append(out, a.Attributes.Name)
		}
		return out
	}
	userApps := func(sort string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request, _ = http.NewRequest("GET", "/common/apps?all=true&sort="+sort, nil)
		c.Set("user", user)
		api.getUserApps(c)
		return w
	}
	// Each list that takes ?sort=: the admin list, its search form, the
	// search endpoint and the caller's own Apps.
	lists := map[string]func(sort string) *httptest.ResponseRecorder{
		"list": func(sort string) *httptest.ResponseRecorder {
			return performRequest(api.router, "GET", "/api/v1/apps?all=true&sort="+sort, nil)
		},
		"list search": func(sort string) *httptest.ResponseRecorder {
			return performRequest(api.router, "GET", "/api/v1/apps?all=true&search=sorttest&sort="+sort, nil)
		},
		"search": func(sort string) *httptest.ResponseRecorder {
			return performRequest(api.router, "GET", "/api/v1/apps/search?all=true&search_term=sorttest&sort="+sort, nil)
		},
		"user apps": userApps,
	}

	t.Run("allowed sorts", func(t *testing.T) {
		for name, list := range lists {
			assert.Equal(t, []string{"sorttest-a", "sorttest-b", "sorttest-c"}, names(list("name")), name)
			assert.Equal(t, []string{"sorttest-c", "sorttest-b", "sorttest-a"}, names(list("-name")), name)
			assert.Equal(t, []string{"sorttest-c", "sorttest-a", "sorttest-b"}, names(list("-id")), name)
			assert.Equal(t, []string{"sorttest-b", "sorttest-a", "sorttest-c"}, names(list("")), name)
			for _, sort := range []string{"description", "user_id", "monthly_budget", "workspace_id", "kind", "is_active", "created_at", "-updated_at"} {
				assert.Len(t, names(list(sort)), 3, "%s sort=%s", name, sort)
			}
		}
	})

	t.Run("anything else is 400", func(t *testing.T) {
		payloads := []string{
			// Valid SQL that a raw ORDER BY would run (boolean-blind probes).
			"(CASE WHEN (SELECT count(*) FROM users)>0 THEN name ELSE id END)",
			"-(SELECT 1)",
			"name,id",
			"name DESC",
			// Statement and comment injection.
			"id; DROP TABLE apps",
			"id--",
			// Not a whitelisted column, or not in its plain form.
			"apps.name", "Name", "users.email", "secret", "-", "--name",
		}
		for name, list := range lists {
			for _, p := range payloads {
				w := list(url.QueryEscape(p))
				assert.Equal(t, http.StatusBadRequest, w.Code, "%s sort=%s: %s", name, p, w.Body.String())
				assert.Contains(t, w.Body.String(), "sort must be one of", "%s sort=%s", name, p)
			}
		}
		assert.True(t, db.Migrator().HasTable(&models.App{}))
	})
}
