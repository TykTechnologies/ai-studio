package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TykTechnologies/midsommar/microgateway/internal/config"
	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/aigateway"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// The rate-limit settings are process-wide (installRateLimitSettings), so
// these tests do not run in parallel and leave no settings behind.

func resetRateLimitSettings(t *testing.T) {
	t.Helper()
	installRateLimitSettings(nil)
	database.BumpConfigGeneration()
	t.Cleanup(func() {
		installRateLimitSettings(nil)
		database.BumpConfigGeneration()
	})
}

func identity(s string) (string, error) { return s, nil }

func edgeRule(name string, limit int) ratelimit.Rule {
	return ratelimit.Rule{
		Name: name, Enabled: true, LimitType: ratelimit.LimitRequests, LimitValue: limit,
		WindowSeconds: 60, Dimensions: []string{ratelimit.DimAppID}, CounterGroup: "group-" + name,
	}
}

// rowsWith serves loadLLM from rules per LLM id.
func rowsWith(rules map[uint][]ratelimit.Rule) func(uint) (*database.LLM, error) {
	return func(id uint) (*database.LLM, error) {
		row := &database.LLM{}
		row.ID = id
		if r, ok := rules[id]; ok {
			b, err := json.Marshal(r)
			if err != nil {
				return nil, err
			}
			row.RateLimitRules = b
		}
		return row, nil
	}
}

func TestEdgeRateLimiter_RulesOfTheLLM(t *testing.T) {
	resetRateLimitSettings(t)
	e := NewEdgeRateLimiter(rowsWith(map[uint][]ratelimit.Rule{1: {edgeRule("rpm", 1)}}), identity)
	t.Cleanup(func() { _ = e.Close() })
	ctx := context.Background()

	assert.Nil(t, e.Evaluate(ctx, &models.LLM{ID: 2}, ratelimit.Request{AppID: 1}), "an LLM without rules")
	require.Equal(t, ratelimit.Allow, e.Evaluate(ctx, &models.LLM{ID: 1}, ratelimit.Request{AppID: 1}).Decision)
	assert.Equal(t, ratelimit.Refuse, e.Evaluate(ctx, &models.LLM{ID: 1}, ratelimit.Request{AppID: 1}).Decision)
}

// Rules that cannot be read are a storage error: fail_open decides.
func TestEdgeRateLimiter_UnreadableRulesFollowFailOpen(t *testing.T) {
	broken := func(uint) (*database.LLM, error) { return nil, errors.New("disk I/O error") }
	for _, failOpen := range []bool{true, false} {
		t.Run(fmt.Sprintf("fail_open=%v", failOpen), func(t *testing.T) {
			resetRateLimitSettings(t)
			installRateLimitSettings(&pb.RateLimitSettings{Backend: "memory", FailOpen: failOpen})
			database.BumpConfigGeneration()
			e := NewEdgeRateLimiter(broken, identity)
			t.Cleanup(func() { _ = e.Close() })
			res := e.Evaluate(context.Background(), &models.LLM{ID: 1}, ratelimit.Request{AppID: 1})
			if failOpen {
				assert.Nil(t, res)
			} else {
				require.NotNil(t, res)
				assert.Equal(t, ratelimit.StorageUnavailable, res.Decision)
			}
		})
	}
}

// A Redis that cannot be reached at start-up: the edge counts in memory,
// logs why, and requests are still served.
func TestEdgeRateLimiter_UnreachableRedisFallsBackToMemory(t *testing.T) {
	resetRateLimitSettings(t)
	installRateLimitSettings(&pb.RateLimitSettings{Backend: "redis", RedisUrlEncrypted: "redis://127.0.0.1:1/0", FailOpen: true})
	database.BumpConfigGeneration()
	e := NewEdgeRateLimiter(rowsWith(map[uint][]ratelimit.Rule{1: {edgeRule("rpm", 5)}}), identity)
	t.Cleanup(func() { _ = e.Close() })

	res := e.Evaluate(context.Background(), &models.LLM{ID: 1}, ratelimit.Request{AppID: 1})
	require.NotNil(t, res)
	assert.Equal(t, ratelimit.Allow, res.Decision)
	assert.Empty(t, res.Headers[ratelimit.HeaderError], "counted in memory, not a storage error")
	assert.Equal(t, "4", res.Headers[ratelimit.HeaderRemaining])
}

// The settings are read again when other settings are installed; the same
// storage keeps its counters. (Rebuilding and closing stores is
// ratelimit.Switch's, tested there.)
func TestEdgeRateLimiter_SettingsFollowTheConfiguration(t *testing.T) {
	resetRateLimitSettings(t)
	e := NewEdgeRateLimiter(rowsWith(map[uint][]ratelimit.Rule{1: {edgeRule("rpm", 1)}}), identity)
	t.Cleanup(func() { _ = e.Close() })
	check := func() ratelimit.Decision {
		return e.Evaluate(context.Background(), &models.LLM{ID: 1}, ratelimit.Request{AppID: 1}).Decision
	}
	require.Equal(t, ratelimit.Allow, check())
	require.Equal(t, ratelimit.Refuse, check())

	// The same settings installed again (another apply): the same counters
	installRateLimitSettings(nil)
	database.BumpConfigGeneration()
	assert.Equal(t, ratelimit.Refuse, check())

	// fail_open alone changes: the same store and counters
	installRateLimitSettings(&pb.RateLimitSettings{Backend: "memory", FailOpen: false})
	assert.Equal(t, ratelimit.Refuse, check())
}

