package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
)

// An App's owner is a user that exists, for plain Apps and agents alike, when
// it is created and when its owner changes.
func TestApps_OwnerExists(t *testing.T) {
	f := newAppExtFixture(t, pgtest.OpenSQLite(t))
	deleted := models.NewUser()
	deleted.Email, deleted.Name, deleted.Password = "gone@example.com", "Gone", "hash"
	require.NoError(t, deleted.Create(f.db))
	require.NoError(t, f.db.Delete(deleted).Error)

	body := func(attrs map[string]interface{}) map[string]interface{} {
		return map[string]interface{}{"data": map[string]interface{}{"type": "apps", "attributes": attrs}}
	}
	apps := func() (n int64) {
		require.NoError(t, f.db.Model(&models.App{}).Count(&n).Error)
		return n
	}
	for _, kind := range []string{models.AppKindApp, models.AppKindAgent} {
		t.Run(kind, func(t *testing.T) {
			for _, owner := range []uint{99999, deleted.ID} {
				before := apps()
				w := f.do(http.MethodPost, "/api/v1/apps", body(map[string]interface{}{"name": "x", "kind": kind, "user_id": owner}))
				require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), fmt.Sprintf("there is no user with id %d", owner))
				assert.Equal(t, before, apps(), "nothing is written")
			}
			w := f.do(http.MethodPost, "/api/v1/apps", body(map[string]interface{}{"name": "mine", "kind": kind, "user_id": f.userID}))
			require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
			var app models.App
			require.NoError(t, f.db.Last(&app).Error)
			path := fmt.Sprintf("/api/v1/apps/%d", app.ID)

			w = f.do(http.MethodPatch, path, body(map[string]interface{}{"name": "renamed", "user_id": 99999}))
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
			require.NoError(t, f.db.First(&app, app.ID).Error)
			assert.Equal(t, f.userID, app.UserID)
			assert.Equal(t, "mine", app.Name)

			// An App whose owner is gone can still be edited, also by a body
			// that repeats the owner.
			require.NoError(t, f.db.Model(&app).Update("user_id", deleted.ID).Error)
			w = f.do(http.MethodPatch, path, body(map[string]interface{}{"name": "renamed", "user_id": deleted.ID}))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			w = f.do(http.MethodPatch, path, body(map[string]interface{}{"user_id": f.userID}))
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		})
	}

	// The declarative route shares the check.
	w := f.do(http.MethodPut, appByExt+"apps/no-owner", body(map[string]interface{}{"name": "y", "description": "", "user_id": 99999, "llm_ids": []uint{}, "tool_ids": []uint{}, "datasource_ids": []uint{}, "metadata": map[string]interface{}{}}))
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
}
