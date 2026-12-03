package services

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/redis/go-redis/v9"
)

// One-time import of the Rate Limiter plugin (com.tyk.rate-limiter 1.2.x)
// into built-in rate limiting (TAS-50, features/RateLimiting.md). At start-up,
// under the migration lock, each install of the plugin not imported yet has
// its rules copied onto every LLM it is attached to and its storage settings
// made the settings row of its namespace. The plugin's configuration is left
// as it is, so edges older than this release keep enforcing through it.
//
// Outcomes stay the same: a copy is made only for an LLM the rule could
// match (a match on llm_id or model, which was the LLM's slug, decides
// that and is dropped from the copy); the model and llm_id dimensions
// become llm_slug; the plugin's window, order (priority) and enabled state
// are kept; and every copy of a rule has the plugin rule's id as its
// counter group (rateLimiterCounterGroup for a rule without a usable id), so the copies count together as the plugin's one rule
// did. A rule of a plugin, or on an attachment, that is not active is
// imported disabled: it did not count before either.
//
// Each install is marked as imported in the plugin's own storage once all
// its copies are in, so a later start does nothing, and a rule an
// administrator deleted is not brought back. A start that failed part way
// retries: a copy already on an LLM (same counter group) is not made again.

// RateLimiterPluginID is the Rate Limiter plugin's manifest id.
const RateLimiterPluginID = "com.tyk.rate-limiter"

// rateLimiterImportedKey is the plugin storage key marking an install as
// imported.
const rateLimiterImportedKey = "tas50_builtin_import"

// rateLimiterRulesKey is where the plugin keeps its rule set (its KV, and
// the Redis copy of 1.2.x before its own reconcile moved it).
const rateLimiterRulesKey = "rules"

// pluginRateLimitRule is a rule as the plugin stores it.
type pluginRateLimitRule struct {
	ID         string            `json:"id"`
	Name       string            `json:"name"`
	Match      map[string]string `json:"match"`
	Dimensions []string          `json:"dimensions"`
	Limit      struct {
		Type  string `json:"type"`
		Value int    `json:"value"`
	} `json:"limit"`
	Action   string `json:"action"`
	Enabled  bool   `json:"enabled"`
	Priority int    `json:"priority"`

	// group is the counter group of the rule's copies
	// (rateLimiterCounterGroup).
	group string
}

// pluginRateLimitConfig is the plugin's configuration.
type pluginRateLimitConfig struct {
	FailOpen          *bool                 `json:"fail_open"`
	StorageBackend    string                `json:"storage_backend"`
	RedisURL          string                `json:"redis_url"`
	RedisPassword     string                `json:"redis_password"`
	WindowSizeSeconds int                   `json:"window_size_seconds"`
	Rules             []pluginRateLimitRule `json:"rules"`
}

// ImportRateLimiterPlugin imports every install of the Rate Limiter plugin
// not imported yet. An install that cannot be imported is logged and left
// unmarked, to be tried again at the next start; the others are imported.
func ImportRateLimiterPlugin(db *gorm.DB) error {
	var plugins []models.Plugin
	if err := db.Order("id").Find(&plugins).Error; err != nil {
		return fmt.Errorf("list plugins: %w", err)
	}
	for i := range plugins {
		p := &plugins[i]
		if id, _ := p.Manifest["id"].(string); id != RateLimiterPluginID {
			continue
		}
		var marker models.PluginData
		err := marker.GetByKey(db, p.ID, rateLimiterImportedKey)
		if err == nil {
			continue
		}
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return fmt.Errorf("plugin %d: read import marker: %w", p.ID, err)
		}
		n, redisErr, err := importRateLimiterInstall(db, p)
		if err != nil {
			logger.Errorf("Rate Limiter plugin %d (%q): rules not imported into built-in rate limiting, tried again at the next start: %v", p.ID, p.Name, err)
			continue
		}
		if redisErr != nil {
			// What else the install had is imported; the rules only Redis
			// holds are tried again at every start until it answers.
			logger.Warnf("Rate Limiter plugin %d (%q): the rules a 1.2.x plugin kept in Redis could not be read (%v); its other settings are imported, and its rules are tried again at the next start", p.ID, p.Name, redisErr)
			continue
		}
		mark := &models.PluginData{PluginID: p.ID, PluginName: p.Name, DataKey: rateLimiterImportedKey,
			DataValue: []byte(time.Now().UTC().Format(time.RFC3339))}
		if _, err := mark.Upsert(db); err != nil {
			return fmt.Errorf("plugin %d: write import marker: %w", p.ID, err)
		}
		logger.Infof("Rate Limiter plugin %d (%q): imported %d rule copies into built-in rate limiting; the plugin's configuration is left in place for older edges", p.ID, p.Name, n)
	}
	return nil
}

