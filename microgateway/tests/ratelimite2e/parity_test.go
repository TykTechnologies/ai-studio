package ratelimite2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	mgwdb "github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	coresvc "github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/driver/sqlite"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/logger"
)

// step is what a client sees of one response: what parity compares.
type step struct {
	Status     int
	Limit      string
	Remaining  string
	Reset      bool
	RetryAfter bool
	Shadow     bool
}

func (s step) String() string {
	return fmt.Sprintf("%d limit=%q remaining=%q reset=%v retry-after=%v shadow=%v", s.Status, s.Limit, s.Remaining, s.Reset, s.RetryAfter, s.Shadow)
}

func stepOf(r result) step {
	return step{Status: r.status, Limit: r.header.Get("X-RateLimit-Limit"), Remaining: r.header.Get("X-RateLimit-Remaining"),
		Reset: r.header.Get("X-RateLimit-Reset") != "", RetryAfter: r.header.Get("Retry-After") != "",
		Shadow: r.header.Get("X-RateLimit-Shadow-Breach") != ""}
}

// gateway is either side of the comparison: what the script talks to.
type gateway struct {
	post func(path, body string) result
	// held starts a stream the upstream holds; release ends it normally
	// and reads it to its end.
	held func(path string) (release func())
	up   *upstream
	// slotsReleased waits until the side's limiter has given back the
	// concurrent slots of the requests that ended. The built-in releases
	// in the handler, before the response's end reaches the client, so
	// there is nothing to wait for; the plugin releases in its response
	// phase, after the stream.
	slotsReleased func()
	// tokensCounted waits until the side's token counters hold total: both
	// add a response's tokens after it ends, without the client waiting.
	tokensCounted func(total int)
}

// paritycase is one plugin 1.2.2 rule type and the requests that show how
// it behaves.
type paritycase struct {
	name   string
	rules  []map[string]any
	script func(g gateway) []step
	// countersInRedis: the built-in side counts in Redis, where the test
	// can read its counters (see tokensCounted). The storage does not
	// change what a rule decides: both stores run the same evaluation.
	countersInRedis bool
	// shadowOnly: the rule is a log rule, whose limit headers the built-in
	// does not send (an accepted difference): only the status and the
	// shadow breach header are compared.
	shadowOnly bool
}

func pluginRule(id string, prio int, typ string, value int, dims []string, match map[string]string) map[string]any {
	r := map[string]any{"id": id, "name": id, "priority": prio, "enabled": true, "action": "enforce",
		"limit": map[string]any{"type": typ, "value": value}, "dimensions": dims,
		"created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"}
	if match != nil {
		r["match"] = match
	}
	return r
}

// sequential sends n buffered requests one by one.
func sequential(n int) func(g gateway) []step {
	return func(g gateway) []step {
		var out []step
		for i := 0; i < n; i++ {
			out = append(out, stepOf(g.post(pathLLM, chat(pathLLM, "hi", false))))
		}
		return out
	}
}

func parityCases() []paritycase {
	disabled := pluginRule("disabled", 0, "requests", 1, []string{"app_id"}, nil)
	disabled["enabled"] = false
	shadow := pluginRule("shadow", 0, "requests", 1, []string{"app_id"}, nil)
	shadow["action"] = "log"
	return []paritycase{
		{name: "requests", rules: []map[string]any{pluginRule("rpm", 0, "requests", 3, []string{"app_id"}, nil)}, script: sequential(5)},
		// Each answer is 10 tokens, counted after the response: every
		// request waits for the previous answer's tokens to be counted.
		{name: "tokens", rules: []map[string]any{pluginRule("tpm", 0, "tokens", 25, []string{"app_id"}, nil)}, countersInRedis: true,
			script: func(g gateway) []step {
				var out []step
				admitted := 0
				for i := 0; i < 5; i++ {
					st := stepOf(g.post(pathLLM, chat(pathLLM, "hi", false)))
					out = append(out, st)
					if st.Status == http.StatusOK {
						admitted++
						g.tokensCounted(10 * admitted)
					}
				}
				return out
			}},
		{name: "concurrent", rules: []map[string]any{pluginRule("conc", 0, "concurrent", 1, []string{"app_id"}, nil)},
			script: func(g gateway) []step {
				release := g.held(pathLLMStream)
				out := []step{stepOf(g.post(pathLLM, chat(pathLLM, "hi", false)))}
				release()
				g.slotsReleased()
				return append(out, sequential(2)(g)...)
			}},
		{name: "log action", rules: []map[string]any{shadow}, script: sequential(3), shadowOnly: true},
		{name: "disabled", rules: []map[string]any{disabled}, script: sequential(3)},
		{name: "match app", rules: []map[string]any{
			pluginRule("this-app", 0, "requests", 2, nil, map[string]string{"app_id": fmt.Sprint(appID)}),
			pluginRule("other-app", 1, "requests", 1, nil, map[string]string{"app_id": "999"}),
		}, script: sequential(4)},
		{name: "match model slug", rules: []map[string]any{
			pluginRule("this-llm", 0, "requests", 2, []string{"app_id"}, map[string]string{"model": llmSlug}),
			pluginRule("other-llm", 1, "requests", 1, []string{"app_id"}, map[string]string{"model": "elsewhere"}),
		}, script: sequential(4)},
		{name: "global and order", rules: []map[string]any{
			pluginRule("wide", 1, "requests", 10, []string{"global"}, nil),
			pluginRule("narrow", 0, "requests", 2, []string{"model", "app_id"}, nil),
		}, script: sequential(4)},
	}
}

