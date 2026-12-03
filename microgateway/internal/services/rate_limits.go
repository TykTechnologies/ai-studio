package services

import (
	"sync/atomic"

	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	pb "github.com/TykTechnologies/midsommar/v2/proto"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/rs/zerolog/log"
	"google.golang.org/protobuf/proto"
)

// Built-in rate limiting on the edge (TAS-50, features/RateLimiting.md).
// Each LLM's rules arrive on its LLMConfig and are stored with the LLM
// (database.LLM.RateLimitRules, read with RateLimitRuleSet). The counter
// storage settings of the edge's namespace arrive once per snapshot and are
// held in memory, installed after each apply; an edge restarted without a
// control plane applies its stored snapshot again, which installs them
// again. A snapshot without settings removes them: the edge counts in
// memory.

// rateLimitRulesFromSnapshot converts a snapshot LLM's rules to the stored
// form, pkg/ratelimit rules.
func rateLimitRulesFromSnapshot(in []*pb.RateLimitRule) []ratelimit.Rule {
	out := make([]ratelimit.Rule, 0, len(in))
	for _, r := range in {
		if r == nil {
			continue
		}
		out = append(out, ratelimit.Rule{
			Name: r.Name, Enabled: r.Enabled, Action: ratelimit.Action(r.Action),
			LimitType: ratelimit.LimitType(r.LimitType), LimitValue: int(r.LimitValue),
			WindowSeconds: int(r.WindowSeconds), Models: r.Models, Match: r.Match,
			Dimensions: r.Dimensions, CounterGroup: r.CounterGroup, Position: int(r.Position),
		})
	}
	return out
}

// installedRateLimitSettings is the settings of the snapshot last applied;
// nil when it had none.
var installedRateLimitSettings atomic.Pointer[pb.RateLimitSettings]

// installRateLimitSettings holds a snapshot's rate-limit settings (a copy),
// or none.
func installRateLimitSettings(s *pb.RateLimitSettings) {
	if s == nil {
		installedRateLimitSettings.Store(nil)
		return
	}
	installedRateLimitSettings.Store(proto.Clone(s).(*pb.RateLimitSettings))
}

// RateLimitStorage is how this edge stores its rate-limit counters.
type RateLimitStorage struct {
	// Backend is memory or redis.
	Backend       string
	RedisURL      string
	RedisPassword string
	FailOpen      bool
}

// InstalledRateLimitStorage returns the rate-limit storage of the snapshot
// last applied, its URL and password decrypted with decrypt. Without
// settings, the edge counts in memory, failing open. A Redis URL or
// password that does not decrypt, or that the hub refused
// (secrets.RefusedCredential), is never used: the edge counts in memory and
// logs why (the settings' fail_open still applies).
func InstalledRateLimitStorage(decrypt func(string) (string, error)) RateLimitStorage {
	return rateLimitStorageOf(installedRateLimitSettings.Load(), decrypt)
}

// rateLimitStorageOf is InstalledRateLimitStorage for settings s.
func rateLimitStorageOf(s *pb.RateLimitSettings, decrypt func(string) (string, error)) RateLimitStorage {
	if s == nil {
		return RateLimitStorage{Backend: "memory", FailOpen: true}
	}
	out := RateLimitStorage{Backend: s.Backend, FailOpen: s.FailOpen}
	if out.Backend != "redis" {
		out.Backend = "memory"
		return out
	}
	url, ok := decryptRateLimitValue(decrypt, s.RedisUrlEncrypted)
	if !ok || url == "" {
		log.Error().Str("namespace", s.Namespace).Msg("Rate limiting: the Redis URL from the control plane is unusable (refused or does not decrypt); counting in memory")
		return RateLimitStorage{Backend: "memory", FailOpen: s.FailOpen}
	}
	password, ok := decryptRateLimitValue(decrypt, s.RedisPasswordEncrypted)
	if !ok {
		log.Error().Str("namespace", s.Namespace).Msg("Rate limiting: the Redis password from the control plane is unusable (refused or does not decrypt); counting in memory")
		return RateLimitStorage{Backend: "memory", FailOpen: s.FailOpen}
	}
	out.RedisURL, out.RedisPassword = url, password
	return out
}

// decryptRateLimitValue decrypts an encrypted value; ok is false for one
// that does not decrypt or that the hub refused. An empty value is "".
func decryptRateLimitValue(decrypt func(string) (string, error), encrypted string) (string, bool) {
	if encrypted == "" {
		return "", true
	}
	v, err := decrypt(encrypted)
	if err != nil || v == secrets.RefusedCredential {
		return "", false
	}
	return v, true
}
