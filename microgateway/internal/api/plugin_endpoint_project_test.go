package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentregistry"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// edgeAppProjects is the gateway adapter's part custom endpoints use: the
// App with its project fields and the edge's projects service.
type edgeAppProjects struct {
	db      *gorm.DB
	ps      projects.Service
	readErr error
}

func (e *edgeAppProjects) GetAppProject(_ context.Context, id uint) (*models.App, error) {
	if e.readErr != nil {
		return nil, e.readErr
	}
	var a database.App
	if err := e.db.First(&a, id).Error; err != nil {
		return nil, err
	}
	app := &models.App{ID: a.ID, ManagedByProject: a.ManagedByProject}
	if a.ProjectID != 0 {
		pid := a.ProjectID
		app.ProjectID = &pid
	}
	return app, nil
}

func (e *edgeAppProjects) ProjectsService() projects.Service { return e.ps }

// A custom endpoint applies the project rules of the other gateway routes
// (znqr.15 .239): a member App of an archived project is refused with 403
// project_archived however it authenticated (App key, token auth, auth
// plugin), should its key still be on at the edge. An ordinary App pinned to
// that project, and a member App of a live project, are served. If the App
// cannot be read for the check, the request fails closed (503).
func TestPluginEndpoint_ArchivedProjectMemberAppRefused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_project_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	const (
		archivedMember = 7401
		pinned         = 7402
		liveMember     = 7403
	)
	for _, a := range []database.App{
		{Model: gorm.Model{ID: archivedMember}, Name: "member", IsActive: true, ProjectID: 41, ProjectCode: "OLD", ProjectArchived: true, ManagedByProject: true},
		{Model: gorm.Model{ID: pinned}, Name: "pinned", IsActive: true, ProjectID: 41, ProjectCode: "OLD", ProjectArchived: true},
		{Model: gorm.Model{ID: liveMember}, Name: "live", IsActive: true, ProjectID: 42, ProjectCode: "NEW", ManagedByProject: true},
	} {
		require.NoError(t, db.Create(&a).Error)
		endpointAppCache.set(a.ID, &pb.App{Id: uint32(a.ID), Name: a.Name, IsActive: true})
	}
	src := &edgeAppProjects{db: db, ps: services.NewEdgeProjects(db, nil)}
	reg := agentregistry.New(nil)

	type path struct {
		cfg  func(appID uint) *RouterConfig
		auth string
	}
	paths := map[string]path{
		"App key": {func(appID uint) *RouterConfig {
			return &RouterConfig{Services: &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: appID}}}
		}, "Bearer app-key"},
		"token auth": {func(appID uint) *RouterConfig {
			return &RouterConfig{TokenAuth: func(*http.Request, proxy.AuthTarget, string) proxy.TokenAuthResult {
				return proxy.TokenAuthResult{Outcome: proxy.TokenAuthAccepted, AppID: appID, IssuerSlug: "idp"}
			}}
		}, "Bearer token"},
		"auth plugin": {func(appID uint) *RouterConfig {
			return &RouterConfig{PluginAuth: func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
				return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: appID}, nil
			}}
		}, "Bearer plugin-credential"},
	}
	serve := func(p path, appID uint, src AppProjectSource) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 35, PluginName: "proj-ep", RequireAuth: true}}
		cfg := p.cfg(appID)
		cfg.PluginManager = pm
		cfg.Agents = func() *agentregistry.Registry { return reg }
		cfg.AppProjects = src
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(cfg))
		req := httptest.NewRequest(http.MethodGet, "/plugins/proj-ep/things", nil)
		req.Header.Set("Authorization", p.auth)
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}

	for name, p := range paths {
		t.Run(name, func(t *testing.T) {
			rr, pm := serve(p, archivedMember, src)
			assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
			assert.JSONEq(t, `{"error":"project_archived"}`, rr.Body.String())
			assert.Nil(t, pm.got, "the plugin is not called")

			for _, ok := range []uint{pinned, liveMember} {
				rr, pm = serve(p, ok, src)
				assert.Equal(t, http.StatusOK, rr.Code, "App %d: %s", ok, rr.Body.String())
				assert.NotNil(t, pm.got)
			}

			rr, pm = serve(p, archivedMember, &edgeAppProjects{db: db, ps: src.ps, readErr: errors.New("database is locked")})
			assert.Equal(t, http.StatusServiceUnavailable, rr.Code, rr.Body.String())
			assert.NotEmpty(t, rr.Header().Get("Retry-After"), "as on the LLM routes")
			assert.Equal(t, "credential_check_unavailable", refusalText(rr.Body.Bytes()))
			assert.Nil(t, pm.got, "fails closed")
		})
	}
}

