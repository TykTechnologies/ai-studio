package api

import (
	"context"
	"net/http"
	"testing"

	apitest "github.com/TykTechnologies/midsommar/v2/api/testing"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/authz"
	"github.com/TykTechnologies/midsommar/v2/services/rbac"
	"github.com/TykTechnologies/midsommar/v2/services/tykmcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// workspaceAdmins gives users grants by id, and the others what they had.
type workspaceAdmins struct {
	rbac.Service
	grants map[uint]authz.Grants
}

func (w workspaceAdmins) ResolveGrants(ctx context.Context, user *models.User) (authz.Grants, error) {
	if g, ok := w.grants[user.ID]; ok {
		return g, nil
	}
	return w.Service.ResolveGrants(ctx, user)
}

// oldAggregators is a service from before AggregatorPreparer.
type oldAggregators struct {
	tykmcp.Service
	saved int
}

func (o *oldAggregators) SetAppAggregator(context.Context, tykmcp.Actor, uint, uint, bool) (*tykmcp.AppAggregatorView, error) {
	o.saved++
	return &tykmcp.AppAggregatorView{}, nil
}

type preparer struct {
	oldAggregators
	asked      []uint // Workspaces to ask for
	allowed    []uint
	savedBy    tykmcp.Actor
	prepared   []uint
	preparedBy tykmcp.Actor
}

func (p *preparer) SetAppAggregatorAs(_ context.Context, actor tykmcp.Actor, _, _ uint, _ bool, mayChange func(uint) bool) (*tykmcp.AppAggregatorView, error) {
	p.allowed, p.savedBy = []uint{}, actor
	for _, ws := range p.asked {
		if mayChange(ws) {
			p.allowed = append(p.allowed, ws)
		}
	}
	return &tykmcp.AppAggregatorView{}, nil
}

func (p *preparer) AggregatorPreparation(context.Context, uint) (bool, string, error) {
	return true, "", nil
}

func (p *preparer) PrepareForAggregators(_ context.Context, actor tykmcp.Actor, id uint) (*models.MCPServerResponse, error) {
	if id == 9999 {
		return nil, tykmcp.ErrNotFound
	}
	p.prepared, p.preparedBy = append(p.prepared, id), actor
	return &models.MCPServerResponse{ID: id}, nil
}

// The permission to push a server, in the server's own Workspace, decides who
// changes its proxy for aggregators: with a save in the portal, and with the
// server's own endpoint.
func TestAggregatorPreparation_PermissionPerWorkspace(t *testing.T) {
	api, admin, owner := setupAuthzAPI(t)
	db := api.service.DB
	def, err := api.service.DefaultWorkspaceID()
	require.NoError(t, err)
	w1, w2 := &models.Workspace{Name: "W1"}, &models.Workspace{Name: "W2"}
	require.NoError(t, db.Create(w1).Error)
	require.NoError(t, db.Create(w2).Error)
	user := func(email string) *models.User {
		u := models.NewUser()
		u.Email, u.Name, u.Password, u.EmailVerified = email, email, "hash", true
		require.NoError(t, u.Create(db))
		return u
	}
	wsAdmin, writer := user("ws-admin@tyk.io"), user("writer@tyk.io")
	read, execute := authz.Read("mcp-servers"), authz.Execute("mcp-servers")
	api.service.RBAC = workspaceAdmins{Service: api.service.Authz(), grants: map[uint]authz.Grants{
		wsAdmin.ID: {Global: authz.NewSet(read), Workspaces: map[uint]authz.Set{w1.ID: authz.NewSet(read, execute)}},
		writer.ID:  authz.GlobalGrants(authz.NewSet(read, authz.Write("mcp-servers"))),
	}}
	connection := &models.TykConnection{Name: "Prod"}
	require.NoError(t, db.Create(connection).Error)
	servers := map[uint]*models.MCPServer{}
	for _, ws := range []uint{w1.ID, w2.ID, def} {
		srv := &models.MCPServer{Name: "S" + uintStr(ws), Slug: "s" + uintStr(ws), TykAPIID: "api-" + uintStr(ws), ConnectionID: &connection.ID, WorkspaceID: ws}
		require.NoError(t, db.Create(srv).Error)
		servers[ws] = srv
	}
	all := []uint{w1.ID, w2.ID, def, 0} // 0 is the Default, as stored by older versions
	svc := &preparer{oldAggregators: oldAggregators{Service: tykmcp.NewCommunityService()}, asked: all}
	api.service.TykMCP = svc

	for _, tc := range []struct {
		name    string
		user    *models.User
		allowed []uint
	}{
		{"owner", owner, []uint{}},
		{"workspace administrator", wsAdmin, []uint{w1.ID}},
		{"someone who may edit servers but not push them", writer, []uint{}},
		{"administrator", admin, all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := &models.App{Name: "App of " + tc.user.Name, UserID: tc.user.ID}
			require.NoError(t, app.Create(db))
			w := apitest.PerformAuthRequest(api.router, "PUT", "/common/apps/"+uintStr(app.ID)+"/mcp/aggregators/1", map[string]bool{"enabled": true}, tc.user.APIKey)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, tc.allowed, svc.allowed)
			assert.Equal(t, tc.user.Email, svc.savedBy.Email)

			for ws, srv := range servers {
				svc.prepared = nil
				w = apitest.PerformAuthRequest(api.router, "POST", "/api/v1/mcp-servers/"+uintStr(srv.ID)+"/prepare-aggregator", nil, tc.user.APIKey)
				if assert.ObjectsAreEqual(tc.allowed, all) || (len(tc.allowed) == 1 && tc.allowed[0] == ws) {
					assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
					assert.Equal(t, []uint{srv.ID}, svc.prepared)
					assert.Equal(t, tc.user.Email, svc.preparedBy.Email)
				} else {
					assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
					assert.Empty(t, svc.prepared)
				}
			}
		})
	}
	assert.Zero(t, svc.saved)

	path := "/api/v1/mcp-servers/" + uintStr(servers[w2.ID].ID) + "/prepare-aggregator"
	w := apitest.PerformAuthRequest(api.router, "GET", path, nil, wsAdmin.APIKey)
	assert.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"needed":true}`, w.Body.String())
	assert.Equal(t, http.StatusForbidden, apitest.PerformAuthRequest(api.router, "GET", path, nil, owner.APIKey).Code)
	assert.Equal(t, http.StatusNotFound, apitest.PerformAuthRequest(api.router, "POST", "/api/v1/mcp-servers/9999/prepare-aggregator", nil, admin.APIKey).Code)
}

// With a service that has no preparation, saving works as it did.
func TestAggregatorPreparation_NotImplemented(t *testing.T) {
	api, admin, owner := setupAuthzAPI(t)
	svc := &oldAggregators{Service: tykmcp.NewCommunityService()}
	api.service.TykMCP = svc
	app := &models.App{Name: "App", UserID: owner.ID}
	require.NoError(t, app.Create(api.service.DB))
	w := apitest.PerformAuthRequest(api.router, "PUT", "/common/apps/"+uintStr(app.ID)+"/mcp/aggregators/1", map[string]bool{"enabled": true}, owner.APIKey)
	assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, 1, svc.saved)
	srv := &models.MCPServer{Name: "S", Slug: "s"}
	require.NoError(t, api.service.DB.Create(srv).Error)
	for _, method := range []string{"GET", "POST"} {
		w = apitest.PerformAuthRequest(api.router, method, "/api/v1/mcp-servers/"+uintStr(srv.ID)+"/prepare-aggregator", nil, admin.APIKey)
		assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	}
}