// AC7: an upgrade from the Rate Limiter plugin 1.2.2. Each rule type gives
// the client the same answers (status and rate limit headers) on an edge
// running the plugin and, after Studio imported its rules (as it does at
// start), on an edge running the built-in limiter with the plugin still
// attached, as an upgraded deployment has it. There only the built-in
// counts: the plugin's hooks are skipped, its counters stay empty, and the
// edge logs the deprecation warning.
//
// The plugin edge runs a copy of the plugin whose manifest id is changed,
// as an edge of this release skips com.tyk.rate-limiter; its behavior is
// unchanged. The upgraded edge runs the plugin as built.
func TestUpgradeFromPlugin122_SameAnswersAndOnlyTheBuiltinCounts(t *testing.T) {
	asBefore := buildCommunityPlugin(t, "rate-limiter", "com.tyk.rate-limiter-e2e")
	asBuilt := buildCommunityPlugin(t, "rate-limiter", "")
	logs := edgeLogs
	for _, c := range parityCases() {
		t.Run(c.name, func(t *testing.T) {
			cfg := map[string]any{"fail_open": true, "storage_backend": "kv", "window_size_seconds": 60, "rules": c.rules}

			// Before: the edge runs the plugin.
			up := newUpstream(t)
			before := startEdge(t, up, edgeOptions{plugins: []edgePlugin{{name: "rate-limiter", bin: asBefore,
				hooks: []string{"post_auth", "on_response"}, config: cfg}}})
			warmPlugin(t, before)
			want := c.script(gateway{post: before.post, up: up, held: func(p string) func() { return before.openHeldStream(up, p) },
				slotsReleased: func() { pluginSlotsReleased(t, before) }, tokensCounted: func(n int) { pluginTokensCounted(t, before, n) }})
			before.stop()

			// After: Studio imports the plugin's rules; the edge gets them
			// from Studio, with the plugin still attached.
			s := startStudio(t, studioDB(t))
			up = newUpstream(t)
			key := hubKey(10)
			llm, app := hubLLM(t, s, up, "Limited", key)
			require.EqualValues(t, llmID, llm.ID)
			require.EqualValues(t, appID, app.ID, "the rules match on the App id the plugin edge used")
			raw, err := json.Marshal(cfg)
			require.NoError(t, err)
			var stored models.JSONMap
			require.NoError(t, json.Unmarshal(raw, &stored))
			plugin := &models.Plugin{Name: "Rate Limiter", Command: asBuilt, HookType: models.HookTypePostAuth,
				HookTypes: []string{"studio_ui", "post_auth", "on_response"}, IsActive: true, Config: stored,
				ServiceScopes: []string{"kv.readwrite"}, Manifest: map[string]any{"id": coresvc.RateLimiterPluginID, "version": "1.2.2"}}
			require.NoError(t, s.db.Create(plugin).Error)
			require.NoError(t, s.db.Create(&models.LLMPlugin{LLMID: llm.ID, PluginID: plugin.ID, IsActive: true}).Error)
			require.NoError(t, coresvc.ImportRateLimiterPlugin(s.db))
			tokensCounted := func(int) { t.Fatal("this case counts no tokens") }
			if c.countersInRedis {
				rurl := redisURL(t) // flushed
				failOpen := false
				_, err := s.svc.UpsertRateLimitSettings("", coresvc.RateLimitSettingsInput{Backend: "redis", RedisURL: rurl, FailOpen: &failOpen})
				require.NoError(t, err)
				tokensCounted = func(n int) {
					total := 0
					require.Eventually(t, func() bool { total = redisWindowTotal(t); return total == n }, 5*time.Second, 50*time.Millisecond,
						"the built-in did not count the tokens")
				}
			}

			logs.reset()
			after := startHubEdge(t, "edge-upgraded", filepath.Join(t.TempDir(), "edge.db"), s.addr, hubEdgeOptions{plugins: true})
			afterPost := func(path, body string) result { return after.post(key, path, body) }
			afterHeld := func(path string) func() {
				return heldOn(t, after.baseURL, key, up, path)
			}
			got := c.script(gateway{post: afterPost, up: up, held: afterHeld, slotsReleased: func() {}, tokensCounted: tokensCounted})

			require.Len(t, got, len(want))
			for i := range want {
				w, g := want[i], got[i]
				if c.shadowOnly {
					w, g = step{Status: w.Status, Shadow: w.Shadow}, step{Status: g.Status, Shadow: g.Shadow}
				}
				assert.Equal(t, w.String(), g.String(), "request %d: plugin 1.2.2 vs built-in", i+1)
			}
			t.Logf("plugin:   %v", want)
			t.Logf("built-in: %v", got)

			// Only the built-in counted: the plugin, loaded on the edge,
			// never ran its hooks, and said so.
			var pluginRows int64
			require.NoError(t, after.db.Model(&mgwdb.Plugin{}).Count(&pluginRows).Error)
			require.EqualValues(t, 1, pluginRows, "the plugin is attached on the upgraded edge")
			var counters int64
			require.NoError(t, after.db.Model(&mgwdb.PluginKV{}).Where("key LIKE ?", "%rl:%").Count(&counters).Error)
			assert.Zero(t, counters, "the plugin counted nothing")
			assert.Eventually(t, func() bool { return strings.Contains(logs.String(), "com.tyk.rate-limiter is deprecated") },
				5*time.Second, 50*time.Millisecond, "no deprecation warning in the edge log")
			after.stop()
			s.stop()
		})
	}
}

