package services

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

// appHub answers questions about Apps with the App it is set to.
type appHub struct {
	calls atomic.Int32
	delay time.Duration
	mu    sync.Mutex
	resp  *pb.ProvisionTokenClientResponse
	err   error
}

func (a *appHub) set(resp *pb.ProvisionTokenClientResponse, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.resp, a.err = resp, err
}

func (a *appHub) ProvisionTokenClient(_ context.Context, req *pb.ProvisionTokenClientRequest) (*pb.ProvisionTokenClientResponse, error) {
	a.calls.Add(1)
	time.Sleep(a.delay)
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.AppId == 0 || req.AgentAppId != 0 || req.ClientId != "" {
		return nil, errors.New("not a question about an App")
	}
	return a.resp, a.err
}

func readyAppNamed(id uint, name string) *pb.ProvisionTokenClientResponse {
	return &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_READY, AppId: uint32(id),
		App: &pb.AppConfig{Id: uint32(id), Name: name, IsActive: true}}
}

func appRefreshFixture(t *testing.T, ttl time.Duration) (h *HybridGatewayService, hub *appHub, id uint, name func() string) {
	t.Helper()
	h = newStaleGraceService(t, 0)
	require.NoError(t, database.EnsureConfigGenerationCallbacks(h.db)) // as Connect does
	h.cacheConfig.TokenCacheTTL = ttl
	sqlDB, err := h.db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1) // each connection has its own in-memory database
	app := database.App{Name: "old", IsActive: true}
	require.NoError(t, h.db.Create(&app).Error)
	hub = &appHub{}
	hub.set(readyAppNamed(app.ID, "new"), nil)
	h.SetEdgeClient(hub)
	return h, hub, app.ID, func() string {
		t.Helper()
		got, err := h.GetAppByID(app.ID)
		require.NoError(t, err)
		return got.(*database.App).Name
	}
}

func TestGetAppByID_RefreshesTheApp(t *testing.T) {
	const ttl = time.Second
	h, hub, id, name := appRefreshFixture(t, ttl)
	assert.Equal(t, "new", name(), "asked at the first use")
	hub.set(readyAppNamed(id, "newer"), nil)
	assert.Equal(t, "new", name(), "not asked again within the TTL")
	require.EqualValues(t, 1, hub.calls.Load())

	// An App in use is refreshed ahead of the TTL, once, without a wait.
	hub.delay = 400 * time.Millisecond
	time.Sleep(time.Duration(float64(ttl)*refreshAheadFraction) + 20*time.Millisecond)
	for range 5 {
		start := time.Now()
		name()
		assert.Less(t, time.Since(start), hub.delay)
	}
	require.Eventually(t, func() bool { return name() == "newer" }, time.Second, 5*time.Millisecond)
	assert.EqualValues(t, 2, hub.calls.Load())

	// An idle one is refreshed before it is served; the requests share it.
	hub.set(readyAppNamed(id, "newest"), nil)
	h.appRefresh.mu.Lock()
	h.appRefresh.asked[id].at = time.Now().Add(-2 * ttl)
	h.appRefresh.mu.Unlock()
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() { assert.Equal(t, "newest", name()) })
	}
	wg.Wait()
	assert.EqualValues(t, 3, hub.calls.Load())
}

// An App that has not changed is asked about but not written, and drops no
// cache; with the token cache off it is asked about no more often.
func TestGetAppByID_AnUnchangedAppCostsNoWrite(t *testing.T) {
	h, hub, id, name := appRefreshFixture(t, time.Minute)
	h.cacheConfig.TokenCacheEnabled = false
	name()
	name()
	require.EqualValues(t, 1, hub.calls.Load())
	before := database.ConfigGeneration()
	h.appRefresh.asked = nil
	name()
	require.EqualValues(t, 2, hub.calls.Load())
	assert.Equal(t, before, database.ConfigGeneration())

	resetAgents(t)
	agent := readyAppNamed(id, "agent")
	agent.App.Kind, agent.App.Agent = models.AppKindAgent, agentCfg(uint32(id), models.AgentStatusActive, "")
	hub.set(agent, nil)
	for range 2 {
		before = database.ConfigGeneration()
		h.appRefresh.asked = nil
		name()
	}
	assert.Equal(t, before, database.ConfigGeneration(), "an agent's")

	hub.set(readyAppNamed(id, "changed"), nil)
	h.appRefresh.asked = nil
	assert.Equal(t, "changed", name())
	assert.NotEqual(t, before, database.ConfigGeneration())
}