// importRateLimiterInstall imports one install and returns the number of
// rule copies made. redisErr reports rules that are only in Redis and could
// not be read from there: the rest is imported, and the install is not
// marked, so they are tried again.
func importRateLimiterInstall(db *gorm.DB, p *models.Plugin) (copies int, redisErr, err error) {
	cfg, err := rateLimiterConfig(p)
	if err != nil {
		return 0, nil, err
	}
	rules := cfg.Rules
	if len(rules) == 0 {
		if rules, err = rateLimiterKVRules(db, p.ID); err != nil {
			return 0, nil, err
		}
	}
	if len(rules) == 0 && cfg.StorageBackend == models.RateLimitBackendRedis && cfg.RedisURL != "" {
		rules, redisErr = rateLimiterRedisRules(cfg)
	}
	if err := importRateLimiterSettings(db, p, cfg); err != nil {
		return 0, redisErr, err
	}
	if len(rules) == 0 {
		return 0, redisErr, nil
	}
	for i := range rules {
		rules[i].group = rateLimiterCounterGroup(p, i, rules[i])
	}
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Priority < rules[j].Priority })

	window := cfg.WindowSizeSeconds
	switch {
	case window == 0:
		window = ratelimit.DefaultWindowSeconds
	case window < ratelimit.MinWindowSeconds:
		window = ratelimit.MinWindowSeconds
	case window > ratelimit.MaxWindowSeconds:
		window = ratelimit.MaxWindowSeconds
	}

	var attachments []models.LLMPlugin
	if err := db.Preload("LLM").Where("plugin_id = ?", p.ID).Order("llm_id").Find(&attachments).Error; err != nil {
		return 0, redisErr, fmt.Errorf("list attached LLMs: %w", err)
	}
	for _, a := range attachments {
		if a.LLM == nil || a.LLM.ID == 0 {
			continue // a deleted LLM keeps its attachment row
		}
		n, err := importRateLimiterRulesOnto(db, a.LLM, rules, window, p.IsActive && a.IsActive)
		if err != nil {
			return copies, redisErr, fmt.Errorf("LLM %d: %w", a.LLM.ID, err)
		}
		copies += n
	}
	return copies, redisErr, nil
}

// rateLimiterCounterGroup is the counter group of a plugin rule's copies:
// its id, shared by every copy. Plugin 1.2.2 enforced a hand-written rule
// without an id, and one with an id too long for a counter group, so they
// are imported too, logged, with a group of their own: the same on every
// run (a retry finds the copies it made), different for every rule (the
// plugin's accidental sharing of one counter by rules without an id is not
// kept).
func rateLimiterCounterGroup(p *models.Plugin, index int, r pluginRateLimitRule) string {
	switch {
	case r.ID == "":
		sum := sha256.Sum256([]byte(fmt.Sprintf("plugin:%d:rule:%d:%s", p.ID, index, r.Name)))
		logger.Warnf("Rate Limiter plugin %d: rule %q has no id; imported with a counter group of its own", p.ID, r.Name)
		return "plg-" + hex.EncodeToString(sum[:16])
	case len(r.ID) > 64:
		sum := sha256.Sum256([]byte(r.ID))
		logger.Warnf("Rate Limiter plugin %d: rule %q has an id longer than 64 characters; imported with a counter group derived from it", p.ID, r.Name)
		return "plg-" + hex.EncodeToString(sum[:16])
	}
	return r.ID
}

