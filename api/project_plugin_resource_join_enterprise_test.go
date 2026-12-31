//go:build enterprise
// +build enterprise

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A person accepts an invite to a project that holds a plugin resource, and an
// agent is added to it (midsommar-clean-ldfr7). A join that fails part-way
// leaves no App or credential behind, and the invite can be accepted again.
func TestJoinProjectWithPluginResource(t *testing.T) {
	f := newProjectRolesFixture(t)
	withMailSink(t, f.api.service)
	db := f.api.service.DB
	base := "/api/v1/projects/" + f.own

	plugin := &models.Plugin{Name: "Servers", Command: "/usr/bin/servers", HookType: models.HookTypeResourceProvider, IsActive: true}
	require.NoError(t, db.Create(plugin).Error)
	require.NoError(t, db.Create(&models.PluginResourceType{PluginID: plugin.ID, Slug: "mcp_servers", Name: "MCP Servers",
		AccessGrantedViaApp: true, IsActive: true}).Error)
	w := f.do("PUT", base+"/assets", map[string]interface{}{"data": []projects.Asset{
		{Type: models.ProjectAssetPluginResource, ID: fmt.Sprintf("%d:mcp_servers:one", plugin.ID)}}}, f.owner)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	u := models.NewUser()
	u.Email, u.Name, u.Password, u.EmailVerified = "plugin-joiner@tyk.io", "Joiner", "hash", true
	require.NoError(t, u.Create(db))
	inv, err := f.api.service.ProjectsService().Invite(context.Background(), f.owner, uintFromString(t, f.own), projects.InviteInput{UserID: &u.ID})
	require.NoError(t, err)
	accept := "/common/project-invites/" + idStr(inv.ID) + "/accept"
	count := func(model any) (n int64) {
		require.NoError(t, db.Model(model).Count(&n).Error)
		return n
	}
	holders := func() int64 { return count(&models.AppPluginResource{}) }

	apps, keys, members, held := count(&models.App{}), count(&models.Credential{}), count(&models.ProjectMember{}), holders()
	const cb = "test:fail_plugin_resource"
	require.NoError(t, db.Callback().Create().Before("gorm:create").Register(cb, func(tx *gorm.DB) {
		if tx.Statement.Table == "app_plugin_resources" {
			_ = tx.AddError(errors.New("injected write failure"))
		}
	}))
	w = f.do("POST", accept, nil, u)
	require.NoError(t, db.Callback().Create().Remove(cb))
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Equal(t, apps, count(&models.App{}), "no App")
	assert.Equal(t, keys, count(&models.Credential{}), "no credential")
	assert.Equal(t, members, count(&models.ProjectMember{}), "no membership")

	w = f.do("POST", accept, nil, u)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, held+1, holders())

	w = f.do("POST", base+"/members/agents", map[string]interface{}{"data": map[string]interface{}{"name": "bot"}}, f.coordinator)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	assert.Equal(t, held+2, holders())
}
