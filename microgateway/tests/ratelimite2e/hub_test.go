package ratelimite2e

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	edgegrpc "github.com/TykTechnologies/midsommar/microgateway/internal/grpc"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	studiogrpc "github.com/TykTechnologies/midsommar/v2/grpc"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/cluster"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/postgres"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

const hubAuthToken = "ratelimit-e2e-hub-token"

// forEachStudioDB runs body on a Studio database on SQLite and, when
// DATABASE_URL is set, on a fresh Postgres schema.
func forEachStudioDB(t *testing.T, body func(t *testing.T, db *gorm.DB)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")+"?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"),
			&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		t.Cleanup(func() { closeDB(db) })
		require.NoError(t, models.InitModels(db))
		body(t, db)
	})
	base := os.Getenv("DATABASE_URL")
	if base == "" {
		return
	}
	t.Run("postgres", func(t *testing.T) {
		admin, err := gorm.Open(postgres.Open(base), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		schema := fmt.Sprintf("ratelimit_e2e_%d", time.Now().UnixNano())
		require.NoError(t, admin.Exec(`CREATE SCHEMA "`+schema+`"`).Error)
		t.Cleanup(func() {
			admin.Exec(`DROP SCHEMA "` + schema + `" CASCADE`)
			if s, err := admin.DB(); err == nil {
				s.Close()
			}
		})
		u, err := url.Parse(base)
		require.NoError(t, err)
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		db, err := gorm.Open(postgres.Open(u.String()), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		require.NoError(t, err)
		t.Cleanup(func() { closeDB(db) })
		require.NoError(t, models.InitModels(db))
		body(t, db)
	})
}

// closeDB closes a Studio database handle after the test (the studio on it
// is stopped by then: cleanups run last-in first-out).
func closeDB(db *gorm.DB) {
	if s, err := db.DB(); err == nil {
		_ = s.Close()
	}
}

// studio is an AI Studio control plane: its gRPC control server, push
// coordinator and services on db.
type studio struct {
	db     *gorm.DB
	svc    *coresvc.Service
	addr   string
	server *studiogrpc.ControlServer
	pushes *pushes.Coordinator
	node   *cluster.Node
	once   sync.Once
}

func startStudio(t *testing.T, db *gorm.DB) *studio {
	t.Helper()
	t.Setenv("MICROGATEWAY_ENCRYPTION_KEY", encryptionKey)
	coresvc.SetEdgeCredentialHasher(encryptionKey)
	t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
	node, err := cluster.StartNode(db, "studio-1", "e2e")
	require.NoError(t, err)
	server, err := studiogrpc.NewControlServer(&studiogrpc.Config{AuthToken: hubAuthToken, MaxConcurrentStreams: 100, NodeID: "studio-1"}, db)
	require.NoError(t, err)
	c := pushes.New(db, "studio-1", server, pushes.Options{PollInterval: 50 * time.Millisecond, JanitorInterval: 100 * time.Millisecond, Deadline: time.Minute})
	server.SetPushDelivery(c)
	require.NoError(t, c.Start(context.Background()))
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	go func() { _ = server.Serve(lis) }()
	s := &studio{db: db, svc: coresvc.NewService(db), addr: lis.Addr().String(), server: server, pushes: c, node: node}
	t.Cleanup(s.stop)
	return s
}

func (s *studio) stop() {
	s.once.Do(func() {
		s.server.Stop()
		s.pushes.Stop()
		s.node.Stop(context.Background())
	})
}

// push pushes the current configuration to edgeID and waits until it
// landed.
func (s *studio) push(t *testing.T, edgeID string) {
	t.Helper()
	res, err := s.pushes.Push(context.Background(), pushes.Request{Scope: pushes.ScopeEdge, EdgeIDs: []string{edgeID}, InitiatedBy: "admin@example.com"})
	require.NoError(t, err)
	op := res.Operation.OperationID
	var st *pushes.OperationStatus
	ok := assert.Eventually(t, func() bool {
		st, err = s.pushes.Status(context.Background(), op)
		return err == nil && st.Operation.Status == "succeeded"
	}, 30*time.Second, 50*time.Millisecond)
	if !ok {
		t.Fatalf("push %s did not succeed: %+v", op, st)
	}
}

// hubLLM is the Studio side of the tests: an LLM in front of up and an App
// whose key may use it, as an administrator makes them.
func hubLLM(t *testing.T, s *studio, up *upstream, name, key string) (*models.LLM, *models.App) {
	t.Helper()
	llm := &models.LLM{Name: name, Vendor: models.OPENAI, Active: true, APIEndpoint: up.srv.URL + "/v1", APIKey: "upstream-key",
		DefaultModel: model, AllowInternalHost: true}
	require.NoError(t, s.db.Create(llm).Error)
	cred := &models.Credential{KeyID: name + "-key-id", Secret: key, Active: true}
	require.NoError(t, s.db.Create(cred).Error)
	app := &models.App{Name: name + " app", IsActive: true, CredentialID: cred.ID, UserID: 1, LLMs: []models.LLM{*llm}}
	require.NoError(t, s.db.Create(app).Error)
	return llm, app
}

// setRules replaces the LLM's rules through Studio's service, as the API
// does.
func (s *studio) setRules(t *testing.T, llmID uint, rules ...models.LLMRateLimitRule) []models.LLMRateLimitRule {
	t.Helper()
	cur, err := s.svc.GetLLMRateLimitRules(llmID)
	require.NoError(t, err)
	out, err := s.svc.ReplaceLLMRateLimitRules(llmID, cur.Version, rules, 1)
	require.NoError(t, err)
	return out.Rules
}

// seededControl answers the edge's key checks for one key, as a control
// plane that knows it would. An edge restarted with no control plane only
// serves keys its token cache holds; the cache is filled this way in
// production, by a check answered while a control plane could be asked.
type seededControl struct {
	key   string
	appID uint32
}

func (c seededControl) ValidateTokenOnDemand(token string) (*pb.TokenValidationResponse, error) {
	if token != c.key {
		return nil, errors.New("no control plane")
	}
	return &pb.TokenValidationResponse{Valid: true, AppId: c.appID, AppName: "seeded"}, nil
}

// hubEdge is an edge connected to a control plane, assembled as
// cmd/microgateway assembles one, serving traffic on a TCP port.
type hubEdge struct {
	t       *testing.T
	id      string
	baseURL string
	db      *gorm.DB
	client  *edgegrpc.SimpleEdgeClient
	srv     *server.Server
	sc      *services.ServiceContainer
	writer  *gorm.DB
	lkg     *services.LastKnownGood
	stopped bool
}

type hubEdgeOptions struct {
	// lastKnownGood starts from the stored snapshot when no control plane
	// answers (EDGE_START_FROM_LAST_KNOWN_GOOD).
	lastKnownGood bool
	// control, when set, answers key checks in place of the control plane.
	control interface{}
	// plugins: the edge runs the plugins the control plane sends.
	plugins bool
}

func startHubEdge(t *testing.T, id, dbPath, controlAddr string, o hubEdgeOptions) *hubEdge {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: encryptionKey, JWTSecret: "ratelimit-e2e-secret"},
		Analytics:     config.AnalyticsConfig{Enabled: true, BufferSize: 1, FlushInterval: 100 * time.Millisecond},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
		HubSpoke: config.HubSpokeConfig{
			Mode: "edge", EdgeID: id, ControlEndpoint: controlAddr, ClientToken: hubAuthToken, AllowInsecure: true,
			ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 300 * time.Millisecond, SyncTimeout: 5 * time.Second,
			StartFromLastKnownGood: o.lastKnownGood, LastKnownGoodMaxAge: 72 * time.Hour,
			TokenCacheEnabled: true, TokenCacheTTL: 5 * time.Minute, TokenCacheMaxSize: 100, TokenCacheCleanupInt: time.Minute,
		},
	}
	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{Type: "sqlite", DSN: dbPath, MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, mgwdb.Migrate(db))
	require.NoError(t, services.PersistAppliedSnapshots(db, encryptionKey))

	// Start-up, as cmd/microgateway does it.
	client := edgegrpc.NewSimpleEdgeClient(cfg, "e2e", "e2e", "e2e")
	client.RecordControlContactsIn(db)
	lkg, err := client.StartWithLastKnownGood(db)
	require.NoError(t, err)
	hub, err := services.NewHubSpokeServiceContainer(db, cfg)
	require.NoError(t, err)
	sc := hub.ServiceContainer
	if o.plugins {
		wirePluginLicensing(t, sc)
	}
	syncer := services.NewEdgeSyncService(db, "")
	var srv *server.Server
	var srvMu sync.Mutex
	client.SetOnConfigChange(func(snap *pb.ConfigurationSnapshot) {
		if err := syncer.SyncConfiguration(snap); err != nil {
			t.Logf("edge %s: sync failed: %v", id, err)
			return
		}
		srvMu.Lock()
		s := srv
		srvMu.Unlock()
		if s != nil {
			_ = s.Reload()
		}
	})
	client.SetAppliedConfigSource(syncer.ReportedConfig)
	if initial := client.GetCurrentConfiguration(); initial != nil {
		require.NoError(t, syncer.SyncConfiguration(initial))
	}
	hybrid, ok := hub.GatewayService.(*services.HybridGatewayService)
	require.True(t, ok)
	if o.control != nil {
		hybrid.SetEdgeClient(o.control)
	} else {
		hybrid.SetEdgeClient(client)
	}
	sc.ConfigSource = client.ConfigSource
	handler := services.NewEdgeReloadHandler(client, syncer, db, id, func(resp *pb.ConfigurationReloadResponse) {
		_ = client.SendReloadStatus(resp)
	}, nil)
	client.SetReloadHandler(handler)
	if lkg != nil {
		client.StartReconnecting()
	}
	writer, err := mgwdb.OpenWriter(mgwdb.DatabaseConfig{Type: "sqlite", DSN: dbPath, LogLevel: "silent"}, db)
	require.NoError(t, err)
	sc.SetWriteDB(writer)
	sc.StartAnalyticsWriter(&cfg.Analytics)

	s, err := server.New(cfg, sc, "e2e", "e2e", "e2e")
	require.NoError(t, err)
	handler.SetGatewayReloader(s.Reload)
	srvMu.Lock()
	srv = s
	srvMu.Unlock()
	go func() {
		if err := s.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("edge %s exited: %v", id, err)
		}
	}()
	e := &hubEdge{t: t, id: id, baseURL: fmt.Sprintf("http://127.0.0.1:%d", port), db: db, client: client, srv: s, sc: sc, writer: writer, lkg: lkg}
	t.Cleanup(e.stop)
	require.Eventually(t, func() bool { return healthy(e.baseURL) }, 15*time.Second, 50*time.Millisecond, "edge never became healthy")
	return e
}