// rateLimiterConfig reads the plugin's stored configuration (an object, or
// a "config" key holding its JSON, as the plugin also accepts).
func rateLimiterConfig(p *models.Plugin) (*pluginRateLimitConfig, error) {
	var cfg pluginRateLimitConfig
	raw := p.Config
	if nested, ok := raw["config"].(string); ok && nested != "" {
		if err := json.Unmarshal([]byte(nested), &cfg); err != nil {
			return nil, fmt.Errorf("plugin configuration: %w", err)
		}
		return &cfg, nil
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("plugin configuration: %w", err)
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, fmt.Errorf("plugin configuration: %w", err)
	}
	return &cfg, nil
}

// rateLimiterKVRules reads the rule set from the plugin's KV.
func rateLimiterKVRules(db *gorm.DB, pluginID uint) ([]pluginRateLimitRule, error) {
	var row models.PluginData
	err := row.GetByKey(db, pluginID, rateLimiterRulesKey)
	if errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && len(row.DataValue) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the plugin's stored rules: %w", err)
	}
	return decodeRateLimiterRuleSet(row.DataValue)
}

// rateLimiterRedisRules reads the rule set 1.2.x kept in Redis on the redis
// backend before its own reconcile moved it to the KV. The password used,
// the setting's or the URL's own, is resolved as the hub resolves every
// reference; one that stays unresolved (or the refused marker) is never sent
// to Redis. A refusal or a failed read is an error: the caller imports the
// rest and tries these rules again at the next start. Errors never carry the
// URL, which may hold a password.
func rateLimiterRedisRules(cfg *pluginRateLimitConfig) ([]pluginRateLimitRule, error) {
	opt, err := redis.ParseURL(cfg.RedisURL)
	if err != nil {
		return nil, errors.New("the plugin's redis_url does not parse")
	}
	if cfg.RedisPassword != "" {
		opt.Password = cfg.RedisPassword
	}
	// The URL's own password is decoded here, so a percent-encoded
	// reference is resolved (or refused) too.
	opt.Password = secrets.ResolveRef(opt.Password)
	if err := secrets.CheckCredential(opt.Password); err != nil {
		return nil, fmt.Errorf("the Redis password is unusable: %w", err)
	}
	client := redis.NewClient(opt)
	defer client.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := client.Get(ctx, rateLimiterRulesKey).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the rules the plugin kept in Redis: %w", err)
	}
	return decodeRateLimiterRuleSet(data)
}

func decodeRateLimiterRuleSet(data []byte) ([]pluginRateLimitRule, error) {
	var rs struct {
		Rules []pluginRateLimitRule `json:"rules"`
	}
	if err := json.Unmarshal(data, &rs); err != nil {
		return nil, fmt.Errorf("the plugin's stored rule set does not parse: %w", err)
	}
	return rs.Rules, nil
}

// importRateLimiterSettings makes the plugin's storage settings the
// settings row of its namespace. A namespace that already has a row (an
// earlier install, or one an administrator saved) keeps it; a different
// one is logged.
func importRateLimiterSettings(db *gorm.DB, p *models.Plugin, cfg *pluginRateLimitConfig) error {
	row := models.RateLimitSettings{
		Namespace: models.RateLimitSettingsNamespace(p.Namespace),
		Backend:   models.RateLimitBackendMemory,
		FailOpen:  cfg.FailOpen == nil || *cfg.FailOpen,
	}
	if cfg.StorageBackend == models.RateLimitBackendRedis && cfg.RedisURL != "" {
		row.Backend, row.RedisURL, row.RedisPassword = models.RateLimitBackendRedis, cfg.RedisURL, cfg.RedisPassword
	}
	existing, err := models.GetRateLimitSettings(db, row.Namespace)
	if err == nil {
		if existing.Backend != row.Backend || existing.RedisURL != row.RedisURL ||
			existing.RedisPassword != row.RedisPassword || existing.FailOpen != row.FailOpen {
			logger.Warnf("Rate Limiter plugin %d (%q): namespace %q already has rate-limit settings that differ from this install's; they are kept", p.ID, p.Name, row.Namespace)
		}
		return nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("read rate-limit settings: %w", err)
	}
	if err := db.Create(&row).Error; err != nil {
		return fmt.Errorf("save rate-limit settings: %w", err)
	}
	return nil
}