// The grants of every kind follow the App.
func TestGetAppByID_StoresEveryGrant(t *testing.T) {
	h, hub, id, name := appRefreshFixture(t, time.Minute)
	for _, granted := range []bool{true, false} {
		resp, want := readyAppNamed(id, "app"), int64(0)
		if granted {
			ids := []uint32{7}
			resp.App.LlmIds, resp.App.ToolIds, resp.App.DatasourceIds, resp.App.ModelRouterIds, resp.App.SemanticRouterIds = ids, ids, ids, ids, ids
			want = 1
		}
		hub.set(resp, nil)
		h.appRefresh.asked = nil
		name()
		for _, table := range []string{"app_llms", "app_tools", "app_datasources", "app_model_routers", "app_semantic_routers"} {
			var n int64
			require.NoError(t, h.db.Table(table).Where("app_id = ?", id).Count(&n).Error)
			assert.Equal(t, want, n, table)
		}
	}
}

// So do its plugin resources and tracing settings, a removal included. An
// older control plane does not send them, which changes nothing.
func TestApp_SettingsFollowTheApp(t *testing.T) {
	for source, store := range map[string]func(h *HybridGatewayService, app *pb.AppConfig) error{
		"refresh and credential sync": func(h *HybridGatewayService, app *pb.AppConfig) error { return storeApps(h.db, []*pb.AppConfig{app}) },
		"key validation":              func(h *HybridGatewayService, app *pb.AppConfig) error { return storePulledApp(h.db, app) },
	} {
		t.Run(source, func(t *testing.T) {
			h, _, held, _ := appRefreshFixture(t, time.Minute)
			for _, id := range []uint{held, held + 1} {
				stored := func() database.App {
					t.Helper()
					var app database.App
					require.NoError(t, h.db.First(&app, id).Error)
					return app
				}
				app := readyAppNamed(id, "app").App
				app.SettingsComplete, app.Tracing = true, `{"enabled":false}`
				app.PluginResources = []*pb.PluginResourceAssociation{{PluginId: 3, ResourceTypeSlug: "mcp", InstanceIds: []string{"srv-1"}}}
				require.NoError(t, store(h, app))
				assert.JSONEq(t, `{"enabled":false}`, string(stored().Tracing))
				assert.Contains(t, string(stored().PluginResourcesJSON), "srv-1")

				require.NoError(t, store(h, readyAppNamed(id, "older control plane").App))
				assert.Equal(t, "older control plane", stored().Name)
				assert.NotEmpty(t, stored().Tracing)
				assert.Contains(t, string(stored().PluginResourcesJSON), "srv-1")

				none := readyAppNamed(id, "app").App
				none.SettingsComplete = true
				require.NoError(t, store(h, none))
				assert.Empty(t, stored().Tracing)
				assert.Empty(t, stored().PluginResourcesJSON)
			}
		})
	}
}

// One credential sync may bring Apps with their settings and Apps without
// them (replicas of two versions in a rolling upgrade): each keeps or gets its
// own.
func TestStoreApps_WithAndWithoutSettings(t *testing.T) {
	forEachEdgeDB(t, func(t *testing.T, db *gorm.DB) {
		const with, without, cleared, fresh = 7101, 7102, 7103, 7104
		app := func(id uint32, name string, complete bool, tracing string, instance string) *pb.AppConfig {
			a := &pb.AppConfig{Id: id, Name: name, IsActive: true, SettingsComplete: complete, Tracing: tracing, LlmIds: []uint32{id}}
			if instance != "" {
				a.PluginResources = []*pb.PluginResourceAssociation{{PluginId: 3, ResourceTypeSlug: "mcp", InstanceIds: []string{instance}}}
			}
			return a
		}
		store := func(apps ...*pb.AppConfig) {
			t.Helper()
			require.NoError(t, db.Transaction(func(tx *gorm.DB) error { return storeApps(tx, apps) }))
		}
		check := func(id uint32, name, tracing, instance string) {
			t.Helper()
			var got database.App
			require.NoError(t, db.First(&got, id).Error)
			assert.Equal(t, name, got.Name)
			if tracing == "" {
				assert.Empty(t, got.Tracing, "App %d", id)
			} else {
				assert.JSONEq(t, tracing, string(got.Tracing), "App %d", id)
			}
			if instance == "" {
				assert.Empty(t, got.PluginResourcesJSON, "App %d", id)
			} else {
				assert.Contains(t, string(got.PluginResourcesJSON), instance, "App %d", id)
			}
			var grants int64
			require.NoError(t, db.Model(&database.AppLLM{}).Where("app_id = ?", id).Count(&grants).Error)
			assert.EqualValues(t, 1, grants, "App %d", id)
		}
		const off, on = `{"enabled":false}`, `{"enabled":true}`
		store(app(with, "a", true, off, "srv-1"), app(without, "a", true, off, "srv-1"), app(cleared, "a", true, off, "srv-1"))
		store(app(with, "b", true, on, "srv-2"), app(without, "b", false, "", ""), app(cleared, "b", true, "", ""), app(fresh, "b", false, "", ""))
		check(with, "b", on, "srv-2")
		check(without, "b", off, "srv-1")
		check(cleared, "b", "", "")
		check(fresh, "b", "", "")
	})
}

