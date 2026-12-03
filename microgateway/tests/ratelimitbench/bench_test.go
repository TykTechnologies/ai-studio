//go:build ratelimitbench

// Package ratelimitbench measures the latency the rate limiter adds to a
// request on the Microgateway (TAS-50 criterion 9): the Rate Limiter plugin
// (com.tyk.rate-limiter, built from community/plugins/rate-limiter) against
// the built-in limiter, each counting in memory and in Redis, with a
// baseline of no limiter at all.
//
// Each configuration is an assembled microgateway on a real port in front of
// a mock OpenAI upstream that answers after a fixed delay. Requests are sent
// open loop at a constant rate (RLBENCH_RATE, default 1,000 req/s): each
// request is due at its slot in the schedule and its latency is measured from
// that slot, so a slow gateway cannot slow the load down and hide its own
// queueing. After a warm-up the latencies of the measured period give p50
// and p99; the added latency is a configuration's figure less the baseline's
// of the same run. Every configuration has the same three rules (requests,
// tokens and concurrent, keyed by App), with limits that are never reached:
// what is measured is the cost of checking and counting, not of refusing.
//
// The plugin is built from a copy of its source whose manifest id is
// changed, so an edge that skips com.tyk.rate-limiter (the built-in takes
// precedence) still runs it here. Its behavior is unchanged.
//
//	scripts/ratelimit-bench.sh        (see there for the settings)
package ratelimitbench

import (
	"bytes"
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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/microgateway/internal/licensing"
	"github.com/TykTechnologies/midsommar/microgateway/internal/server"
	"github.com/TykTechnologies/midsommar/microgateway/internal/services"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	benchKey   = "12345678901234567890123456789012"
	benchToken = "ratelimit-bench-token"
	benchModel = "gpt-4o"
	benchSlug  = "bench"
	appID      = 1
	llmID      = 1
	// never is a limit no run reaches.
	never = 1_000_000_000
)

// settings are the run's knobs, from the environment.
type settings struct {
	rate            int
	warmup, measure time.Duration
	runs            int
	upstreamDelay   time.Duration
	configs         []string
	pluginDir       string
	redisURL        string
}

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func loadSettings(t *testing.T) settings {
	dur := func(k, def string) time.Duration {
		d, err := time.ParseDuration(env(k, def))
		require.NoError(t, err, k)
		return d
	}
	num := func(k, def string) int {
		n, err := strconv.Atoi(env(k, def))
		require.NoError(t, err, k)
		return n
	}
	root, err := filepath.Abs("../../..")
	require.NoError(t, err)
	return settings{
		rate:          num("RLBENCH_RATE", "1000"),
		warmup:        dur("RLBENCH_WARMUP", "20s"),
		measure:       dur("RLBENCH_DURATION", "60s"),
		runs:          num("RLBENCH_RUNS", "3"),
		upstreamDelay: dur("RLBENCH_UPSTREAM_DELAY", "20ms"),
		configs:       strings.Split(env("RLBENCH_CONFIGS", "baseline,plugin-kv,plugin-redis,builtin-memory,builtin-redis"), ","),
		pluginDir:     env("RLBENCH_PLUGIN_DIR", filepath.Join(root, "community", "plugins", "rate-limiter")),
		redisURL:      os.Getenv("RLBENCH_REDIS_URL"),
	}
}

