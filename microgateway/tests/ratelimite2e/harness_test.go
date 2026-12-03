// Package ratelimite2e runs the Microgateway's built-in rate limiting end to
// end (TAS-50): assembled edges (the real configuration, service container,
// server on a TCP port and authentication path) in front of a mock OpenAI
// upstream, configured as a hub configures them, through a configuration
// snapshot, with no plugin installed unless a test says so. The hub tests
// connect an edge to a real AI Studio control server over gRPC.
//
// Tests that need Docker (a Redis container) or the community plugins'
// source (the Rate Limiter plugin 1.2.2 and the LLM Cache plugin, built by
// the test) skip under -short, unless RATELIMIT_E2E_REQUIRED is set (the Go
// Postgres Tests job, scripts/ci-postgres-tests.sh): there a skip would pass
// for a test that never ran, so they fail instead.
package ratelimite2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/licensing"
	mgwplugins "github.com/TykTechnologies/midsommar/microgateway/internal/plugins"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	"github.com/TykTechnologies/midsommar/microgateway/plugins"
	"github.com/TykTechnologies/midsommar/v2/analytics"
	"github.com/TykTechnologies/midsommar/v2/pkg/agenttrace"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
)

const (
	encryptionKey = "12345678901234567890123456789012"
	appToken      = "ratelimit-e2e-app-token"
	model         = "gpt-4o"
	llmSlug       = "limited"
	llmID         = 1
	appID         = 1
)

// requireFull skips a test that needs Docker or the community plugins'
// source under -short, or fails it when RATELIMIT_E2E_REQUIRED is set.
func requireFull(t *testing.T, what string) {
	t.Helper()
	if !testing.Short() {
		return
	}
	if os.Getenv("RATELIMIT_E2E_REQUIRED") != "" {
		t.Fatalf("RATELIMIT_E2E_REQUIRED is set: %s must not be skipped (run without -short)", what)
	}
	t.Skipf("%s: skipped in -short mode", what)
}

// --- Redis -------------------------------------------------------------------

var (
	redisOnce sync.Once
	redisAddr string
	redisID   string
	redisErr  error
)

// edgeLogs is what the process logged through zerolog's global logger,
// besides stderr. The logger is set once, before any edge starts: edges
// and their plugin managers read it from goroutines of their own.
var edgeLogs = &logBuffer{}

func TestMain(m *testing.M) {
	zerolog.SetGlobalLevel(zerolog.WarnLevel)
	log.Logger = zerolog.New(io.MultiWriter(os.Stderr, edgeLogs)).With().Timestamp().Logger()
	code := m.Run()
	if redisID != "" {
		_ = exec.Command("docker", "rm", "-f", redisID).Run()
	}
	os.Exit(code)
}

// redisURL returns the URL of the shared Redis container, flushed. The
// container is started with the docker CLI, as the microgateway module has
// no container library.
func redisURL(t *testing.T) string {
	t.Helper()
	requireFull(t, "Redis tests need a Docker container")
	redisOnce.Do(func() { redisAddr, redisID, redisErr = startRedis() })
	if redisErr != nil {
		t.Fatalf("start Redis container: %v", redisErr)
	}
	out, err := exec.Command("docker", "exec", redisID, "redis-cli", "FLUSHALL").CombinedOutput()
	require.NoError(t, err, "%s", out)
	return "redis://" + redisAddr + "/0"
}