// An apply bumps the configuration generation before it installs the
// settings. A request in between must not keep the old settings for the new
// generation: the settings take effect as soon as they are installed.
func TestEdgeRateLimiter_SettingsTakeEffectWhenInstalled(t *testing.T) {
	resetRateLimitSettings(t)
	broken := func(uint) (*database.LLM, error) { return nil, errors.New("disk I/O error") }
	installRateLimitSettings(&pb.RateLimitSettings{Backend: "memory", FailOpen: true})
	database.BumpConfigGeneration()
	e := NewEdgeRateLimiter(broken, identity)
	t.Cleanup(func() { _ = e.Close() })
	evaluate := func() *ratelimit.Result {
		return e.Evaluate(context.Background(), &models.LLM{ID: 1}, ratelimit.Request{AppID: 1})
	}
	require.Nil(t, evaluate(), "fail_open: unreadable rules allow")

	database.BumpConfigGeneration() // the apply's bump, then a request
	require.Nil(t, evaluate())
	installRateLimitSettings(&pb.RateLimitSettings{Backend: "memory", FailOpen: false}) // then the install
	res := evaluate()
	require.NotNil(t, res, "the new settings apply without another configuration change")
	assert.Equal(t, ratelimit.StorageUnavailable, res.Decision)
}

// An edge built like the Microgateway, with no plugins installed, enforces
// a requests rule synced from the hub: two requests pass to the upstream,
// the third is refused with 429 and never reaches it.
func TestEdgeRateLimiter_EnforcesARuleSyncedFromTheHub(t *testing.T) {
	resetRateLimitSettings(t)
	// The hub's budget blocks are process-wide, and other tests in this
	// package leave Apps blocked. The Enterprise budget check reads them
	// before the limiter runs: start, as a new edge does, with none.
	edgeBudgetBlocks.Replace(nil)
	edgeLLMBudgetBlocks.Replace(nil)
	var upstreamCalls int
	vendor := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamCalls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"c","object":"chat.completion","created":1,"model":"gpt-4o",` +
			`"choices":[{"index":0,"message":{"role":"assistant","content":"hi"},"finish_reason":"stop"}],` +
			`"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`))
	}))
	t.Cleanup(vendor.Close)

	dbCfg := database.DatabaseConfig{Type: "sqlite", DSN: filepath.Join(t.TempDir(), "edge.db"), LogLevel: "silent"}
	db, err := database.Connect(dbCfg)
	require.NoError(t, err)
	require.NoError(t, database.Migrate(db))
	cfg := &config.Config{Security: config.SecurityConfig{EncryptionKey: "test-encryption-key-32-chars-lng"}}
	sc, err := NewServiceContainer(db, cfg)
	require.NoError(t, err)
	t.Cleanup(sc.Cleanup)

	key, err := sc.Crypto.Encrypt("vendor-key")
	require.NoError(t, err)
	now := timestamppb.New(time.Now())
	require.NoError(t, NewEdgeSyncService(db, "").SyncConfiguration(&pb.ConfigurationSnapshot{
		Version: "1", SnapshotTime: now,
		Llms: []*pb.LLMConfig{{
			Id: 70, Name: "GPT", Slug: "gpt", Vendor: "openai", Endpoint: vendor.URL + "/v1",
			ApiKeyEncrypted: key, DefaultModel: "gpt-4o", IsActive: true, CreatedAt: now, UpdatedAt: now,
			RateLimitRules: []*pb.RateLimitRule{{
				Name: "per-app", Enabled: true, Action: "enforce", LimitType: "requests", LimitValue: 2,
				WindowSeconds: 60, Dimensions: []string{"app_id"}, CounterGroup: "g-per-app",
			}},
		}},
		Apps: []*pb.AppConfig{{Id: 10, Name: "Edge App", IsActive: true, LlmIds: []uint32{70}, CreatedAt: now, UpdatedAt: now}},
	}))
	token, err := sc.AuthProvider.GenerateToken(10, "edge", []string{"api"}, time.Hour)
	require.NoError(t, err)

	adapter := NewGatewayServiceAdapter(sc.GatewayService, sc.Management, sc.AnalyticsService,
		sc.Crypto, sc.FilterService, sc.PluginService, sc.PluginManager, sc.DB)
	gw := aigateway.New(adapter, NewBudgetServiceAdapter(sc.BudgetService, sc.GatewayService), &aigateway.Config{})
	limiter := NewEdgeRateLimiter(sc.Management.GetLLM, sc.Crypto.Decrypt)
	t.Cleanup(func() { _ = limiter.Close() })
	gw.SetRateLimiter(limiter)
	require.NoError(t, gw.Reload())
	srv := httptest.NewServer(gw.Handler())
	t.Cleanup(srv.Close)

	post := func() *http.Response {
		req, err := http.NewRequest(http.MethodPost, srv.URL+"/llm/rest/gpt/v1/chat/completions",
			strings.NewReader(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`))
		require.NoError(t, err)
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		require.NoError(t, err)
		_ = resp.Body.Close()
		return resp
	}
	for i := 1; i <= 2; i++ {
		resp := post()
		require.Equal(t, http.StatusOK, resp.StatusCode, "request %d", i)
		assert.Equal(t, fmt.Sprint(2-i), resp.Header.Get("X-RateLimit-Remaining"))
	}
	resp := post()
	assert.Equal(t, http.StatusTooManyRequests, resp.StatusCode)
	assert.NotEmpty(t, resp.Header.Get("Retry-After"))
	assert.Equal(t, 2, upstreamCalls, "the refused request never reaches the upstream")
}
