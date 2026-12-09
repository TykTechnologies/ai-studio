package models

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/logger"
	"github.com/TykTechnologies/midsommar/v2/secrets"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm"
	"github.com/TykTechnologies/midsommar/v2/third_party/gorm.io/gorm/clause"
)

// Built-in rate limiting (TAS-50, features/RateLimiting.md). Rules belong
// to an LLM and travel with it to every Microgateway; the counter storage
// settings are per namespace.

// Rate-limit rule actions.
const (
	RateLimitActionEnforce = "enforce"
	RateLimitActionLog     = "log"
)

// DefaultRateLimitWindowSeconds is a rule's window when none is given.
const DefaultRateLimitWindowSeconds = 60

// LLMRateLimitRule is one rate-limit rule of an LLM. An LLM's rules are
// evaluated in Position order (lower first) and replaced as a whole set
// (ReplaceLLMRateLimitRules), guarded by LLM.RateLimitRulesVersion.
type LLMRateLimitRule struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	LLMID uint `json:"llm_id" gorm:"not null;index:idx_llm_rate_limit_rules_llm_position"`
	// LLM is the owner, for the cascading foreign key only.
	LLM      *LLM `json:"-" gorm:"foreignKey:LLMID;constraint:OnDelete:CASCADE"`
	Position int  `json:"position" gorm:"not null;default:0;index:idx_llm_rate_limit_rules_llm_position"`

	Name    string `json:"name" gorm:"size:255;not null"`
	Enabled bool   `json:"enabled" gorm:"not null"`
	// Action is enforce (refuse on breach) or log (shadow breach only).
	Action string `json:"action" gorm:"size:16;not null;default:enforce"`

	// LimitType is requests, tokens or concurrent; LimitValue > 0.
	LimitType  string `json:"limit_type" gorm:"size:16;not null"`
	LimitValue int    `json:"limit_value" gorm:"not null"`
	// WindowSeconds is the sliding window (10..3600); unused by concurrent.
	WindowSeconds int `json:"window_seconds" gorm:"not null"`

	// Models the rule covers by requested model name; empty is every model
	// of the LLM.
	Models []string `json:"models" gorm:"serializer:json"`
	// Match: every condition must hold for the rule to apply.
	Match map[string]string `json:"match" gorm:"serializer:json"`
	// Dimensions bucket the counters.
	Dimensions []string `json:"dimensions" gorm:"serializer:json"`

	// CounterGroup keys the rule's counters. Server-owned: a new UUID for a
	// rule created through the API, kept by later edits (so they never reset
	// counters) unless the limit type or window changes; the plugin rule's
	// id for an imported one (shared by every LLM copy, as the plugin
	// shared it).
	CounterGroup string `json:"counter_group" gorm:"size:64;not null;default:''"`
}

// TableName is the table's name.
func (LLMRateLimitRule) TableName() string { return "llm_rate_limit_rules" }

// ErrRateLimitRulesVersion: the LLM's rule set changed since the version
// the writer read.
var ErrRateLimitRulesVersion = errors.New("the LLM's rate-limit rules changed since they were read; reload and try again")

// ErrUnknownRateLimitRule: a written rule names an id that is not one of
// the LLM's rules.
var ErrUnknownRateLimitRule = errors.New("unknown rate-limit rule id")

// ListLLMRateLimitRules lists an LLM's rules in evaluation order.
func ListLLMRateLimitRules(db *gorm.DB, llmID uint) ([]LLMRateLimitRule, error) {
	var out []LLMRateLimitRule
	err := db.Where("llm_id = ?", llmID).Order("position, id").Find(&out).Error
	return out, err
}

// ListLLMRateLimitRulesFor lists the rules of several LLMs, by LLM and
// evaluation order (the edge configuration snapshot).
func ListLLMRateLimitRulesFor(db *gorm.DB, llmIDs []uint) ([]LLMRateLimitRule, error) {
	var out []LLMRateLimitRule
	if len(llmIDs) == 0 {
		return out, nil
	}
	err := db.Where("llm_id IN ?", llmIDs).Order("llm_id, position, id").Find(&out).Error
	return out, err
}

