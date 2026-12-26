// Package projectse2e runs a project asset change end to end
// (midsommar-clean-uise.7): an AI Studio control server and its services on
// a Studio database, and an edge connected to it over gRPC, assembled as
// cmd/microgateway assembles one and serving traffic on a TCP port in
// front of a mock OpenAI upstream.
package projectse2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/mockllm"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/services/pushes"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

const (
	encryptionKey = "12345678901234567890123456789012"
	hubAuthToken  = "projects-e2e-hub-token"
	model         = "gpt-4o"
)

// studioDB opens a Studio database on SQLite.
func studioDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")+"?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	t.Cleanup(func() {
		if s, err := db.DB(); err == nil {
			_ = s.Close()
		}
	})
	require.NoError(t, models.InitModels(db))
	return db
}

// studio is an AI Studio control plane: its gRPC control server, push
// coordinator and services on db, the services publishing on the control
// server's event bus as in Studio.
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
	t.Setenv("ALLOW_INTERNAL_NETWORK_ACCESS", "true")
	coresvc.SetEdgeCredentialHasher(encryptionKey)
	t.Cleanup(func() { coresvc.SetEdgeCredentialHasher("") })
	// As studio.New does, before anything writes to db: SetEventBus would
	// otherwise register the callbacks while the control server runs.
	require.NoError(t, coresvc.WatchEntitlementChanges(db))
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
	svc := coresvc.NewService(db)
	svc.SetEventBus(server.GetEventBus())
	s := &studio{db: db, svc: svc, addr: lis.Addr().String(), server: server, pushes: c, node: node}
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
	// Stamp the push as NamespaceService.push does, so the pending views
	// measure from it. Without the stamp they fall back to the edge's last
	// sync ack, which a heartbeat racing the asset change can move past it.
	for _, tg := range res.Targets {
		require.NoError(t, models.MarkNamespacePushed(s.db, tg.Namespace, time.Now()))
	}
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

// edgeStatus reads the edge's sync status as Studio records it.
func (s *studio) edgeStatus(t *testing.T, edgeID string) string {
	t.Helper()
	var e models.EdgeInstance
	require.NoError(t, s.db.Where("edge_id = ?", edgeID).First(&e).Error)
	return e.SyncStatus
}

// upstream is a mock OpenAI chat endpoint, also answering any other path
// (a tool's operation) with a small JSON body.
func newUpstream(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if !strings.Contains(r.URL.Path, "chat/completions") {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tool":"answer"}`))
			return
		}
		mockllm.WriteChatCompletion(w, body, []byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"`+model+`",`+
			`"choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],`+
			`"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// hubEdge is an edge connected to a control plane, serving traffic on a
// TCP port.
type hubEdge struct {
	id      string
	baseURL string
	db      *gorm.DB
	client  *edgegrpc.SimpleEdgeClient
	srv     *server.Server
	sc      *services.ServiceContainer
	writer  *gorm.DB
	stopped bool
}

func startHubEdge(t *testing.T, id, controlAddr string) *hubEdge {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "edge.db")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:        config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second},
		Database:      config.DatabaseConfig{Type: "sqlite"},
		Cache:         config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security:      config.SecurityConfig{EncryptionKey: encryptionKey, JWTSecret: "projects-e2e-secret"},
		Analytics:     config.AnalyticsConfig{Enabled: true, BufferSize: 1, FlushInterval: 100 * time.Millisecond},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json"},
		Gateway:       config.GatewayConfig{NativeReconcileInterval: 200 * time.Millisecond, NativePollInterval: 200 * time.Millisecond},
		HubSpoke: config.HubSpokeConfig{
			Mode: "edge", EdgeID: id, ControlEndpoint: controlAddr, ClientToken: hubAuthToken, AllowInsecure: true,
			ReconnectInterval: 100 * time.Millisecond, HeartbeatInterval: 300 * time.Millisecond, SyncTimeout: 5 * time.Second,
			TokenCacheEnabled: true, TokenCacheTTL: 5 * time.Minute, TokenCacheMaxSize: 100, TokenCacheCleanupInt: time.Minute,
		},
	}
	db, err := mgwdb.Connect(mgwdb.DatabaseConfig{Type: "sqlite", DSN: dbPath, MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent"})
	require.NoError(t, err)
	require.NoError(t, mgwdb.Migrate(db))
	require.NoError(t, services.PersistAppliedSnapshots(db, encryptionKey))

	// Start-up, as cmd/microgateway does it.
	client := edgegrpc.NewSimpleEdgeClient(cfg, "e2e", "e2e", "e2e")
	tokenBindings, err := services.NewTokenBindingStore(db)
	require.NoError(t, err)
	t.Cleanup(tokenBindings.Close)
	client.SetTokenBindings(tokenBindings)
	client.RecordControlContactsIn(db)
	_, err = client.StartWithLastKnownGood(db)
	require.NoError(t, err)
	hub, err := services.NewHubSpokeServiceContainer(db, cfg)
	require.NoError(t, err)
	sc := hub.ServiceContainer
	sc.TokenBindings = tokenBindings
	sc.TokenClients = client
	sc.AccessTokens = client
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
	hybrid.SetEdgeClient(client)
	sc.ConfigSource = client.ConfigSource
	handler := services.NewEdgeReloadHandler(client, syncer, db, id, func(resp *pb.ConfigurationReloadResponse) {
		_ = client.SendReloadStatus(resp)
	}, nil)
	client.SetReloadHandler(handler)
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
	e := &hubEdge{id: id, baseURL: fmt.Sprintf("http://127.0.0.1:%d", port), db: db, client: client, srv: s, sc: sc, writer: writer}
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
	e.sc.Cleanup()
	_ = e.client.Stop()
	if e.writer != e.db {
		_ = mgwdb.Close(e.writer)
	}
	_ = mgwdb.Close(e.db)
}

// post sends body to path on the edge with key, returning the status and
// body.
func (e *hubEdge) post(t *testing.T, key, path, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, e.baseURL+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func healthy(base string) bool {
	resp, err := http.Get(base + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}