// A revoked agent App is refused on custom endpoints too (znqr.15 .239;
// suspended is TestPluginEndpoint_SuspendedAgentAppRefusedWithoutItsRow).
func TestPluginEndpoint_RevokedAgentAppRefused(t *testing.T) {
	gin.SetMode(gin.TestMode)
	reg := agentregistry.New([]*pb.AgentAppConfig{{AppId: 7311, Status: models.AgentStatusRevoked}})
	pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 33, PluginName: "my-ep", RequireAuth: true}}
	router := gin.New()
	router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
		PluginManager: pm,
		Services:      &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: 7311}},
		Agents:        func() *agentregistry.Registry { return reg },
	}))
	req := httptest.NewRequest(http.MethodGet, "/plugins/my-ep/things", nil)
	req.Header.Set("Authorization", "Bearer app-key")
	rr := httptest.NewRecorder()
	router.ServeHTTP(rr, req)
	assert.Equal(t, http.StatusForbidden, rr.Code)
	assert.Contains(t, rr.Body.String(), authidentity.ErrAgentSuspended)
	assert.Nil(t, pm.got)
}

// A custom endpoint applies X-Tyk-Project as the other gateway routes do
// (znqr.15 Visor round 11, C-A1): it may name only the App's own project,
// an App charged to no project cannot name one, and the plugin and the
// response get the code the gateway resolved, never the client's own.
func TestPluginEndpoint_ProjectHeader(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(fmt.Sprintf("file:plugin_project_hdr_%d?mode=memory&cache=shared", time.Now().UnixNano())), &gorm.Config{})
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	const (
		pinned    = 7501
		unpinned  = 7502
		otherCode = "OTHER"
	)
	for _, a := range []database.App{
		{Model: gorm.Model{ID: pinned}, Name: "pinned", IsActive: true, ProjectID: 51, ProjectCode: "NEW"},
		{Model: gorm.Model{ID: unpinned}, Name: "unpinned", IsActive: true},
	} {
		require.NoError(t, db.Create(&a).Error)
		endpointAppCache.set(a.ID, &pb.App{Id: uint32(a.ID), Name: a.Name, IsActive: true})
	}
	src := &edgeAppProjects{db: db, ps: services.NewEdgeProjects(db, nil)}
	reg := agentregistry.New(nil)
	serve := func(appID uint, requireAuth bool, hdr map[string]string) (*httptest.ResponseRecorder, *endpointPluginManager) {
		pm := &endpointPluginManager{route: &EndpointRouteInfo{PluginID: 36, PluginName: "hdr-ep", RequireAuth: requireAuth}}
		router := gin.New()
		router.Any("/plugins/*path", handlePluginEndpoint(&RouterConfig{
			PluginManager: pm,
			Services:      &services.ServiceContainer{GatewayService: &endpointKeyGateway{appID: appID}},
			Agents:        func() *agentregistry.Registry { return reg },
			AppProjects:   src,
		}))
		req := httptest.NewRequest(http.MethodGet, "/plugins/hdr-ep/things", nil)
		req.Header.Set("Authorization", "Bearer app-key")
		for k, v := range hdr {
			req.Header[k] = []string{v} // as sent, however it is spelled
		}
		rr := httptest.NewRecorder()
		router.ServeHTTP(rr, req)
		return rr, pm
	}
	projectHeaders := func(h map[string]string) map[string]string {
		got := map[string]string{}
		for k, v := range h {
			if strings.EqualFold(k, projects.HeaderProject) {
				got[k] = v
			}
		}
		return got
	}

	t.Run("another project's code is refused", func(t *testing.T) {
		rr, pm := serve(pinned, true, map[string]string{projects.HeaderProject: otherCode})
		assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"error":"project_mismatch"}`, rr.Body.String())
		assert.Nil(t, pm.got, "the plugin is not called")
	})

	t.Run("an App charged to no project cannot name one", func(t *testing.T) {
		rr, pm := serve(unpinned, true, map[string]string{projects.HeaderProject: "NEW"})
		assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
		assert.JSONEq(t, `{"error":"project_not_applicable"}`, rr.Body.String())
		assert.Nil(t, pm.got, "the plugin is not called")
	})

	t.Run("the plugin and the response get the resolved code", func(t *testing.T) {
		for name, hdr := range map[string]map[string]string{
			"named, spelled another way": {"x-tyk-project": " new "},
			"not named":                  {},
		} {
			rr, pm := serve(pinned, true, hdr)
			require.Equal(t, http.StatusOK, rr.Code, "%s: %s", name, rr.Body.String())
			require.NotNil(t, pm.got, name)
			assert.Equal(t, map[string]string{projects.HeaderProject: "NEW"}, projectHeaders(pm.got.Headers), name)
			assert.Equal(t, "NEW", rr.Header().Get(projects.HeaderProject), name)
		}
		rr, pm := serve(unpinned, true, nil)
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		assert.Empty(t, projectHeaders(pm.got.Headers), "an App charged to no project gets none")

		rr, pm = serve(0, false, map[string]string{"x-tyk-project": otherCode})
		require.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
		require.NotNil(t, pm.got)
		assert.Empty(t, projectHeaders(pm.got.Headers), "an endpoint without auth passes no client code on")
	})
}
