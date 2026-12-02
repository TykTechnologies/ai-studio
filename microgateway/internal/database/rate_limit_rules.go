package database

import (
	"encoding/json"
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/pkg/ratelimit"
)

// RateLimitRuleSet decodes the LLM's rate-limit rules (TAS-50); nil when it
// has none.
func (l *LLM) RateLimitRuleSet() ([]ratelimit.Rule, error) {
	if len(l.RateLimitRules) == 0 {
		return nil, nil
	}
	var rules []ratelimit.Rule
	if err := json.Unmarshal(l.RateLimitRules, &rules); err != nil {
		return nil, fmt.Errorf("LLM %d: stored rate-limit rules: %w", l.ID, err)
	}
	return rules, nil
}