// The validation of an App's key brings the App: it is not asked about again.
func TestGetAppByID_AKeysValidationCounts(t *testing.T) {
	h, hub, id, name := appRefreshFixture(t, time.Minute)
	require.NoError(t, h.storeAppFromPullOnMiss(readyAppNamed(id, "validated").App))
	assert.Equal(t, "validated", name())
	assert.Zero(t, hub.calls.Load())
}

func TestGetAppByID_BoundsTheQuestionsUnderWay(t *testing.T) {
	h, hub, _, name := appRefreshFixture(t, time.Minute)
	h.appRefresh.underWay.Store(appRefreshesMax)
	assert.Equal(t, "old", name(), "served as held")
	assert.Zero(t, hub.calls.Load())
	h.appRefresh.underWay.Store(0)
	assert.Equal(t, "new", name(), "asked at the next use")
}

// A control plane that is away, refuses or answers wrongly takes no App away,
// and one that is away is not asked on every request.
func TestGetAppByID_ServesTheHeldAppWithoutAnAnswer(t *testing.T) {
	h, hub, id, name := appRefreshFixture(t, time.Minute)
	hub.set(nil, errors.New("not connected"))
	assert.Equal(t, "old", name())
	assert.Equal(t, "old", name())
	assert.EqualValues(t, 1, hub.calls.Load(), "paused")

	hub.set(readyAppNamed(id+1, "another"), nil)
	h.appRefresh.paused = time.Time{}
	assert.Equal(t, "old", name())

	hub.set(&pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, Reason: "the request names no issuer or client"}, nil)
	h.appRefresh.paused = time.Time{}
	assert.Equal(t, "old", name(), "an older control plane")
	assert.Equal(t, "old", name())
	assert.EqualValues(t, 3, hub.calls.Load(), "asked once per TTL")

	hub.set(readyAppNamed(id, "new"), nil)
	h.appRefresh.asked = nil
	assert.Equal(t, "new", name(), "the control plane answers again")
}

// Also one this gateway does not hold: an insert must not switch it on.
func TestGetAppByID_StoresAnInactiveApp(t *testing.T) {
	h, hub, held, _ := appRefreshFixture(t, time.Minute)
	for _, id := range []uint{held, held + 1} {
		off := readyAppNamed(id, "off")
		off.App.IsActive = false
		hub.set(off, nil)
		got, err := h.GetAppByID(id)
		require.NoError(t, err)
		assert.False(t, got.(*database.App).IsActive, "App %d", id)
	}
}

// The agent registry refuses a suspended agent, not its App, which would stay
// off until the next refresh after the agent is resumed.
func TestGetAppByID_LeavesASuspendedAgentToTheRegistry(t *testing.T) {
	for registry, served := range map[string]bool{models.AgentStatusSuspended: true, models.AgentStatusActive: false} {
		t.Run("the registry says "+registry, func(t *testing.T) {
			resetAgents(t)
			h, hub, id, _ := appRefreshFixture(t, time.Minute)
			installAgentLists(agentsList(agentCfg(uint32(id), registry, "")))
			suspended := readyAppNamed(id, "agent")
			suspended.App.IsActive, suspended.App.Kind = false, models.AppKindAgent
			suspended.App.Agent = agentCfg(uint32(id), models.AgentStatusSuspended, "")
			hub.set(suspended, nil)
			got, err := h.GetAppByID(id)
			require.NoError(t, err)
			assert.Equal(t, served, got.(*database.App).IsActive)
			assert.Equal(t, served, suspendedAgentApp(id) != nil, "one of the two refuses it")
		})
	}
}

// An App deleted in Studio, or moved to another namespace, is served no more;
// one a plugin of this gateway stored is not the control plane's to take away.
func TestGetAppByID_DropsAnAppThatIsGone(t *testing.T) {
	h, hub, id, _ := appRefreshFixture(t, time.Minute)
	gone := &pb.ProvisionTokenClientResponse{Status: pb.ProvisionTokenClientResponse_REFUSED, AppId: uint32(id)}
	get := func() error {
		h.appRefresh.asked = nil
		_, err := h.GetAppByID(id)
		return err
	}
	hub.set(gone, nil)
	assert.NoError(t, get(), "a plugin's App")

	ready := readyAppNamed(id, "new")
	ready.App.Kind = models.AppKindApp
	hub.set(ready, nil)
	require.NoError(t, get())
	hub.set(gone, nil)
	assert.Error(t, get())
	hub.set(ready, nil)
	assert.NoError(t, get(), "it is back")
}