// upstream is a mock OpenAI chat completions endpoint answering after delay.
func upstream(t *testing.T, delay time.Duration) string {
	body := []byte(`{"id":"chatcmpl-bench","object":"chat.completion","created":1,"model":"` + benchModel +
		`","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],` +
		`"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// builtinRules are the built-in limiter's rules; pluginRules the same rules
// for the plugin.
func builtinRules() []*pb.RateLimitRule {
	rule := func(name, typ string, pos int32) *pb.RateLimitRule {
		return &pb.RateLimitRule{Name: name, Enabled: true, Action: "enforce", LimitType: typ, LimitValue: never,
			WindowSeconds: 60, Dimensions: []string{"app_id"}, CounterGroup: "bench-" + name, Position: pos}
	}
	return []*pb.RateLimitRule{rule("requests", "requests", 0), rule("tokens", "tokens", 1), rule("concurrent", "concurrent", 2)}
}

func pluginRules() []map[string]any {
	rule := func(name, typ string, prio int) map[string]any {
		return map[string]any{"id": "bench-" + name, "name": name, "dimensions": []string{"app_id"},
			"limit": map[string]any{"type": typ, "value": never}, "action": "enforce", "enabled": true, "priority": prio}
	}
	return []map[string]any{rule("requests", "requests", 0), rule("tokens", "tokens", 1), rule("concurrent", "concurrent", 2)}
}

// buildPlugin builds the plugin from a copy of dir whose manifest id is not
// com.tyk.rate-limiter (see the package comment).
func buildPlugin(t *testing.T, dir string) string {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err != nil {
		t.Fatalf("plugin source not found at %s (check out the community submodule, or set RLBENCH_PLUGIN_DIR): %v", dir, err)
	}
	src := filepath.Join(t.TempDir(), "rate-limiter")
	require.NoError(t, os.CopyFS(src, os.DirFS(dir)))
	manifest := filepath.Join(src, "manifest.json")
	m, err := os.ReadFile(manifest)
	require.NoError(t, err)
	patched := strings.Replace(string(m), `"com.tyk.rate-limiter"`, `"com.tyk.rate-limiter-bench"`, 1)
	require.NotEqual(t, string(m), patched, "manifest id not found")
	require.NoError(t, os.WriteFile(manifest, []byte(patched), 0o644))
	// The plugin's go.mod replaces the root module with a relative path; point
	// it at this checkout.
	root, err := filepath.Abs("../../..")
	require.NoError(t, err)
	edit := exec.Command("go", "mod", "edit", "-replace", "github.com/TykTechnologies/midsommar/v2="+root,
		"-replace", "github.com/TykTechnologies/midsommar/microgateway="+filepath.Join(root, "microgateway"))
	edit.Dir = src
	out, err := edit.CombinedOutput()
	require.NoError(t, err, "%s", out)
	bin := filepath.Join(t.TempDir(), "rate-limiter-bench")
	build := exec.Command("go", "build", "-mod=mod", "-o", bin, ".")
	build.Dir = src
	build.Env = append(os.Environ(), "GOWORK=off")
	out, err = build.CombinedOutput()
	require.NoError(t, err, "building the plugin: %s", out)
	return bin
}

// edge is one assembled microgateway configuration.
type edge struct {
	baseURL string
	stop    func()
}

// startEdge boots a microgateway for configuration name in front of
// upstreamURL. The LLM, App and (for the built-in) rules and storage
// settings arrive as a hub would send them, in a configuration snapshot; the
// plugin, when used, is attached to the LLM in the edge's database.
func startEdge(t *testing.T, name, upstreamURL, pluginBin, redisURL string) *edge {
	t.Helper()
	// The configuration and database a deployed microgateway starts with
	// (the environment's defaults, cmd/microgateway's order): a SQLite file
	// with the default pool, and a writer of its own that batches the
	// analytics rows.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	t.Setenv("ENCRYPTION_KEY", benchKey)
	t.Setenv("JWT_SECRET", "rlbench-secret-rlbench-secret-0123")
	cfg, err := config.Load("")
	require.NoError(t, err)
	cfg.Server.Host, cfg.Server.Port = "127.0.0.1", port
	cfg.Database.Type, cfg.Database.DSN = "sqlite", "file:"+filepath.Join(t.TempDir(), "edge.db")+"?mode=rwc"
	cfg.Security.EncryptionKey, cfg.Security.JWTSecret = benchKey, "rlbench-secret"
	cfg.Observability.LogLevel = "warn"
	dbCfg := mgwdb.DatabaseConfig{Type: cfg.Database.Type, DSN: cfg.Database.DSN, MaxOpenConns: cfg.Database.MaxOpenConns,
		MaxIdleConns: cfg.Database.MaxIdleConns, ConnMaxLifetime: cfg.Database.ConnMaxLifetime, LogLevel: "silent"}
	db, err := mgwdb.Connect(dbCfg)
	require.NoError(t, err)
	require.NoError(t, mgwdb.Migrate(db))

	crypto := services.NewCryptoService(benchKey)
	apiKey, err := crypto.Encrypt("mock-upstream-key")
	require.NoError(t, err)
	created := timestamppb.New(time.Now().Add(-time.Hour))
	llm := &pb.LLMConfig{Id: llmID, Name: "Bench", Slug: benchSlug, Vendor: "openai", Endpoint: upstreamURL,
		ApiKeyEncrypted: apiKey, DefaultModel: benchModel, IsActive: true, CreatedAt: created, UpdatedAt: created,
		AllowInternalHost: true} // the mock upstream is on 127.0.0.1
	snapshot := &pb.ConfigurationSnapshot{
		Version: fmt.Sprint(time.Now().UnixNano()), Checksum: "rlbench-" + name, SnapshotTime: timestamppb.Now(),
		Llms: []*pb.LLMConfig{llm},
		Apps: []*pb.AppConfig{{Id: appID, Name: "bench", IsActive: true, LlmIds: []uint32{llmID}, CreatedAt: created, UpdatedAt: created}},
	}
	switch name {
	case "builtin-memory":
		llm.RateLimitRules = builtinRules()
		snapshot.RateLimitSettings = &pb.RateLimitSettings{Backend: "memory", FailOpen: true}
	case "builtin-redis":
		llm.RateLimitRules = builtinRules()
		enc, err := crypto.Encrypt(redisURL)
		require.NoError(t, err)
		snapshot.RateLimitSettings = &pb.RateLimitSettings{Backend: "redis", RedisUrlEncrypted: enc, FailOpen: true}
	}
	require.NoError(t, services.NewEdgeSyncService(db, "").SyncConfiguration(snapshot))

	if strings.HasPrefix(name, "plugin-") {
		cfg := map[string]any{"fail_open": true, "window_size_seconds": 60, "storage_backend": "kv", "rules": pluginRules()}
		if name == "plugin-redis" {
			cfg["storage_backend"], cfg["redis_url"] = "redis", redisURL
		}
		raw, err := json.Marshal(cfg)
		require.NoError(t, err)
		hooks, _ := json.Marshal([]string{"post_auth", "on_response"})
		p := &mgwdb.Plugin{Name: "rate-limiter-bench", Command: pluginBin, Config: raw, HookType: "post_auth",
			HookTypes: hooks, IsActive: true, ServiceScopes: []byte(`["kv.readwrite"]`)}
		require.NoError(t, db.Create(p).Error)
		require.NoError(t, db.Create(&mgwdb.LLMPlugin{LLMID: llmID, PluginID: p.ID, IsActive: true}).Error)
	}

	container, err := services.NewServiceContainer(db, cfg)
	require.NoError(t, err)
	// As cmd/microgateway does: plugins start only once the licensing
	// service is wired (Community: nothing to validate).
	lic := licensing.NewService(licensing.Config{})
	require.NoError(t, lic.Start())
	ms, ok := container.PluginManager.GetManagementServer().(interface {
		SetLicensingService(services.LicensingServiceInterface)
	})
	require.True(t, ok, "plugin management server takes no licensing service")
	ms.SetLicensingService(lic)
	// After the container: it sets up API token hashing.
	require.NoError(t, db.Create(&mgwdb.APIToken{Token: benchToken, Name: "bench", AppID: appID, IsActive: true}).Error)
	writer, err := mgwdb.OpenWriter(dbCfg, db)
	require.NoError(t, err)
	container.SetWriteDB(writer)
	container.StartAnalyticsWriter(&cfg.Analytics)
	srv, err := server.New(cfg, container, "bench", "bench", "bench")
	require.NoError(t, err)
	go func() {
		if err := srv.Start(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			t.Logf("%s: server exited: %v", name, err)
		}
	}()
	e := &edge{baseURL: fmt.Sprintf("http://127.0.0.1:%d", port), stop: func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		container.Cleanup() // stops the analytics writer before its database closes
		_ = mgwdb.Close(writer)
		_ = mgwdb.Close(db)
	}}
	waitReady(t, e, name != "baseline")
	return e
}

var chatBody = []byte(`{"model":"` + benchModel + `","messages":[{"role":"user","content":"hi"}]}`)

func newClient() *http.Client {
	return &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		MaxIdleConns: 4096, MaxIdleConnsPerHost: 4096, IdleConnTimeout: time.Minute,
	}}
}

func send(c *http.Client, url string) (int, http.Header, error) {
	req, _ := http.NewRequest(http.MethodPost, url, bytes.NewReader(chatBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+benchToken)
	resp, err := c.Do(req)
	if err != nil {
		return 0, nil, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, resp.Header, nil
}

func (e *edge) url() string { return e.baseURL + "/llm/call/" + benchSlug + "/v1/chat/completions" }

// waitReady waits until a request goes through and, for a limited
// configuration, carries the rate limit headers (the plugin sends them
// once it is loaded); a baseline answer must carry none.
func waitReady(t *testing.T, e *edge, limited bool) {
	t.Helper()
	c := newClient()
	defer c.CloseIdleConnections()
	deadline := time.Now().Add(60 * time.Second)
	last := ""
	for time.Now().Before(deadline) {
		req, _ := http.NewRequest(http.MethodPost, e.url(), bytes.NewReader(chatBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+benchToken)
		resp, err := c.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			resp.Body.Close()
			headers := resp.Header.Get("X-RateLimit-Limit") != ""
			if resp.StatusCode == http.StatusOK && headers == limited {
				return
			}
			if resp.StatusCode == http.StatusOK && headers && !limited {
				t.Fatalf("%s: the baseline answered with rate limit headers", e.baseURL)
			}
			last = fmt.Sprintf("%d (rate limit headers: %v) %s", resp.StatusCode, headers, body)
		} else {
			last = err.Error()
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatalf("%s never answered 200 with the limiter as expected (limited %v); last: %s", e.baseURL, limited, last)
}

// result is one measured period.
type result struct {
	p50, p99 time.Duration
	sent     int
	errors   int
}

// load sends rate req/s for warmup+measure, open loop, and returns the
// latency percentiles of the measured period.
func load(e *edge, rate int, warmup, measure time.Duration) result {
	c := newClient()
	defer c.CloseIdleConnections()
	interval := time.Second / time.Duration(rate)
	total := int((warmup + measure) / interval)
	skip := int(warmup / interval)
	lat := make([]time.Duration, total)
	failed := make([]bool, total)
	start := time.Now().Add(100 * time.Millisecond)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		due := start.Add(time.Duration(i) * interval)
		time.Sleep(time.Until(due))
		wg.Add(1)
		go func(i int, due time.Time) {
			defer wg.Done()
			status, _, err := send(c, e.url())
			lat[i] = time.Since(due)
			failed[i] = err != nil || status != http.StatusOK
		}(i, due)
	}
	wg.Wait()
	var ok []time.Duration
	errs := 0
	for i := skip; i < total; i++ {
		if failed[i] {
			errs++
			continue
		}
		ok = append(ok, lat[i])
	}
	slices.Sort(ok)
	pct := func(p float64) time.Duration {
		if len(ok) == 0 {
			return 0
		}
		return ok[min(len(ok)-1, int(p*float64(len(ok))))]
	}
	return result{p50: pct(0.50), p99: pct(0.99), sent: total - skip, errors: errs}
}

// TestRateLimiterLatency runs every configuration RLBENCH_RUNS times,
// interleaved, and reports p50 and p99 and what each adds to the baseline.
func TestRateLimiterLatency(t *testing.T) {
	s := loadSettings(t)
	// The plugin binary is built in a temporary directory, outside the
	// directories local plugins are allowed in.
	t.Setenv("MICROGATEWAY_ALLOW_ALL_PLUGIN_PATHS", "1")
	// Plugins learn their runtime from the gateway's environment, which a
	// deployed microgateway sets (GATEWAY_MODE) and this test does not.
	t.Setenv("PLUGIN_RUNTIME", "gateway")
	// cmd/microgateway applies the configured log level; this test does
	// not, and debug logging of every request would be measured too.
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.WarnLevel)
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	upstreamURL := upstream(t, s.upstreamDelay)

	var pluginBin, redisURL string
	for _, c := range s.configs {
		if strings.HasPrefix(c, "plugin-") && pluginBin == "" {
			pluginBin = buildPlugin(t, s.pluginDir)
		}
		if strings.HasSuffix(c, "-redis") && s.redisURL == "" {
			t.Fatalf("%s needs a Redis: set RLBENCH_REDIS_URL (scripts/ratelimit-bench.sh starts one)", c)
		}
	}
	redisURL = s.redisURL

	results := map[string][]result{}
	for run := 1; run <= s.runs; run++ {
		for _, name := range s.configs {
			e := startEdge(t, name, upstreamURL, pluginBin, redisURL)
			r := load(e, s.rate, s.warmup, s.measure)
			e.stop()
			t.Logf("run %d %-15s p50 %8s  p99 %8s  (%d requests, %d errors)", run, name, r.p50, r.p99, r.sent, r.errors)
			// A configuration that cannot keep up shows it in its error
			// count; only the baseline and the built-in limiter must not fail.
			if r.errors > 0 && !strings.HasPrefix(name, "plugin-") {
				t.Errorf("%s run %d: %d of %d requests failed", name, run, r.errors, r.sent)
			}
			results[name] = append(results[name], r)
		}
	}

	median := func(rs []result, f func(result) time.Duration) time.Duration {
		v := make([]time.Duration, len(rs))
		for i, r := range rs {
			v[i] = f(r)
		}
		slices.Sort(v)
		return v[len(v)/2]
	}
	p50 := func(r result) time.Duration { return r.p50 }
	p99 := func(r result) time.Duration { return r.p99 }
	cpu := "unknown CPU"
	if info, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(info), "\n") {
			if name, ok := strings.CutPrefix(line, "model name"); ok {
				cpu = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(name), ":"))
				break
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\nRate limiter latency: %d req/s open loop, %s warm-up + %s measured, %d runs (median of runs), upstream delay %s\n",
		s.rate, s.warmup, s.measure, s.runs, s.upstreamDelay)
	fmt.Fprintf(&b, "Machine: %s, %d CPUs, %s/%s, %s\n", cpu, runtime.NumCPU(), runtime.GOOS, runtime.GOARCH, runtime.Version())
	fmt.Fprintf(&b, "%-15s %9s %9s %11s %11s %8s\n", "configuration", "p50", "p99", "added p50", "added p99", "failed")
	base, hasBase := results["baseline"]
	for _, name := range s.configs {
		rs := results[name]
		added50, added99 := "-", "-"
		if hasBase && name != "baseline" {
			added50 = (median(rs, p50) - median(base, p50)).Round(10 * time.Microsecond).String()
			added99 = (median(rs, p99) - median(base, p99)).Round(10 * time.Microsecond).String()
		}
		failed, sent := 0, 0
		for _, r := range rs {
			failed, sent = failed+r.errors, sent+r.sent
		}
		fmt.Fprintf(&b, "%-15s %9s %9s %11s %11s %8s\n", name, median(rs, p50).Round(10*time.Microsecond), median(rs, p99).Round(10*time.Microsecond),
			added50, added99, fmt.Sprintf("%d/%d", failed, sent))
	}
	t.Log(b.String())
	if out := os.Getenv("RLBENCH_OUT"); out != "" {
		require.NoError(t, os.WriteFile(out, []byte(b.String()), 0o644))
	}
}
