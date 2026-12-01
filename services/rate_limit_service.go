package services

import (
	"errors"
	"fmt"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/google/uuid"
)

// Built-in rate limiting (TAS-50, features/RateLimiting.md): an LLM's
// rate-limit rules and the per-namespace counter storage settings.

// ErrInvalidRateLimit: a rule or settings row the API refuses (400); the
// message says why.
var ErrInvalidRateLimit = errors.New("invalid rate limit configuration")

// ErrDefaultRateLimitSettings: the default settings row cannot be deleted.
var ErrDefaultRateLimitSettings = errors.New("the default rate-limit settings cannot be deleted")

func invalidRateLimit(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRateLimit, fmt.Sprintf(format, args...))
}

// RateLimitRuleToEngine is the pkg/ratelimit form of a stored rule.
func RateLimitRuleToEngine(r *models.LLMRateLimitRule) ratelimit.Rule {
	return ratelimit.Rule{
		Name: r.Name, Enabled: r.Enabled, Action: ratelimit.Action(r.Action),
		LimitType: ratelimit.LimitType(r.LimitType), LimitValue: r.LimitValue,
		WindowSeconds: r.WindowSeconds, Models: r.Models, Match: r.Match,
		Dimensions: r.Dimensions, CounterGroup: r.CounterGroup, Position: r.Position,
	}
}

// LLMRateLimitRules is an LLM's rule set and its version.
type LLMRateLimitRules struct {
	Version int64
	Rules   []models.LLMRateLimitRule
}

// GetLLMRateLimitRules returns an LLM's rules in evaluation order and the
// set's version (gorm.ErrRecordNotFound for no such LLM).
func (s *Service) GetLLMRateLimitRules(llmID uint) (*LLMRateLimitRules, error) {
	version, err := models.LLMRateLimitRulesVersion(s.DB, llmID)
	if err != nil {
		return nil, err
	}
	rules, err := models.ListLLMRateLimitRules(s.DB, llmID)
	if err != nil {
		return nil, err
	}
	return &LLMRateLimitRules{Version: version, Rules: rules}, nil
}

// ReplaceLLMRateLimitRules replaces an LLM's rule set, in order, when its
// version is still version (models.ErrRateLimitRulesVersion otherwise). A
// rule with an id updates that rule; one without is new. The counter group
// is the server's, whatever the writer sends: a new rule gets a fresh one (a
// UUID); a stored rule keeps its own, so an edit never resets its counters,
// unless its limit type or window changed, which would make it read
// counters of another shape: then it gets a fresh one. Rules are validated
// with pkg/ratelimit (ErrInvalidRateLimit). It emits system.llm.updated, so
// edges get the new rules.
func (s *Service) ReplaceLLMRateLimitRules(llmID uint, version int64, rules []models.LLMRateLimitRule, userID uint) (*LLMRateLimitRules, error) {
	stored, err := models.ListLLMRateLimitRules(s.DB, llmID)
	if err != nil {
		return nil, err
	}
	byID := make(map[uint]models.LLMRateLimitRule, len(stored))
	for _, r := range stored {
		byID[r.ID] = r
	}
	engine := make([]ratelimit.Rule, len(rules))
	seen := make(map[uint]bool, len(rules))
	for i := range rules {
		r := &rules[i]
		r.Name = strings.TrimSpace(r.Name)
		if r.Action == "" {
			r.Action = models.RateLimitActionEnforce
		}
		if r.WindowSeconds == 0 && r.LimitType != string(ratelimit.LimitConcurrent) {
			r.WindowSeconds = models.DefaultRateLimitWindowSeconds
		}
		r.CounterGroup = uuid.NewString()
		if r.ID != 0 {
			old, ok := byID[r.ID]
			if !ok || seen[r.ID] {
				return nil, invalidRateLimit("rule %d (%q): %v", i+1, r.Name, models.ErrUnknownRateLimitRule)
			}
			seen[r.ID] = true
			if old.LimitType == r.LimitType && old.WindowSeconds == r.WindowSeconds {
				r.CounterGroup = old.CounterGroup
			}
		}
		r.Position = i
		engine[i] = RateLimitRuleToEngine(r)
	}
	if err := ratelimit.ValidateRules(engine); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidRateLimit, err.Error())
	}

	newVersion, err := models.ReplaceLLMRateLimitRules(s.DB, llmID, version, rules)
	if errors.Is(err, models.ErrUnknownRateLimitRule) {
		// The ids were checked above against the rules read before the
		// write; a concurrent write between that read and this one can
		// still remove a rule.
		return nil, invalidRateLimit("%v", err)
	}
	if err != nil {
		return nil, err
	}
	if s.SystemEvents != nil {
		if llm, err := s.GetLLMByID(llmID); err == nil {
			s.SystemEvents.EmitLLMUpdated(llm, llmID, userID)
		}
	}
	return s.getLLMRateLimitRulesAt(llmID, newVersion)
}