func (e *hubEdge) stop() {
	if e.stopped {
		return
	}
	e.stopped = true
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = e.srv.Shutdown(ctx)
	e.sc.Cleanup() // the analytics writer: a restarted edge on this database starts its own
	_ = e.client.Stop()
	if e.writer != e.db {
		_ = mgwdb.Close(e.writer)
	}
	_ = mgwdb.Close(e.db)
}

func (e *hubEdge) post(key, path, body string) result {
	e.t.Helper()
	return postTo(e.t, e.baseURL, path, body, key)
}

func hubKey(n int) string { return fmt.Sprintf("%064x", 0xfeed0000+n) }

// AC6: a rule created in Studio reaches a connected edge with no plugin
// installed through a configuration push, and the edge enforces it; the
// edge restarted with no control plane (from its last-known-good
// snapshot) still enforces it.
func TestHub_RuleReachesTheEdgeByPushAndSurvivesARestart(t *testing.T) {
	forEachStudioDB(t, func(t *testing.T, db *gorm.DB) {
		s := startStudio(t, db)
		up := newUpstream(t)
		key := hubKey(1)
		llm, app := hubLLM(t, s, up, "Limited", key)
		slug := models.LLMRouteSlug(llm.Name)
		path := "/llm/rest/" + slug + "/v1/chat/completions"
		body := chat(path, "hi", false)
		dbPath := filepath.Join(t.TempDir(), "edge.db")

		e := startHubEdge(t, "edge-rl", dbPath, s.addr, hubEdgeOptions{})
		res := e.post(key, path, body)
		require.Equal(t, http.StatusOK, res.status, res.body)
		assert.Empty(t, res.header.Get("X-RateLimit-Limit"), "no rules yet")

		s.setRules(t, llm.ID, models.LLMRateLimitRule{Name: "two-per-minute", Enabled: true, Action: "enforce",
			LimitType: "requests", LimitValue: 2, WindowSeconds: 60, Dimensions: []string{"app_id"}})
		s.push(t, e.id)
		var plugins int64
		require.NoError(t, e.db.Model(&mgwdb.Plugin{}).Count(&plugins).Error)
		require.Zero(t, plugins, "no plugin on the edge")
		for i := 1; i <= 2; i++ {
			res = e.post(key, path, body)
			require.Equal(t, http.StatusOK, res.status, "request %d: %s", i, res.body)
			assert.Equal(t, "2", res.header.Get("X-RateLimit-Limit"))
		}
		res = e.post(key, path, body)
		require.Equal(t, http.StatusTooManyRequests, res.status, res.body)
		assert.Contains(t, res.body, "two-per-minute")

		// The edge restarts while no control plane answers. Its counters
		// were in memory; its rules come from the stored snapshot.
		e.stop()
		s.stop()
		e = startHubEdge(t, "edge-rl", dbPath, s.addr, hubEdgeOptions{lastKnownGood: true,
			control: seededControl{key: key, appID: uint32(app.ID)}})
		require.NotNil(t, e.lkg, "started from last-known-good")
		for i := 1; i <= 2; i++ {
			res = e.post(key, path, body)
			require.Equal(t, http.StatusOK, res.status, "after the restart, request %d: %s", i, res.body)
			assert.Equal(t, "2", res.header.Get("X-RateLimit-Limit"), "the rule survived the restart")
		}
		res = e.post(key, path, body)
		require.Equal(t, http.StatusTooManyRequests, res.status, "the rule survived the restart: %s", res.body)
	})
}

