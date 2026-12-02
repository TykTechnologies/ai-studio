package services_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/containers"
	"github.com/TykTechnologies/midsommar/v2/pkg/testinfra/pgtest"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/services"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/redis/go-redis/v9"
)

// pluginRule is a rule as the Rate Limiter plugin 1.2.2 stores it.
func pluginRule(id, name string, prio int, typ string, value int, dims []string, match map[string]string) map[string]any {
	r := map[string]any{"id": id, "name": name, "priority": prio, "enabled": true, "action": "enforce",
		"limit": map[string]any{"type": typ, "value": value}, "dimensions": dims,
		"created_at": "2026-11-01T00:00:00Z", "updated_at": "2026-11-01T00:00:00Z"}
	if match != nil {
		r["match"] = match
	}
	return r
}

// installRateLimiter creates a 1.2.2-shaped plugin install attached to llms.
func installRateLimiter(t *testing.T, db *gorm.DB, name, namespace string, config map[string]any, llms ...*models.LLM) *models.Plugin {
	t.Helper()
	p := &models.Plugin{Name: name, Command: "file:///plugins/rate-limiter", HookType: models.HookTypePostAuth,
		HookTypes: []string{"studio_ui", "post_auth", "on_response"}, IsActive: true, Namespace: namespace,
		Config: config, Manifest: map[string]any{"id": services.RateLimiterPluginID, "version": "1.2.2"}}
	require.NoError(t, db.Create(p).Error)
	for _, l := range llms {
		require.NoError(t, db.Create(&models.LLMPlugin{LLMID: l.ID, PluginID: p.ID, IsActive: true}).Error)
	}
	return p
}

func rulesByName(t *testing.T, db *gorm.DB, llmID uint) map[string]models.LLMRateLimitRule {
	t.Helper()
	rules, err := models.ListLLMRateLimitRules(db, llmID)
	require.NoError(t, err)
	out := map[string]models.LLMRateLimitRule{}
	for _, r := range rules {
		out[r.Name] = r
	}
	return out
}