func startRedis() (addr, id string, err error) {
	out, err := exec.Command("docker", "run", "-d", "--rm", "-p", "127.0.0.1::6379", "redis:7.2-alpine").Output()
	if err != nil {
		return "", "", fmt.Errorf("docker run: %w", err)
	}
	id = strings.TrimSpace(string(out))
	out, err = exec.Command("docker", "port", id, "6379/tcp").Output()
	if err != nil {
		return "", id, fmt.Errorf("docker port: %w", err)
	}
	addr = strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		if out, err := exec.Command("docker", "exec", id, "redis-cli", "PING").Output(); err == nil && strings.TrimSpace(string(out)) == "PONG" {
			return addr, id, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return addr, id, errors.New("redis did not answer PING within 60s")
}

// --- Upstream ----------------------------------------------------------------

// upstream is a mock OpenAI chat completions endpoint. A request whose
// prompt contains "HOLD" is streamed one chunk and then held open until the
// test releases it or the gateway goes away.
type upstream struct {
	srv     *httptest.Server
	calls   atomic.Int32
	held    atomic.Int32
	mu      sync.Mutex
	headers []http.Header
	release chan struct{}
	gone    chan struct{} // a held request whose gateway went away
}

func newUpstream(t *testing.T) *upstream {
	u := &upstream{release: make(chan struct{}), gone: make(chan struct{}, 16)}
	u.srv = httptest.NewServer(http.HandlerFunc(u.serve))
	t.Cleanup(func() {
		u.releaseAll()
		u.srv.Close()
	})
	return u
}

func (u *upstream) releaseAll() {
	u.mu.Lock()
	defer u.mu.Unlock()
	select {
	case <-u.release:
	default:
		close(u.release)
	}
}

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	u.calls.Add(1)
	u.mu.Lock()
	u.headers = append(u.headers, r.Header.Clone())
	u.mu.Unlock()
	var req struct {
		Stream   bool `json:"stream"`
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	body, _ := io.ReadAll(r.Body)
	_ = json.Unmarshal(body, &req)
	hold := len(req.Messages) > 0 && strings.Contains(req.Messages[0].Content, "HOLD")
	usage := `"usage":{"prompt_tokens":6,"completion_tokens":4,"total_tokens":10}`
	if !req.Stream {
		if hold {
			u.held.Add(1)
			defer u.held.Add(-1)
			select {
			case <-r.Context().Done():
				u.signalGone()
				return
			case <-u.release:
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","created":1,"model":"` + model + `",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"answer"},"finish_reason":"stop"}],` + usage + `}`))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	flusher := w.(http.Flusher)
	chunk := func(content, finish string) {
		f := "null"
		if finish != "" {
			f = `"` + finish + `"`
		}
		fmt.Fprintf(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"%s","choices":[{"index":0,"delta":{"content":%q},"finish_reason":%s}]}`+"\n\n", model, content, f)
		flusher.Flush()
	}
	chunk("ans", "")
	if hold {
		u.held.Add(1)
		defer u.held.Add(-1)
		select {
		case <-r.Context().Done():
			u.signalGone()
			return
		case <-u.release:
		}
	}
	chunk("wer", "stop")
	fmt.Fprintf(w, `data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"%s","choices":[],%s}`+"\n\n", model, usage)
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// signalGone tells a test that a held request's gateway went away. It
// never blocks: a test that does not wait for it leaves it unread.
func (u *upstream) signalGone() {
	select {
	case u.gone <- struct{}{}:
	default:
	}
}

// sawRateLimitHeaders reports whether any request the upstream received
// carried a rate limit header.
func (u *upstream) sawRateLimitHeaders() []string {
	u.mu.Lock()
	defer u.mu.Unlock()
	var out []string
	for _, h := range u.headers {
		for k := range h {
			if l := strings.ToLower(k); strings.HasPrefix(l, "x-ratelimit") || l == "retry-after" {
				out = append(out, k)
			}
		}
	}
	return out
}

// --- Edge --------------------------------------------------------------------

// rule is a built-in rule as the hub sends it.
func rule(name, typ string, limit int, dims ...string) *pb.RateLimitRule {
	w := int32(60)
	if typ == "concurrent" {
		w = 0
	}
	return &pb.RateLimitRule{Name: name, Enabled: true, Action: "enforce", LimitType: typ, LimitValue: int64(limit),
		WindowSeconds: w, Dimensions: dims, CounterGroup: "e2e-" + name}
}

// edgeOptions shape a standalone edge.
type edgeOptions struct {
	rules    []*pb.RateLimitRule
	settings *pb.RateLimitSettings
	filters  []*pb.FilterConfig
	// plugins are attached to the LLM in the edge's database, in order.
	plugins []edgePlugin
	// dbPath reuses an edge database (default: a new one).
	dbPath string
	// trace turns agent tracing capture on, with its pulses going to hub.
	trace *pulseHub
}

type edgePlugin struct {
	name, bin string
	hooks     []string
	config    map[string]any
}

// edge is one assembled microgateway.
type edge struct {
	t       *testing.T
	baseURL string
	token   string
	db      *gorm.DB
	srv     *server.Server
	stopped bool
}

// startEdge boots a standalone microgateway in front of up. The LLM, the
// App, the rules and the storage settings arrive as a hub sends them, in a
// configuration snapshot.
func startEdge(t *testing.T, up *upstream, o edgeOptions) *edge {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	cfg := &config.Config{
		Server:   config.ServerConfig{Host: "127.0.0.1", Port: port, ReadTimeout: 30 * time.Second, WriteTimeout: 60 * time.Second},
		Database: config.DatabaseConfig{Type: "sqlite"},
		Cache:    config.CacheConfig{Enabled: true, MaxSize: 100, TTL: 5 * time.Minute},
		Security: config.SecurityConfig{EncryptionKey: encryptionKey, JWTSecret: "ratelimit-e2e-secret"},
		Analytics: config.AnalyticsConfig{Enabled: true, BufferSize: 1, FlushInterval: 100 * time.Millisecond,
			StoreRequestBodies: true, StoreResponseBodies: true, MaxBodySize: 65535},
		Observability: config.ObservabilityConfig{LogLevel: "error", LogFormat: "json",
			EnableMetrics: true, MetricsPath: "/metrics", MetricsAllowUnauthenticated: true},
	}
	path := o.dbPath
	if path == "" {
		path = filepath.Join(t.TempDir(), "edge.db")
	}
	dbCfg := mgwdb.DatabaseConfig{Type: "sqlite", DSN: path, MaxOpenConns: 10, MaxIdleConns: 5, LogLevel: "silent"}
	db, err := mgwdb.Connect(dbCfg)
	require.NoError(t, err)
	require.NoError(t, mgwdb.Migrate(db))

	crypto := services.NewCryptoService(encryptionKey)
	key, err := crypto.Encrypt("upstream-key")
	require.NoError(t, err)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	llm := &pb.LLMConfig{Id: llmID, Name: "Limited", Slug: llmSlug, Vendor: "openai", Endpoint: up.srv.URL + "/v1",
		ApiKeyEncrypted: key, DefaultModel: model, IsActive: true, CreatedAt: created, UpdatedAt: created,
		AllowInternalHost: true, RateLimitRules: o.rules}
	for i, r := range o.rules {
		r.Position = int32(i)
	}
	for _, f := range o.filters {
		f.LlmIds, f.CreatedAt, f.UpdatedAt = []uint32{llmID}, created, created
	}
	settings := o.settings
	if settings == nil {
		settings = &pb.RateLimitSettings{Backend: "memory", FailOpen: true}
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().UnixNano()), Checksum: "ratelimit-e2e", SnapshotTime: timestamppb.Now(),
		Llms:              []*pb.LLMConfig{llm},
		Apps:              []*pb.AppConfig{{Id: appID, Name: "e2e", IsActive: true, LlmIds: []uint32{llmID}, CreatedAt: created, UpdatedAt: created}},
		Filters:           o.filters,
		RateLimitSettings: settings,
	}))
	for i, p := range o.plugins {
		raw, err := json.Marshal(p.config)
		require.NoError(t, err)
		hooks, _ := json.Marshal(p.hooks)
		row := &mgwdb.Plugin{Name: p.name, Command: p.bin, Config: raw, HookType: p.hooks[0], HookTypes: hooks,
			IsActive: true, ServiceScopes: []byte(`["kv.readwrite"]`)}
		require.NoError(t, db.Create(row).Error)
		require.NoError(t, db.Create(&mgwdb.LLMPlugin{LLMID: llmID, PluginID: row.ID, IsActive: true, OrderIndex: i}).Error)
	}

	container, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)
	if len(o.plugins) > 0 {
		wirePluginLicensing(t, container)
	}
	var tokens int64
	require.NoError(t, db.Model(&mgwdb.APIToken{}).Where("app_id = ?", appID).Count(&tokens).Error)
	if tokens == 0 {
		require.NoError(t, db.Create(&mgwdb.APIToken{Token: appToken, Name: "e2e", AppID: appID, IsActive: true}).Error)
	}
	if o.trace != nil {
		// What the Enterprise edge's start gate does once it passes.
		container.PluginManager.SetEdgeClient(pulseEdge{o.trace})
		require.NoError(t, container.PluginManager.LoadDeferredBuiltinPlugins([]plugins.DataCollectionPluginConfig{{
			Name: "analytics_pulse", Enabled: true, HookTypes: []string{"analytics"},
			Config: map[string]interface{}{"interval_seconds": 3600, "timeout_seconds": 2},
		}}))
		require.True(t, container.PluginManager.EnableAgentTracingCapture(mgwplugins.CaptureSettings{
			MaxEvents: 1000, MaxBytes: 1 << 20, FlushInterval: 50 * time.Millisecond, FlushMaxEvents: 1,
		}))
		agenttrace.SetSink(analytics.CaptureSink())
		agenttrace.SetFingerprinter(agenttrace.StaticFingerprinter{ID: 1, Key: []byte("capture-test-key-32-bytes-long!!")})
		agenttrace.SetEnabled(true)
		t.Cleanup(func() {
			agenttrace.SetEnabled(false)
			agenttrace.SetSink(nil)
			agenttrace.SetFingerprinter(nil)
		})
	}
	srv, err := server.New(cfg, container, "e2e", "e2e", "e2e")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("edge exited: %v", err)
		}
	}()
	e := &edge{t: t, baseURL: fmt.Sprintf("http://127.0.0.1:%d", port), token: appToken, db: db, srv: srv}
	t.Cleanup(e.stop)
	require.Eventually(t, func() bool { return healthy(e.baseURL) }, 15*time.Second, 50*time.Millisecond, "edge never became healthy")
	return e
}

func (e *edge) stop() {
	if e.stopped {
		return
	}
	e.stopped = true
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = e.srv.Shutdown(ctx)
	_ = mgwdb.Close(e.db)
}

// pulseHub stands in for the hub's pulse endpoint and keeps the agent
// tracing capture events it received.
type pulseHub struct {
	pb.ConfigurationSyncServiceClient
	mu     sync.Mutex
	events []*agenttrace.Event
}

func (h *pulseHub) SendAnalyticsPulse(_ context.Context, pulse *pb.AnalyticsPulse, _ ...grpc.CallOption) (*pb.AnalyticsPulseResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range pulse.CaptureEvents {
		h.events = append(h.events, agenttrace.FromProto(p))
	}
	return &pb.AnalyticsPulseResponse{Success: true, ProcessedRecords: uint64(pulse.TotalRecords)}, nil
}

func (h *pulseHub) all() []*agenttrace.Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]*agenttrace.Event(nil), h.events...)
}

type pulseEdge struct{ hub *pulseHub }

func (e pulseEdge) GetGRPCClient() pb.ConfigurationSyncServiceClient { return e.hub }
func (e pulseEdge) GetEdgeID() string                                { return "edge-ratelimit" }
func (e pulseEdge) GetEdgeNamespace() string                         { return "" }

// --- Requests ----------------------------------------------------------------

const (
	pathLLM       = "/llm/rest/" + llmSlug + "/v1/chat/completions"
	pathLLMStream = "/llm/stream/" + llmSlug + "/v1/chat/completions"
	pathAI        = "/ai/" + llmSlug + "/v1/chat/completions"
	pathV1        = "/v1/chat/completions"
)

func chat(path, prompt string, stream bool) string {
	m := model
	if path == pathV1 {
		m = llmSlug + "/" + model
	}
	b, _ := json.Marshal(map[string]any{"model": m, "stream": stream,
		"messages": []map[string]string{{"role": "user", "content": prompt}}})
	return string(b)
}

type result struct {
	status int
	header http.Header
	body   string
}

func (e *edge) post(path, body string) result {
	e.t.Helper()
	return postTo(e.t, e.baseURL, path, body, e.token)
}

func postTo(t *testing.T, base, path, body, token string) result {
	t.Helper()
	res, err := send(base, path, body, token)
	require.NoError(t, err)
	return res
}

// send is postTo for goroutines other than the test's: it returns the
// error (require may only stop the test's own goroutine).
func send(base, path, body, token string) (result, error) {
	req, err := http.NewRequest(http.MethodPost, base+path, strings.NewReader(body))
	if err != nil {
		return result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return result{}, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return result{status: resp.StatusCode, header: resp.Header, body: string(b)}, err
}

// healthy reports whether base answers /health with 200.
func healthy(base string) bool {
	resp, err := http.Get(base + "/health")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body) // so the connection is reused
	return resp.StatusCode == http.StatusOK
}

// openHeld starts a request the upstream holds open and returns once the
// upstream holds it (and, streamed, the first chunk arrived); cancel ends
// it from the client's side.
func (e *edge) openHeld(up *upstream, path string, stream bool) (cancel func()) {
	e.t.Helper()
	before := up.held.Load()
	ctx, cancelCtx := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+path, strings.NewReader(chat(path, "HOLD", stream)))
	require.NoError(e.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.token)
	done := make(chan *http.Response, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- nil
			return
		}
		if stream {
			_, _ = bufio.NewReader(resp.Body).ReadString('\n')
		}
		done <- resp
	}()
	require.Eventually(e.t, func() bool { return up.held.Load() > before }, 10*time.Second, 10*time.Millisecond, "the upstream never held the request")
	if stream {
		resp := <-done
		require.NotNil(e.t, resp)
		require.Equal(e.t, http.StatusOK, resp.StatusCode)
		done <- resp
	}
	return func() {
		cancelCtx()
		select {
		case resp := <-done:
			if resp != nil {
				_ = resp.Body.Close()
			}
		case <-time.After(5 * time.Second):
		}
	}
}

// openHeldStream starts a streaming request the upstream holds open and
// returns once its first chunk arrived. finish lets the upstream end the
// stream and reads the response to its end: the request completes
// normally, from the client's side too.
func (e *edge) openHeldStream(up *upstream, path string) (finish func()) {
	e.t.Helper()
	before := up.held.Load()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.baseURL+path, strings.NewReader(chat(path, "HOLD", true)))
	require.NoError(e.t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.token)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(e.t, err)
	require.Equal(e.t, http.StatusOK, resp.StatusCode)
	body := bufio.NewReader(resp.Body)
	_, err = body.ReadString('\n')
	require.NoError(e.t, err)
	require.Eventually(e.t, func() bool { return up.held.Load() > before }, 10*time.Second, 10*time.Millisecond, "the upstream never held the request")
	return func() {
		defer cancel()
		defer resp.Body.Close()
		up.releaseAll()
		_, err := io.Copy(io.Discard, body)
		require.NoError(e.t, err, "the stream did not end normally")
	}
}

// wirePluginLicensing wires the licensing service into the plugin manager,
// as cmd/microgateway does: plugins start only once it is. The Enterprise
// edition validates a license at start (TYK_AI_LICENSE): without one, a
// test that runs plugins is skipped there.
func wirePluginLicensing(t *testing.T, container *services.ServiceContainer) {
	t.Helper()
	requirePluginLicense(t)
	lic := licensing.NewService(licensing.Config{LicenseKey: os.Getenv("TYK_AI_LICENSE")})
	require.NoError(t, lic.Start())
	ms, ok := container.PluginManager.GetManagementServer().(interface {
		SetLicensingService(services.LicensingServiceInterface)
	})
	require.True(t, ok)
	ms.SetLicensingService(lic)
}

// requirePluginLicense skips a test that runs plugins in the Enterprise
// edition when no license is set.
func requirePluginLicense(t *testing.T) {
	t.Helper()
	if enterpriseBuild && os.Getenv("TYK_AI_LICENSE") == "" {
		t.Skip("enterprise build: plugins need a license (TYK_AI_LICENSE)")
	}
}

// --- Plugins -----------------------------------------------------------------

// buildCommunityPlugin builds community/plugins/<name> against this
// checkout; newID, when set, replaces its manifest id (so an edge that
// skips the Rate Limiter plugin still runs it).
func buildCommunityPlugin(t *testing.T, name, newID string) string {
	t.Helper()
	requireFull(t, "building the community plugins")
	requirePluginLicense(t)
	root, err := filepath.Abs("../../..")
	require.NoError(t, err)
	dir := filepath.Join(root, "community", "plugins", name)
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatalf("plugin source not found at %s (check out the community submodule): %v", dir, err)
	}
	src := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.CopyFS(src, os.DirFS(dir)))
	if newID != "" {
		manifest := filepath.Join(src, "manifest.json")
		m, err := os.ReadFile(manifest)
		require.NoError(t, err)
		var parsed struct {
			ID string `json:"id"`
		}
		require.NoError(t, json.Unmarshal(m, &parsed))
		patched := strings.Replace(string(m), `"`+parsed.ID+`"`, `"`+newID+`"`, 1)
		require.NoError(t, os.WriteFile(manifest, []byte(patched), 0o644))
	}
	edit := exec.Command("go", "mod", "edit", "-replace", "github.com/TykTechnologies/midsommar/v2="+root,
		"-replace", "github.com/TykTechnologies/midsommar/microgateway="+filepath.Join(root, "microgateway"))
	edit.Dir = src
	out, err := edit.CombinedOutput()
	require.NoError(t, err, "%s", out)
	// The binary is in a temporary directory, outside the directories local
	// plugins are allowed in; plugins learn their runtime from the
	// gateway's environment, which a deployed microgateway sets.
	t.Setenv("MICROGATEWAY_ALLOW_ALL_PLUGIN_PATHS", "1")
	t.Setenv("PLUGIN_RUNTIME", "gateway")
	bin := filepath.Join(t.TempDir(), name)
	build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
	build.Dir = src
	build.Env = append(os.Environ(), "GOWORK=off")
	out, err = build.CombinedOutput()
	require.NoError(t, err, "building %s: %s", name, out)
	return bin
}