func (s *Service) getLLMRateLimitRulesAt(llmID uint, version int64) (*LLMRateLimitRules, error) {
	rules, err := models.ListLLMRateLimitRules(s.DB, llmID)
	if err != nil {
		return nil, err
	}
	return &LLMRateLimitRules{Version: version, Rules: rules}, nil
}

// RateLimitSettingsOverview is every settings row and the namespaces LLMs
// are in (other than the default).
type RateLimitSettingsOverview struct {
	Settings      []models.RateLimitSettings
	LLMNamespaces []string
}

// GetRateLimitSettingsOverview lists the settings rows and the namespaces
// found on LLMs.
func (s *Service) GetRateLimitSettingsOverview() (*RateLimitSettingsOverview, error) {
	rows, err := models.ListRateLimitSettings(s.DB)
	if err != nil {
		return nil, err
	}
	ns, err := models.LLMNamespaces(s.DB)
	if err != nil {
		return nil, err
	}
	return &RateLimitSettingsOverview{Settings: rows, LLMNamespaces: ns}, nil
}

// GetRateLimitSettings loads a namespace's row (gorm.ErrRecordNotFound
// when it has none).
func (s *Service) GetRateLimitSettings(namespace string) (*models.RateLimitSettings, error) {
	return models.GetRateLimitSettings(s.DB, namespace)
}

// RateLimitSettingsInput is a settings row to store. RedisPassword nil
// keeps the stored password; "" clears it.
type RateLimitSettingsInput struct {
	Backend       string
	RedisURL      string
	RedisPassword *string
	FailOpen      bool
}

// UpsertRateLimitSettings creates or replaces the settings row of a
// namespace ("", "default" or "global" is the default row) and emits
// TopicRateLimitSettingsChanged.
func (s *Service) UpsertRateLimitSettings(namespace string, in RateLimitSettingsInput) (*models.RateLimitSettings, error) {
	ns := models.RateLimitSettingsNamespace(namespace)
	backend := strings.TrimSpace(in.Backend)
	if backend == "" {
		backend = models.RateLimitBackendMemory
	}
	url := strings.TrimSpace(in.RedisURL)
	switch backend {
	case models.RateLimitBackendMemory:
	case models.RateLimitBackendRedis:
		if url == "" {
			return nil, invalidRateLimit("redis_url is required for the redis backend")
		}
	default:
		return nil, invalidRateLimit("backend must be memory or redis")
	}

	row, err := models.GetRateLimitSettings(s.DB, ns)
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	if row == nil {
		row = &models.RateLimitSettings{Namespace: ns}
	}
	row.Backend, row.RedisURL, row.FailOpen = backend, url, in.FailOpen
	if in.RedisPassword != nil {
		row.RedisPassword = strings.TrimSpace(*in.RedisPassword)
	}
	// Save writes every column, fail_open false included.
	if err := s.DB.Save(row).Error; err != nil {
		return nil, err
	}
	s.SystemEvents.EmitRateLimitSettingsChanged(ns)
	return row, nil
}

// DeleteRateLimitSettings deletes a namespace's row; the default row
// cannot be deleted (ErrDefaultRateLimitSettings). gorm.ErrRecordNotFound
// when the namespace has none.
func (s *Service) DeleteRateLimitSettings(namespace string) error {
	ns := models.RateLimitSettingsNamespace(namespace)
	if ns == "" {
		return ErrDefaultRateLimitSettings
	}
	res := s.DB.Where("namespace = ?", ns).Delete(&models.RateLimitSettings{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	s.SystemEvents.EmitRateLimitSettingsChanged(ns)
	return nil
}