func TestImportRateLimiterPlugin_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a := rlLLM(t, db, "Import A "+string(e), "")
		b := rlLLM(t, db, "Import B "+string(e), "")
		slugA := models.LLMRouteSlug(a.Name)

		disabled := pluginRule("r-disabled", "disabled", 6, "requests", 5, []string{"app_id"}, nil)
		disabled["enabled"] = false
		shadow := pluginRule("r-log", "log only", 5, "requests", 50, []string{"user_id"}, nil)
		shadow["action"] = "log"
		cfg := map[string]any{
			"fail_open": false, "storage_backend": "redis", "redis_url": "redis://rl:6379/0",
			"redis_password": "$SECRET/RL_REDIS", "window_size_seconds": 120,
			"rules": []any{
				pluginRule("r-tokens", "tokens per model", 2, "tokens", 1000, []string{"model", "app_id"}, nil),
				pluginRule("r-app", "per app", 1, "requests", 2, []string{"app_id"}, nil),
				pluginRule("r-conc", "global in flight", 3, "concurrent", 4, []string{"global"}, nil),
				pluginRule("r-only-a", "only A by slug", 4, "requests", 9, nil, map[string]string{"model": slugA}),
				pluginRule("r-only-b", "only B by id", 4, "requests", 9, []string{"user_id"}, map[string]string{"llm_id": fmt.Sprint(b.ID), "app_id": "7"}),
				shadow, disabled,
				pluginRule(strings.Repeat("x", 65), "long id", 7, "requests", 1, []string{"app_id"}, nil),
			},
		}
		p := installRateLimiter(t, db, "Rate Limiter "+string(e), "", cfg, a, b)

		require.NoError(t, services.ImportRateLimiterPlugin(db))

		onA, onB := rulesByName(t, db, a.ID), rulesByName(t, db, b.ID)
		assert.Len(t, onA, 7, "every rule but B's own")
		assert.Len(t, onB, 7, "every rule but A's own")
		assert.NotContains(t, onA, "only B by id")
		assert.NotContains(t, onB, "only A by slug")
		long := onA["long id"]
		assert.Regexp(t, "^plg-[0-9a-f]{32}$", long.CounterGroup, "an id over 64 characters gets a group derived from it")
		assert.Equal(t, long.CounterGroup, onB["long id"].CounterGroup)

		app := onA["per app"]
		assert.Equal(t, "r-app", app.CounterGroup)
		assert.Equal(t, 0, app.Position, "priority order")
		assert.Equal(t, 120, app.WindowSeconds, "the plugin's window")
		assert.Equal(t, "requests", app.LimitType)
		assert.True(t, app.Enabled)
		assert.Equal(t, onB["per app"].CounterGroup, app.CounterGroup, "copies share the counter group")

		tokens := onA["tokens per model"]
		assert.Equal(t, 1, tokens.Position)
		assert.ElementsMatch(t, []string{"llm_slug", "app_id"}, tokens.Dimensions, "model was the LLM slug")
		conc := onA["global in flight"]
		assert.Equal(t, 0, conc.WindowSeconds)
		assert.Equal(t, []string{"global"}, conc.Dimensions)
		onlyA := onA["only A by slug"]
		assert.Empty(t, onlyA.Match, "the slug match only chose the LLM")
		assert.Equal(t, []string{"llm_slug"}, onlyA.Dimensions)
		assert.Equal(t, map[string]string{"app_id": "7"}, onB["only B by id"].Match)
		assert.Equal(t, models.RateLimitActionLog, onA["log only"].Action)
		assert.False(t, onA["disabled"].Enabled)

		// Every copy is valid as a rule set.
		for _, id := range []uint{a.ID, b.ID} {
			rules, err := models.ListLLMRateLimitRules(db, id)
			require.NoError(t, err)
			engine := make([]ratelimit.Rule, len(rules))
			for i := range rules {
				engine[i] = services.RateLimitRuleToEngine(&rules[i])
			}
			require.NoError(t, ratelimit.ValidateRules(engine))
		}

		// One counter for the per-App rule across both LLMs, as the plugin.
		store := ratelimit.NewMemoryStore()
		t.Cleanup(func() { store.Close() })
		lim := ratelimit.New(store, true)
		only := func(llm *models.LLM) []ratelimit.Rule {
			r := rulesByName(t, db, llm.ID)["per app"]
			return []ratelimit.Rule{services.RateLimitRuleToEngine(&r)}
		}
		ctx := context.Background()
		q := ratelimit.Request{AppID: 1}
		assert.Equal(t, ratelimit.Allow, lim.Evaluate(ctx, only(a), q).Decision)
		assert.Equal(t, ratelimit.Allow, lim.Evaluate(ctx, only(b), q).Decision)
		assert.Equal(t, ratelimit.Refuse, lim.Evaluate(ctx, only(a), q).Decision, "the third request across both LLMs is over the shared limit of 2")

		// Settings row for the plugin's namespace, reference intact.
		s, err := models.GetRateLimitSettings(db, "")
		require.NoError(t, err)
		assert.Equal(t, "redis", s.Backend)
		assert.Equal(t, "redis://rl:6379/0", s.RedisURL)
		assert.Equal(t, "$SECRET/RL_REDIS", s.RedisPassword)
		assert.False(t, s.FailOpen)

		// The plugin's configuration is left in place.
		var stored models.Plugin
		require.NoError(t, db.First(&stored, p.ID).Error)
		assert.Len(t, stored.Config["rules"], 8)

		// A second start does nothing, even after an administrator deleted
		// an imported rule.
		version, err := models.LLMRateLimitRulesVersion(db, a.ID)
		require.NoError(t, err)
		_, err = models.ReplaceLLMRateLimitRules(db, a.ID, version, nil)
		require.NoError(t, err)
		require.NoError(t, services.ImportRateLimiterPlugin(db))
		assert.Empty(t, rulesByName(t, db, a.ID))
		assert.Len(t, rulesByName(t, db, b.ID), 7)
	})
}