// importRateLimiterRulesOnto appends the copies of rules that apply to llm
// to its rule set, after its own rules, skipping a rule already there (same
// counter group). It returns the number of copies made.
func importRateLimiterRulesOnto(db *gorm.DB, llm *models.LLM, rules []pluginRateLimitRule, window int, active bool) (int, error) {
	slug := models.LLMRouteSlug(llm.Name)
	// The version the caller loaded with the LLM, read before the rules:
	// a write in between fails the replace (ErrRateLimitRulesVersion),
	// retried at the next start, instead of being overwritten.
	version := llm.RateLimitRulesVersion
	stored, err := models.ListLLMRateLimitRules(db, llm.ID)
	if err != nil {
		return 0, err
	}
	have := make(map[string]bool, len(stored))
	for _, r := range stored {
		have[r.CounterGroup] = true
	}
	set := stored
	added := 0
	for _, pr := range rules {
		c, ok := rateLimiterRuleCopy(pr, llm.ID, slug, window, active)
		if !ok || have[c.CounterGroup] {
			continue
		}
		c.Position = len(set)
		if err := RateLimitRuleToEngine(&c).Validate(); err != nil {
			logger.Errorf("Rate Limiter rule %q (id %q): not imported onto LLM %d: %v", pr.Name, pr.ID, llm.ID, err)
			continue
		}
		have[c.CounterGroup] = true
		set = append(set, c)
		added++
	}
	if added == 0 {
		return 0, nil
	}
	if _, err := models.ReplaceLLMRateLimitRules(db, llm.ID, version, set); err != nil {
		return 0, err
	}
	return added, nil
}

// rateLimiterRuleCopy is the copy of a plugin rule for an LLM; false when
// the rule's match excludes the LLM.
func rateLimiterRuleCopy(pr pluginRateLimitRule, llmID uint, slug string, window int, active bool) (models.LLMRateLimitRule, bool) {
	match := map[string]string{}
	for k, v := range pr.Match {
		switch k {
		case "llm_id":
			if v != fmt.Sprint(llmID) {
				return models.LLMRateLimitRule{}, false
			}
		case "model":
			if v != slug {
				return models.LLMRateLimitRule{}, false
			}
		default:
			match[k] = v
		}
	}
	var dims []string
	seen := map[string]bool{}
	for _, d := range pr.Dimensions {
		if d == "model" || d == "llm_id" {
			d = ratelimit.DimLLMSlug
		}
		if !seen[d] {
			seen[d] = true
			dims = append(dims, d)
		}
	}
	if len(dims) == 0 && len(match) == 0 {
		// The rule matched this LLM alone (by llm_id or slug): one counter.
		dims = []string{ratelimit.DimLLMSlug}
	}
	action := pr.Action
	if action == "" {
		action = models.RateLimitActionEnforce
	}
	w := window
	if pr.Limit.Type == string(ratelimit.LimitConcurrent) {
		w = 0
	}
	return models.LLMRateLimitRule{
		Name: pr.Name, Enabled: pr.Enabled && active, Action: action,
		LimitType: pr.Limit.Type, LimitValue: pr.Limit.Value, WindowSeconds: w,
		Match: match, Dimensions: dims, CounterGroup: pr.group,
	}, true
}
