package services

import (
	"context"
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/microgateway/internal/database"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/rs/zerolog/log"
)

// EdgeRateLimiter is the Microgateway's built-in rate limiter (TAS-50), the
// proxy's RateLimiter. Each LLM's rules come from its stored row, cached
// until the configuration changes. The counters are kept in the store the
// installed settings name, looked up again whenever other settings are
// installed (not on the configuration generation: an apply bumps that
// before it installs the settings); other storage rebuilds the store at
// runtime (ratelimit.Switch).
type EdgeRateLimiter struct {
	loadLLM func(id uint) (*database.LLM, error)
	decrypt func(string) (string, error)
	rules   *database.GenCache[uint, []ratelimit.Rule]
	sw      *ratelimit.Switch
	current atomic.Pointer[edgeLimiter]
}

// edgeLimiter is the limiter for the installed settings it records.
type edgeLimiter struct {
	settings *pb.RateLimitSettings
	failOpen bool
	lim      *ratelimit.Limiter
}

// NewEdgeRateLimiter returns the edge's rate limiter. loadLLM reads an LLM's
// stored row; decrypt decrypts the Redis URL and password of the installed
// settings. The counter store is built on the first request.
func NewEdgeRateLimiter(loadLLM func(id uint) (*database.LLM, error), decrypt func(string) (string, error)) *EdgeRateLimiter {
	return &EdgeRateLimiter{
		loadLLM: loadLLM,
		decrypt: decrypt,
		rules:   database.NewGenCache[uint, []ratelimit.Rule](),
		sw:      ratelimit.NewSwitch(),
	}
}

// Evaluate implements proxy.RateLimiter: it checks llm's rules for req. A
// nil Result means the LLM has no rules.
func (e *EdgeRateLimiter) Evaluate(ctx context.Context, llm *models.LLM, req ratelimit.Request) *ratelimit.Result {
	rules, err := e.rules.Load(llm.ID, func() ([]ratelimit.Rule, error) {
		row, err := e.loadLLM(llm.ID)
		if err != nil {
			return nil, err
		}
		return row.RateLimitRuleSet()
	})
	cur := e.limiter()
	if err != nil {
		// Rules that cannot be read are a storage error: fail_open decides.
		log.Error().Err(err).Uint("llm_id", llm.ID).Msg("Rate limiting: cannot read the LLM's rules")
		if cur.failOpen {
			return nil
		}
		return &ratelimit.Result{Decision: ratelimit.StorageUnavailable}
	}
	if len(rules) == 0 {
		return nil
	}
	return cur.lim.Evaluate(ctx, rules, req)
}

// limiter is the limiter for the installed settings. Every install stores
// a new settings value, so comparing the pointer catches each one.
func (e *EdgeRateLimiter) limiter() *edgeLimiter {
	settings := installedRateLimitSettings.Load()
	if cur := e.current.Load(); cur != nil && cur.settings == settings {
		return cur
	}
	s := rateLimitStorageOf(settings, e.decrypt)
	cur := &edgeLimiter{settings: settings, failOpen: s.FailOpen, lim: e.sw.Limiter(ratelimit.Storage{
		Backend: s.Backend, RedisURL: s.RedisURL, RedisPassword: s.RedisPassword, FailOpen: s.FailOpen,
	})}
	e.current.Store(cur)
	return cur
}

// Close closes the counter store (the Redis pool) at shutdown. A nil
// limiter has none.
func (e *EdgeRateLimiter) Close() error {
	if e == nil {
		return nil
	}
	e.current.Store(nil)
	return e.sw.Close()
}