// A run that failed part way is retried without duplicates; rules come
// from the plugin's KV when its configuration has none; a namespace that
// has settings keeps them; with no plugin installed nothing happens.
func TestImportRateLimiterPlugin_RetryKVAndNamespaces_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		require.NoError(t, services.ImportRateLimiterPlugin(db), "no plugin: a no-op")
		var n int64
		require.NoError(t, db.Model(&models.RateLimitSettings{}).Count(&n).Error)
		assert.Zero(t, n)

		ns := "eu-" + string(e)
		a := rlLLM(t, db, "KV A "+string(e), ns)
		b := rlLLM(t, db, "KV B "+string(e), ns)
		p := installRateLimiter(t, db, "Rate Limiter KV "+string(e), ns, map[string]any{"storage_backend": "kv", "window_size_seconds": 5}, a, b)
		rs, err := json.Marshal(map[string]any{"version": 3, "rules": []any{
			pluginRule("kv-1", "from kv", 1, "requests", 3, []string{"app_id"}, nil)}})
		require.NoError(t, err)
		require.NoError(t, db.Create(&models.PluginData{PluginID: p.ID, PluginName: p.Name, DataKey: "rules", DataValue: rs}).Error)

		// A previous run imported onto A, then stopped before B and the marker.
		copyOnA := models.LLMRateLimitRule{Name: "from kv", Enabled: true, Action: "enforce", LimitType: "requests",
			LimitValue: 3, WindowSeconds: 10, Dimensions: []string{"app_id"}, CounterGroup: "kv-1"}
		_, err = models.ReplaceLLMRateLimitRules(db, a.ID, 0, []models.LLMRateLimitRule{copyOnA})
		require.NoError(t, err)
		// An administrator already saved settings for the namespace.
		require.NoError(t, db.Create(&models.RateLimitSettings{Namespace: ns, Backend: "memory", FailOpen: true}).Error)

		require.NoError(t, services.ImportRateLimiterPlugin(db))
		onA, onB := rulesByName(t, db, a.ID), rulesByName(t, db, b.ID)
		assert.Len(t, onA, 1, "no duplicate on retry")
		require.Contains(t, onB, "from kv", "rules read from the plugin's KV")
		assert.Equal(t, 10, onB["from kv"].WindowSeconds, "the plugin's clamp to 10 s")
		assert.Equal(t, "kv-1", onB["from kv"].CounterGroup)
		s, err := models.GetRateLimitSettings(db, ns)
		require.NoError(t, err)
		assert.Equal(t, "memory", s.Backend, "existing settings are kept")
	})
}

// Plugin 1.2.2 enforced hand-written rules without an id, so they are
// imported, each with a group of its own (not one counter shared by every
// id-less rule, as the plugin's keys did by accident) that all its copies
// share and that a retry after a partial failure finds again.
func TestImportRateLimiterPlugin_RulesWithoutID_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		a := rlLLM(t, db, "NoID A "+string(e), "")
		b := rlLLM(t, db, "NoID B "+string(e), "")
		p := installRateLimiter(t, db, "Rate Limiter NoID "+string(e), "", map[string]any{"rules": []any{
			pluginRule("", "first", 1, "requests", 3, []string{"app_id"}, nil),
			pluginRule("", "second", 2, "requests", 3, []string{"app_id"}, nil),
		}}, a, b)

		require.NoError(t, services.ImportRateLimiterPlugin(db))
		onA, onB := rulesByName(t, db, a.ID), rulesByName(t, db, b.ID)
		require.Len(t, onA, 2)
		require.Len(t, onB, 2)
		first, second := onA["first"].CounterGroup, onA["second"].CounterGroup
		assert.Regexp(t, "^plg-[0-9a-f]{32}$", first)
		assert.NotEqual(t, first, second, "each id-less rule counts on its own")
		assert.Equal(t, first, onB["first"].CounterGroup, "copies of one rule share its group")

		// A run that failed part way: B's copies and the marker never made it.
		_, err := models.ReplaceLLMRateLimitRules(db, b.ID, mustVersion(t, db, b.ID), nil)
		require.NoError(t, err)
		require.NoError(t, db.Unscoped().Where("plugin_id = ? AND data_key = ?", p.ID, "tas50_builtin_import").Delete(&models.PluginData{}).Error)

		require.NoError(t, services.ImportRateLimiterPlugin(db))
		onA, onB = rulesByName(t, db, a.ID), rulesByName(t, db, b.ID)
		assert.Len(t, onA, 2, "no duplicates on retry")
		require.Len(t, onB, 2)
		assert.Equal(t, first, onB["first"].CounterGroup, "the retry gives the same groups")
		assert.Equal(t, second, onB["second"].CounterGroup)
		rules, err := models.ListLLMRateLimitRules(db, a.ID)
		require.NoError(t, err)
		assert.Len(t, rules, 2)
	})
}

func mustVersion(t *testing.T, db *gorm.DB, llmID uint) int64 {
	t.Helper()
	v, err := models.LLMRateLimitRulesVersion(db, llmID)
	require.NoError(t, err)
	return v
}