// LLMRateLimitRulesVersion is the version of an LLM's rule set
// (gorm.ErrRecordNotFound for no such LLM).
func LLMRateLimitRulesVersion(db *gorm.DB, llmID uint) (int64, error) {
	var l LLM
	err := db.Model(&LLM{}).Select("id", "rate_limit_rules_version").First(&l, llmID).Error
	return l.RateLimitRulesVersion, err
}

// ReplaceLLMRateLimitRules replaces an LLM's rule set with rules, in order,
// when its version is still version, and returns the new version. A rule
// with an id keeps its row; one without is created; stored rules not in
// rules are deleted. Counter groups are written as given (the service
// decides them). Errors: gorm.ErrRecordNotFound (no
// such LLM), ErrRateLimitRulesVersion, ErrUnknownRateLimitRule. The rules
// are written back with their ids, positions and counter groups.
func ReplaceLLMRateLimitRules(db *gorm.DB, llmID uint, version int64, rules []LLMRateLimitRule) (int64, error) {
	err := db.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&LLM{}).Where("id = ? AND rate_limit_rules_version = ?", llmID, version).
			UpdateColumn("rate_limit_rules_version", gorm.Expr("rate_limit_rules_version + 1"))
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			if _, err := LLMRateLimitRulesVersion(tx, llmID); err != nil {
				return err
			}
			return ErrRateLimitRulesVersion
		}

		stored, err := ListLLMRateLimitRules(tx, llmID)
		if err != nil {
			return err
		}
		byID := make(map[uint]*LLMRateLimitRule, len(stored))
		for i := range stored {
			byID[stored[i].ID] = &stored[i]
		}
		keep := make(map[uint]bool, len(rules))
		for i := range rules {
			r := &rules[i]
			r.LLMID, r.Position, r.LLM = llmID, i, nil
			if r.ID == 0 {
				continue
			}
			old, ok := byID[r.ID]
			if !ok || keep[r.ID] {
				return ErrUnknownRateLimitRule
			}
			keep[r.ID] = true
			r.CreatedAt = old.CreatedAt
		}
		var drop []uint
		for _, s := range stored {
			if !keep[s.ID] {
				drop = append(drop, s.ID)
			}
		}
		if len(drop) > 0 {
			if err := tx.Where("llm_id = ? AND id IN ?", llmID, drop).Delete(&LLMRateLimitRule{}).Error; err != nil {
				return err
			}
		}
		for i := range rules {
			r := &rules[i]
			if r.ID != 0 {
				if err := tx.Omit(clause.Associations).Save(r).Error; err != nil {
					return err
				}
				continue
			}
			if err := tx.Omit(clause.Associations).Create(r).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	// The version was version and the update above raised it by one.
	return version + 1, nil
}

// Rate-limit counter storage backends.
const (
	RateLimitBackendMemory = "memory"
	RateLimitBackendRedis  = "redis"
)

