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
	done := map[string]int{"activate-credential": http.StatusNoContent, "credentials activate": http.StatusOK, "credentials PATCH": http.StatusOK}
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
			assert.Equal(t, done[name], w.Code, w.Body.String())
			assert.True(t, keyOn(agent))

			// Off with the write permission; on again is an approval.
			grants = writer
			w = call(http.MethodPost, fmt.Sprintf("/apps/%d/deactivate-credential", agent.ID), "")
			assert.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
			assert.False(t, keyOn(agent))
			assert.Equal(t, http.StatusForbidden, on(agent).Code)

			plain := mk(models.AppKindApp)
			w = on(plain)
			assert.Equal(t, done[name], w.Code, w.Body.String())
			assert.True(t, keyOn(plain))

			// What cannot be read is not approved.
			const cb = "test:unreadable"
			require.NoError(t, f.db.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
				if strings.Contains(tx.Statement.SQL.String(), "app_token_bindings") {
					_ = tx.AddError(errors.New("unreadable"))
				}
			}))
			w = on(agent)
			require.NoError(t, f.db.Callback().Query().Remove(cb))
			assert.Equal(t, http.StatusInternalServerError, w.Code)
			assert.NotContains(t, w.Body.String(), "unreadable")
			assert.False(t, keyOn(agent))

			// Suspended, it does not await approval. Resumed once the caller's
			// permission is known, it does.
			suspended := mk(models.AppKindAgent)
			_, err := f.api.service.SetOwnAgentStatus(suspended.ID, models.AgentStatusSuspended, owner.ID)
			require.NoError(t, err)
			assert.Equal(t, http.StatusConflict, on(suspended).Code)
			resumed := false
			require.NoError(t, f.db.Callback().Query().After("gorm:after_query").Register(cb, func(tx *gorm.DB) {
				if _, ok := tx.Statement.Dest.(*[]models.App); !ok || resumed {
					return
				}
				resumed = true
				_, err := f.api.service.SetOwnAgentStatus(suspended.ID, models.AgentStatusActive, owner.ID)
				assert.NoError(t, err)
			}))
			w = on(suspended)
			require.NoError(t, f.db.Callback().Query().Remove(cb))
			assert.True(t, resumed)
			assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
			assert.False(t, keyOn(suspended))

			// The permission counts for the Workspace it was checked in: not for
			// an agent that is moved, or first found, once that is done.
			between := func(app *models.App, column string, value any) *httptest.ResponseRecorder {
				t.Helper()
				changed := false
				require.NoError(t, f.db.Callback().Query().After("gorm:after_query").Register(cb, func(tx *gorm.DB) {
					if _, ok := tx.Statement.Dest.(*[]models.App); !ok || changed {
						return
					}
					changed = true
					assert.NoError(t, f.db.Unscoped().Model(&models.App{}).Where("id = ?", app.ID).UpdateColumn(column, value).Error)
				}))
				w := on(app)
				require.NoError(t, f.db.Callback().Query().Remove(cb))
				assert.True(t, changed)
				return w
			}
			for _, kind := range []string{models.AppKindAgent, models.AppKindApp} {
				grants = authz.Grants{Workspaces: map[uint]authz.Set{
					f.w1: authz.NewSet(write...),
					f.w2: authz.NewSet(append([]authz.Permission{authz.Publish("apps")}, write...)...),
				}}
				moved := mk(kind)
				require.NoError(t, f.db.Model(moved).UpdateColumn("workspace_id", f.w2).Error)
				wMoved := between(moved, "workspace_id", f.w1)
				grants = writer
				found := mk(kind)
				require.NoError(t, f.db.Delete(&models.App{}, found.ID).Error)
				wFound := between(found, "deleted_at", nil)
				if kind == models.AppKindApp {
					assert.Equal(t, done[name], wMoved.Code, wMoved.Body.String())
					assert.Equal(t, done[name], wFound.Code, wFound.Body.String())
					continue
				}
				assert.Equal(t, http.StatusForbidden, wMoved.Code, wMoved.Body.String())
				assert.False(t, keyOn(moved))
				assert.Equal(t, http.StatusForbidden, wFound.Code, wFound.Body.String())
				assert.False(t, keyOn(found))
			}
			grants = writer

			// A key that is on already is not switched on, so nothing is approved.
			serving := mk(models.AppKindAgent)
			require.NoError(t, serving.ActivateCredential(f.db))
			require.NoError(t, models.CreateAppBinding(f.db, &models.AppTokenBinding{AppID: serving.ID, Kind: models.AppBindingSPIFFE,
				ClientID: fmt.Sprintf("spiffe://example.org/%d", serving.ID), ApprovalStatus: models.TokenBindingPending}))
			w = on(serving)
			assert.Equal(t, done[name], w.Code, w.Body.String())
		})
	}
}

// Whether an agent awaits approval cannot be read: a change that is stored is
// answered as done, a read is not answered.
func TestAwaitingApprovalUnreadable(t *testing.T) {
	f := newWorkspaceFixture(t)
	owner := &models.User{Email: "owner@example.com", Name: "Owner"}
	require.NoError(t, f.db.Create(owner).Error)
	app := &models.App{Name: "agent", Kind: models.AppKindAgent, UserID: owner.ID, WorkspaceID: f.w1}
	require.NoError(t, app.Create(f.db))
	const cb = "test:unreadable"
	require.NoError(t, f.db.Callback().Query().After("gorm:query").Register(cb, func(tx *gorm.DB) {
		if _, ids := tx.Statement.Dest.(*[]uint); ids && strings.Contains(tx.Statement.SQL.String(), "approval_status") {
			_ = tx.AddError(errors.New("unreadable"))
		}
	}))
	call := func(h func(*gin.Context)) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", nil)
		c.Params = gin.Params{{Key: "id", Value: fmt.Sprint(app.ID)}}
		h(c)
		return w
	}
	w := call(func(c *gin.Context) { f.api.setAppActive(c, false) })
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	stored, err := f.api.service.GetAppByID(app.ID)
	require.NoError(t, err)
	assert.False(t, stored.IsActive)
	assert.Equal(t, http.StatusInternalServerError, call(f.api.getApp).Code)
}