// warmPlugin waits until the plugin edge answers, then clears whatever the
// warm-up counted, so the script starts from zero.
func warmPlugin(t *testing.T, e *edge) {
	t.Helper()
	require.Eventually(t, func() bool {
		return e.post(pathLLM, chat(pathLLM, "warm-up", false)).status == http.StatusOK
	}, 30*time.Second, 200*time.Millisecond, "the plugin edge never answered")
	require.NoError(t, e.db.Where("key LIKE ?", "%rl:%").Delete(&mgwdb.PluginKV{}).Error)
}

// pluginSlotsReleased waits until the plugin's concurrent counters, in the
// edge's plugin KV, are back to zero.
func pluginSlotsReleased(t *testing.T, e *edge) {
	t.Helper()
	inUse := -1
	require.Eventually(t, func() bool {
		var rows []mgwdb.PluginKV
		require.NoError(t, e.db.Where("key LIKE ?", "%rl:c:%").Find(&rows).Error)
		inUse = 0
		for _, r := range rows {
			var c struct {
				Count int `json:"c"`
			}
			require.NoError(t, json.Unmarshal(r.Value, &c), "counter %s: %s", r.Key, r.Value)
			inUse += c.Count
		}
		return len(rows) > 0 && inUse == 0
	}, 10*time.Second, 20*time.Millisecond, "the plugin still holds %d concurrent slots", inUse)
}

// pluginTokensCounted waits until the plugin's window counters, in the
// edge's plugin KV, hold total tokens.
func pluginTokensCounted(t *testing.T, e *edge, total int) {
	t.Helper()
	got := -1
	require.Eventually(t, func() bool {
		got = pluginCounterTotal(t, e, "%rl:w:%")
		return got == total
	}, 10*time.Second, 20*time.Millisecond, "the plugin counted %d tokens, not %d", got, total)
}

// pluginCounterTotal sums the plugin's counters whose keys match like.
func pluginCounterTotal(t *testing.T, e *edge, like string) int {
	t.Helper()
	var rows []mgwdb.PluginKV
	require.NoError(t, e.db.Where("key LIKE ?", like).Find(&rows).Error)
	total := 0
	for _, r := range rows {
		var c struct {
			Count int `json:"c"`
		}
		require.NoError(t, json.Unmarshal(r.Value, &c), "counter %s: %s", r.Key, r.Value)
		total += c.Count
	}
	return total
}

// heldOn opens a held streaming request on base with key (openHeldStream).
func heldOn(t *testing.T, base, key string, up *upstream, path string) func() {
	e := &edge{t: t, baseURL: base, token: key}
	return e.openHeldStream(up, path)
}

func studioDB(t *testing.T) *gorm.DB {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "studio.db")+"?_busy_timeout=10000&_journal_mode=WAL&_txlock=immediate"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	t.Cleanup(func() { closeDB(db) })
	require.NoError(t, models.InitModels(db))
	return db
}

// logBuffer collects what the process logs through zerolog's global logger.
type logBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBuffer) reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf.Reset()
}