// A Redis password that stays unresolved on the hub (a reference to no
// secret or to an unlisted variable, percent-encoded in the URL included, or
// the refused marker) is never sent to Redis. The rest of the install is
// imported, but it is not marked: the rules only Redis holds are tried again
// at the next start, and a re-run duplicates nothing. Port 1 refuses
// connections, so nothing here could have read from Redis anyway.
func TestImportRateLimiterPlugin_UnresolvedRedisPassword_Postgres(t *testing.T) {
	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		for i, cfg := range []map[string]any{
			{"redis_url": "redis://:%24SECRET%2FNO_SUCH_SECRET@127.0.0.1:1/0"},
			{"redis_url": "redis://:%24ENV%2FNOT_LISTED@127.0.0.1:1/0"},
			{"redis_url": "redis://127.0.0.1:1/0", "redis_password": "$SECRET/NO_SUCH_SECRET"},
			{"redis_url": "redis://:refused-credential-reference@127.0.0.1:1/0"},
			{"redis_url": "redis://127.0.0.1:1/0"}, // resolves, does not answer
		} {
			cfg["storage_backend"] = "redis"
			cfg["rules"] = []any{}
			ns := fmt.Sprintf("ns-%d", i)
			llm := rlLLM(t, db, fmt.Sprintf("Unresolved %d %s", i, e), ns)
			p := installRateLimiter(t, db, fmt.Sprintf("Rate Limiter unresolved %d %s", i, e), ns, cfg, llm)
			for run := 0; run < 2; run++ {
				require.NoError(t, services.ImportRateLimiterPlugin(db))
				var marker models.PluginData
				assert.ErrorIs(t, marker.GetByKey(db, p.ID, "tas50_builtin_import"), gorm.ErrRecordNotFound, "case %d: not marked, retried at the next start", i)
				var n int64
				require.NoError(t, db.Model(&models.RateLimitSettings{}).Where("namespace = ?", ns).Count(&n).Error)
				assert.EqualValues(t, 1, n, "case %d: the settings are imported once", i)
				assert.Empty(t, rulesByName(t, db, llm.ID), "case %d", i)
			}
		}
	})
}

// A 1.2.x install on the Redis backend whose rules are only in Redis (its
// own reconcile never ran) is imported from there, with the password the
// hub resolves from its $SECRET/ reference. It needs a Redis
// container: skipped with -short, unless RATELIMIT_E2E_REQUIRED is set (the
// Go Postgres Tests job).
func TestImportRateLimiterPlugin_RedisCopy_Postgres(t *testing.T) {
	if testing.Short() {
		if os.Getenv("RATELIMIT_E2E_REQUIRED") != "" {
			t.Fatal("RATELIMIT_E2E_REQUIRED is set: this test must not run with -short")
		}
		t.Skip("needs a Redis container; skipped in -short mode")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	rc, err := containers.NewRedisContainer(ctx, &containers.RedisConfig{Password: "rl-redis-pw"})
	require.NoError(t, err)
	t.Cleanup(func() { _ = rc.Close(context.Background()) })

	pgtest.ForEachEngine(t, func(t *testing.T, e pgtest.Engine, db *gorm.DB) {
		// The password is a $SECRET/ reference the hub resolves.
		t.Setenv("TYK_AI_SECRET_KEY", "rate-limit-import-test")
		secrets.SetDBRef(db)
		require.NoError(t, secrets.CreateSecret(db, &secrets.Secret{VarName: "RL_REDIS_PW_" + strings.ToUpper(string(e)), Value: "rl-redis-pw"}))
		url := "redis://" + rc.Addr() + "/0"
		if e != pgtest.SQLite {
			url = "redis://" + rc.Addr() + "/1"
		}
		opt, err := redis.ParseURL(url)
		require.NoError(t, err)
		opt.Password = "rl-redis-pw"
		c := redis.NewClient(opt)
		defer c.Close()
		rs, err := json.Marshal(map[string]any{"version": 1, "rules": []any{
			pluginRule("redis-1", "from redis", 1, "requests", 4, []string{"app_id"}, nil)}})
		require.NoError(t, err)
		require.NoError(t, c.Set(context.Background(), "rules", rs, 0).Err())

		llm := rlLLM(t, db, "Redis copy "+string(e), "")
		p := installRateLimiter(t, db, "Rate Limiter Redis "+string(e), "", map[string]any{"storage_backend": "redis", "redis_url": url,
			"redis_password": "$SECRET/RL_REDIS_PW_" + strings.ToUpper(string(e))}, llm)
		require.NoError(t, services.ImportRateLimiterPlugin(db))
		var marker models.PluginData
		require.NoError(t, marker.GetByKey(db, p.ID, "tas50_builtin_import"), "read from Redis: marked")
		got := rulesByName(t, db, llm.ID)
		require.Contains(t, got, "from redis")
		assert.Equal(t, "redis-1", got["from redis"].CounterGroup)
	})
}
