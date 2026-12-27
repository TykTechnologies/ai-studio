package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/notifications"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Switching on the key of an agent that awaits approval approves it, so each
// route that can needs apps:publish in the agent's Workspace too. The key of
// an ordinary App, and switching a key off, take the write permission only.
func TestAgentKeyApprovalNeedsPublish(t *testing.T) {
	f := newWorkspaceFixture(t)
	f.api.auth.MailService = notifications.NewMailService("test@example.com", "smtp.test.com", 587, "user", "pass", notifications.NewTestMailer(), false)
	owner := &models.User{Email: "owner@example.com", Name: "Owner"}
	require.NoError(t, f.db.Create(owner).Error)
	var grants authz.Grants
	engine := gin.New()
	g := engine.Group("/api/v1", func(c *gin.Context) {
		c.Set("user", &models.User{ID: 7})
		current := grants
		authz.WithContext(c, authz.NewGrantsContext(7, false, func() (authz.Grants, error) { return current, nil }))
	}, f.api.requireRoutePermission())
	g.POST("/apps/:id/activate-credential", f.api.activateAppCredential)
	g.POST("/apps/:id/deactivate-credential", f.api.deactivateAppCredential)
	g.POST("/credentials/:id/activate", f.api.activateCredential)
	g.PATCH("/credentials/:id", f.api.updateCredential)

	mk := func(kind string) *models.App {
		app := &models.App{Name: kind, Kind: kind, UserID: owner.ID, WorkspaceID: f.w1}
		require.NoError(t, app.Create(f.db))
		return app
	}
	keyOn := func(app *models.App) bool {
		var key models.Credential
		require.NoError(t, f.db.First(&key, app.CredentialID).Error)
		return key.Active
	}
	call := func(method, path, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, "/api/v1"+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		engine.ServeHTTP(w, r)
		return w
	}
	patch := `{"data":{"type":"credentials","attributes":{"active":%v}}}`
	routes := map[string]func(app *models.App) *httptest.ResponseRecorder{
		"activate-credential": func(app *models.App) *httptest.ResponseRecorder {
			return call(http.MethodPost, fmt.Sprintf("/apps/%d/activate-credential", app.ID), "")
		},
		"credentials activate": func(app *models.App) *httptest.ResponseRecorder {
			return call(http.MethodPost, fmt.Sprintf("/credentials/%d/activate", app.CredentialID), "")
		},
		"credentials PATCH": func(app *models.App) *httptest.ResponseRecorder {
			return call(http.MethodPatch, fmt.Sprintf("/credentials/%d", app.CredentialID), fmt.Sprintf(patch, true))
		},
	}
	write := []authz.Permission{authz.Read("apps"), authz.Write("apps"), authz.Read("credentials"), authz.Write("credentials")}
	writer := scoped(f.w1, write...)
	// Publish in another Workspace does not count.
	elsewhere := authz.Grants{Workspaces: map[uint]authz.Set{f.w1: authz.NewSet(write...), f.w2: authz.NewSet(authz.Publish("apps"))}}
	publisher := scoped(f.w1, append([]authz.Permission{authz.Publish("apps")}, write...)...)

	for name, on := range routes {
		t.Run(name, func(t *testing.T) {
			agent := mk(models.AppKindAgent)
			for _, grants = range []authz.Grants{writer, elsewhere} {
				w := on(agent)
				assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), `"permission":"apps:publish"`)
				assert.Contains(t, w.Body.String(), "this agent awaits approval")
				assert.False(t, keyOn(agent))
			}
			grants = publisher
			w := on(agent)
			assert.Less(t, w.Code, 300, w.Body.String())
			assert.True(t, keyOn(agent))

			// Off with the write permission; on again is an approval.
			grants = writer
			w = call(http.MethodPost, fmt.Sprintf("/apps/%d/deactivate-credential", agent.ID), "")
			assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			assert.False(t, keyOn(agent))
			assert.Equal(t, http.StatusForbidden, on(agent).Code)

			plain := mk(models.AppKindApp)
			w = on(plain)
			assert.Less(t, w.Code, 300, w.Body.String())
			assert.True(t, keyOn(plain))

			// What cannot be read is not approved.
			const cb = "test:unreadable"
			require.NoError(t, f.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
				if _, ok := tx.Statement.Dest.(*[]uint); ok {
					_ = tx.AddError(errors.New("unreadable"))
				}
			}))
			assert.Equal(t, http.StatusInternalServerError, on(agent).Code)
			require.NoError(t, f.db.Callback().Query().Remove(cb))
			assert.False(t, keyOn(agent))
		})
	}

	// Saving a key that is on already approves nothing.
	agent := mk(models.AppKindAgent)
	require.NoError(t, agent.ActivateCredential(f.db))
	grants = writer
	w := routes["credentials PATCH"](agent)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
}
