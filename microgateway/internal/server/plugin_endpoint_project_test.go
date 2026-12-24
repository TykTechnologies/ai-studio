package server

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/v2/proxy"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// The router New builds refuses, on a custom endpoint, a member App of an
// archived project with 403 project_archived, through the real gateway
// adapter (its App read and its edge projects service), not a stand-in
// (znqr.15 .242). An ordinary App pinned to that project is served.
func TestNew_PluginEndpointRefusesArchivedProjectMemberApp(t *testing.T) {
	dbCfg := database.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "edge.db"), LogLevel: "silent"}
	db, err := database.Connect(dbCfg)
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	const (
		archivedMember = 7501
		pinned         = 7502
	)
	for _, a := range []database.App{
		{Model: gorm.Model{ID: archivedMember}, Name: "member", IsActive: true, ProjectID: 51, ProjectCode: "OLD", ProjectArchived: true, ManagedByProject: true},
		{Model: gorm.Model{ID: pinned}, Name: "pinned", IsActive: true, ProjectID: 51, ProjectCode: "OLD", ProjectArchived: true},
	} {
		require.NoError(t, db.Create(&a).Error)
	}

	cfg := &config.Config{Security: config.SecurityConfig{EncryptionKey: "test-encryption-key-32-chars-lng"}}
	sc, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)
	t.Cleanup(sc.Cleanup)
	s, err := New(cfg, sc, "test", "test", "test")
	require.NoError(t, err)

	// Only the plugin and the credential are stand-ins; the project check
	// is New's.
	serve := func(appID uint) (*httptest.ResponseRecorder, *endpointPlugins) {
		plugins := &endpointPlugins{}
		s.routerConfig.PluginManager = plugins
		s.routerConfig.PluginAuth = func(*http.Request, proxy.AuthTarget, string, string) (proxy.AuthResult, error) {
			return proxy.AuthResult{Outcome: proxy.AuthAccepted, AppID: appID}, nil
		}
		s.SetReloadCoordinator(nil) // rebuilds the router from New's configuration
		req := httptest.NewRequest(http.MethodGet, "/plugins/tok-ep/things", nil)
		req.Header.Set("Authorization", "Bearer plugin-credential")
		rr := httptest.NewRecorder()
		s.server.Handler.ServeHTTP(rr, req)
		return rr, plugins
	}

	rr, plugins := serve(archivedMember)
	assert.Equal(t, http.StatusForbidden, rr.Code, rr.Body.String())
	assert.JSONEq(t, `{"error":"project_archived"}`, rr.Body.String())
	assert.Zero(t, plugins.served, "the plugin is not called")

	rr, plugins = serve(pinned)
	assert.Equal(t, http.StatusOK, rr.Code, rr.Body.String())
	assert.Equal(t, 1, plugins.served)
}