// AC6: storage settings changed in Studio reach the edge by push and
// rebuild its counter store: from memory to Redis, where the counters then
// are (under the rule's counter group).
func TestHub_SettingsChangeMovesTheCountersToRedis(t *testing.T) {
	rurl := redisURL(t)
	forEachStudioDB(t, func(t *testing.T, db *gorm.DB) {
		redisURL(t) // flushed
		s := startStudio(t, db)
		up := newUpstream(t)
		key := hubKey(2)
		llm, _ := hubLLM(t, s, up, "Shared", key)
		path := "/llm/rest/" + models.LLMRouteSlug(llm.Name) + "/v1/chat/completions"
		rules := s.setRules(t, llm.ID, models.LLMRateLimitRule{Name: "per-app", Enabled: true, Action: "enforce",
			LimitType: "requests", LimitValue: 100, WindowSeconds: 60, Dimensions: []string{"app_id"}})
		e := startHubEdge(t, "edge-redis", filepath.Join(t.TempDir(), "edge.db"), s.addr, hubEdgeOptions{})
		require.Equal(t, http.StatusOK, e.post(key, path, chat(path, "hi", false)).status)
		assert.Empty(t, redisKeys(t), "memory storage: nothing in Redis")

		failOpen := false
		_, err := s.svc.UpsertRateLimitSettings("", coresvc.RateLimitSettingsInput{Backend: "redis", RedisURL: rurl, FailOpen: &failOpen})
		require.NoError(t, err)
		s.push(t, e.id)
		res := e.post(key, path, chat(path, "hi", false))
		require.Equal(t, http.StatusOK, res.status, res.body)
		assert.Equal(t, "99", res.header.Get("X-RateLimit-Remaining"), "a new store: the count starts again")
		keys := redisKeys(t)
		require.NotEmpty(t, keys, "the counters are in Redis now")
		assert.Contains(t, strings.Join(keys, " "), rules[0].CounterGroup, "keyed by the rule's counter group")
	})
}

func redisKeys(t *testing.T) []string {
	t.Helper()
	return redisKeysMatching(t, "rl:*")
}

// redisValues returns the values of keys, in one call.
func redisValues(t *testing.T, keys []string) []string {
	t.Helper()
	if len(keys) == 0 {
		return nil
	}
	args := append([]string{"exec", redisID, "redis-cli", "--raw", "MGET"}, keys...)
	out, err := exec.Command("docker", args...).Output()
	require.NoError(t, err)
	return strings.Split(strings.TrimRight(string(out), "\n"), "\n")
}

func redisKeysMatching(t *testing.T, pattern string) []string {
	t.Helper()
	out, err := exec.Command("docker", "exec", redisID, "redis-cli", "--raw", "KEYS", pattern).Output()
	require.NoError(t, err)
	return strings.Fields(string(out))
}