// RateLimitSettings is how the Microgateways of one namespace store their
// rate-limit counters. Namespace "" is the default row, used by every
// namespace without its own; with no row at all an edge counts in memory.
type RateLimitSettings struct {
	ID        uint      `json:"id" gorm:"primaryKey"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	Namespace string `json:"namespace" gorm:"size:255;not null;default:'';uniqueIndex"`
	Backend   string `json:"backend" gorm:"size:16;not null;default:memory"`
	// RedisURL is stored encrypted, as the password is: its userinfo can
	// hold a password.
	RedisURL string `json:"redis_url" gorm:"type:text"`
	// RedisPassword is a literal (stored encrypted with TYK_AI_SECRET_KEY,
	// as LLM keys are) or a $SECRET/ or $ENV/ reference. Never returned in
	// clear by the API.
	RedisPassword string `json:"-" gorm:"type:text"`
	// FailOpen allows requests when the counter store is unavailable;
	// false refuses them with 503. The API defaults it to true. (No column
	// default: gorm would write it for a false value on create.)
	FailOpen bool `json:"fail_open" gorm:"not null"`
}

// TableName is the table's name.
func (RateLimitSettings) TableName() string { return "rate_limit_settings" }

// RateLimitSettingsNamespace is the stored namespace of a settings row:
// every spelling of the default namespace ("", "default", "global") is "".
func RateLimitSettingsNamespace(ns string) string {
	if CanonicalNamespace(ns) == DefaultNamespace {
		return ""
	}
	return strings.TrimSpace(ns)
}

// BeforeSave stores the Redis URL (which can carry a password in its
// userinfo) and a literal password encrypted, as LLM keys are; without
// TYK_AI_SECRET_KEY the save fails. Password references are stored as
// written.
func (s *RateLimitSettings) BeforeSave(*gorm.DB) error {
	var err error
	if s.RedisURL, err = encryptAtRest(s.RedisURL); err != nil {
		return fmt.Errorf("rate-limit settings Redis URL: %w", err)
	}
	if !secrets.IsReference(s.RedisPassword) {
		if s.RedisPassword, err = encryptAtRest(s.RedisPassword); err != nil {
			return fmt.Errorf("rate-limit settings Redis password: %w", err)
		}
	}
	return nil
}

// encryptAtRest encrypts a credential for storage (TYK_AI_SECRET_KEY), once.
func encryptAtRest(v string) (string, error) {
	if v == "" || strings.HasPrefix(v, encryptedPrefix) {
		return v, nil
	}
	return secrets.EncryptValue(v)
}

// AfterSave puts the URL and password back in plaintext.
func (s *RateLimitSettings) AfterSave(tx *gorm.DB) error { return s.AfterFind(tx) }

// AfterFind decrypts the URL and password. A value that does not decrypt
// (no key, another key) reads as secrets.RefusedCredential, never its
// ciphertext.
func (s *RateLimitSettings) AfterFind(*gorm.DB) error {
	s.RedisURL = s.decryptRateLimitValue("URL", s.RedisURL)
	s.RedisPassword = s.decryptRateLimitValue("password", s.RedisPassword)
	return nil
}

func (s *RateLimitSettings) decryptRateLimitValue(field, v string) string {
	if !strings.HasPrefix(v, encryptedPrefix) {
		return v
	}
	if v = secrets.DecryptValue(v); v == secrets.RefusedCredential {
		logger.Errorf("rate-limit settings %q: the stored Redis %s does not decrypt with TYK_AI_SECRET_KEY (unset or changed); it is refused until it is set again", s.Namespace, field)
		return secrets.RefusedCredential
	}
	return v
}

// ListRateLimitSettings lists every settings row by namespace (default
// first).
func ListRateLimitSettings(db *gorm.DB) ([]RateLimitSettings, error) {
	var out []RateLimitSettings
	err := db.Order("namespace").Find(&out).Error
	return out, err
}

// GetRateLimitSettings loads the row of a namespace (gorm.ErrRecordNotFound
// when it has none).
func GetRateLimitSettings(db *gorm.DB, namespace string) (*RateLimitSettings, error) {
	var s RateLimitSettings
	if err := db.Where("namespace = ?", RateLimitSettingsNamespace(namespace)).First(&s).Error; err != nil {
		return nil, err
	}
	return &s, nil
}

// LLMNamespaces lists the namespaces LLMs are in, other than the default.
func LLMNamespaces(db *gorm.DB) ([]string, error) {
	var raw []string
	if err := db.Model(&LLM{}).Distinct("namespace").Order("namespace").Pluck("namespace", &raw).Error; err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	out := []string{}
	for _, ns := range raw {
		if ns = RateLimitSettingsNamespace(ns); ns != "" && !seen[ns] {
			seen[ns] = true
			out = append(out, ns)
		}
	}
	return out, nil
}
