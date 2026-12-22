// Package ratelimit is the Microgateway's built-in rate limiter: per-LLM
// rules counted over a sliding window (requests, tokens) or as in-flight
// slots (concurrent), in memory or in Redis. It is a port of the Rate Limiter
// plugin's engine (com.tyk.rate-limiter 1.2.2) with the plugin SDK and gRPC
// taken out; the proxy calls it beside the budget check.
package ratelimit

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// LimitType is what a rule counts.
type LimitType string

const (
	// LimitRequests counts requests over the rule's window.
	LimitRequests LimitType = "requests"
	// LimitTokens counts the tokens of the responses over the rule's window.
	// A request is checked against the count so far; its own tokens are
	// added once the response is known (Result.AddTokens).
	LimitTokens LimitType = "tokens"
	// LimitConcurrent counts requests in flight. The window is not used.
	LimitConcurrent LimitType = "concurrent"
)

// Action is what a breach of a rule does.
type Action string

const (
	// ActionEnforce refuses the request.
	ActionEnforce Action = "enforce"
	// ActionLog lets the request through with a shadow breach header and a
	// log line.
	ActionLog Action = "log"
)

// Dimension names, used as counter dimensions and as match conditions.
const (
	DimAppID   = "app_id"
	DimUserID  = "user_id"
	DimAPIKey  = "api_key"
	DimGlobal  = "global" // one counter for every request; not a match condition
	DimLLMSlug = "llm_slug"
	DimModel   = "model" // the model name the caller asked for

	// DimUserID is the App's owner. DimIdentityUserID is the Studio user a
	// request is made for, and DimAgentType the caller's agent type, both
	// only when verified: a request without one is not counted by a rule on
	// that dimension. A Microgateway that predates them skips such a rule
	// (models.EdgeCapabilityIdentityRateLimits).
	DimIdentityUserID = "identity_user_id"
	DimAgentType      = "agent_type"
)

// Window limits, in seconds.
const (
	DefaultWindowSeconds = 60
	MinWindowSeconds     = 10
	MaxWindowSeconds     = 3600
)

// ValidDimensions is the set of allowed dimension names.
var ValidDimensions = map[string]bool{
	DimAppID:   true,
	DimUserID:  true,
	DimAPIKey:  true,
	DimGlobal:  true,
	DimLLMSlug: true,
	DimModel:   true,

	DimIdentityUserID: true,
	DimAgentType:      true,
}

// Rule is one rate limit rule of an LLM.
type Rule struct {
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`
	// Action is enforce or log; empty is enforce.
	Action     Action    `json:"action"`
	LimitType  LimitType `json:"limit_type"`
	LimitValue int       `json:"limit_value"`
	// WindowSeconds is the sliding window of a requests or tokens rule
	// (MinWindowSeconds..MaxWindowSeconds). Not used by concurrent rules.
	WindowSeconds int `json:"window_seconds"`
	// Models lists the model names the rule covers; empty covers every model.
	Models []string `json:"models,omitempty"`
	// Match holds conditions that must all hold for the rule to apply.
	Match map[string]string `json:"match,omitempty"`
	// Dimensions bucket the counters: one counter per distinct value.
	Dimensions []string `json:"dimensions,omitempty"`
	// CounterGroup names the rule's counters. Rules with the same group
	// share them, on any LLM: imported plugin rules keep the plugin rule's
	// id here so every LLM copy counts together, as the plugin did.
	CounterGroup string `json:"counter_group"`
	// Position orders evaluation, lower first.
	Position int `json:"position"`
}

// Validate checks a rule. The messages are the plugin's where the plugin had
// the same check.
func (r Rule) Validate() error {
	if r.Name == "" {
		return fmt.Errorf("rule name is required")
	}
	for dim, val := range r.Match {
		if dim == DimGlobal {
			return fmt.Errorf("'global' is not valid as a match condition")
		}
		if !ValidDimensions[dim] {
			return fmt.Errorf("invalid match dimension: %s", dim)
		}
		if val == "" {
			return fmt.Errorf("match value for %s must not be empty", dim)
		}
	}
	if len(r.Dimensions) == 0 && len(r.Match) == 0 {
		return fmt.Errorf("at least one dimension or match condition is required")
	}
	for _, d := range r.Dimensions {
		if !ValidDimensions[d] {
			return fmt.Errorf("invalid dimension: %s", d)
		}
	}
	switch r.LimitType {
	case LimitRequests, LimitTokens:
		if r.WindowSeconds < MinWindowSeconds || r.WindowSeconds > MaxWindowSeconds {
			return fmt.Errorf("window_seconds must be between %d and %d", MinWindowSeconds, MaxWindowSeconds)
		}
	case LimitConcurrent:
	default:
		return fmt.Errorf("invalid limit type: %s (must be requests, tokens, or concurrent)", r.LimitType)
	}
	if r.LimitValue <= 0 {
		return fmt.Errorf("limit value must be > 0")
	}
	if r.Action != "" && r.Action != ActionEnforce && r.Action != ActionLog {
		return fmt.Errorf("action must be 'enforce' or 'log'")
	}
	for _, m := range r.Models {
		if strings.TrimSpace(m) == "" {
			return fmt.Errorf("model names must not be empty")
		}
	}
	if r.CounterGroup == "" {
		return fmt.Errorf("counter group is required")
	}
	return nil
}

// ValidateRules validates each rule of an LLM's rule set, naming the rule
// that fails. Two rules of one set may not share a counter group: Evaluate
// would count a request twice on the shared counter.
func ValidateRules(rules []Rule) error {
	groups := make(map[string]bool, len(rules))
	for i, r := range rules {
		if err := r.Validate(); err != nil {
			return fmt.Errorf("rule %d (%q): %w", i+1, r.Name, err)
		}
		if groups[r.CounterGroup] {
			return fmt.Errorf("rule %d (%q): counter group %q is used by another rule of this LLM", i+1, r.Name, r.CounterGroup)
		}
		groups[r.CounterGroup] = true
	}
	return nil
}

// Request identifies a request for rule selection and counter keys. Zero
// values are absent: a rule needing an absent dimension is skipped.
type Request struct {
	AppID  uint
	UserID uint
	// APIKeyID is the API key's id from the auth claims. When it is empty,
	// the api_key dimension is a hash of Authorization.
	APIKeyID      string
	Authorization string
	LLMSlug       string
	// Model is the model name the caller asked for.
	Model string
	// IdentityUserID is the Studio user the request is made for, and
	// AgentType the caller's agent type. The caller of the limiter sets them
	// only when they are verified.
	IdentityUserID uint
	AgentType      string

	// authHash is Authorization's hash for the api_key dimension, computed
	// once per request (withAPIKeyHash).
	authHash string
}

// withAPIKeyHash returns q with the api_key dimension's Authorization hash
// computed, so the rules that read it do not each hash it again.
func (q Request) withAPIKeyHash() Request {
	if q.APIKeyID == "" && q.Authorization != "" && q.authHash == "" {
		q.authHash = hashAuthorization(q.Authorization)
	}
	return q
}

// hashAuthorization hashes the credential of an Authorization header: the
// text after the scheme ("Bearer k" -> "k"), or the whole value without
// one. Every spelling of one key the gateway accepts ("Bearer k", and what
// a lenient validator takes, such as "xBearer k") then counts as one key.
func hashAuthorization(auth string) string {
	cred := strings.TrimSpace(auth)
	if _, after, ok := strings.Cut(cred, " "); ok {
		cred = strings.TrimSpace(after)
	}
	h := sha256.Sum256([]byte(cred))
	return hex.EncodeToString(h[:])
}

// dimension resolves one dimension for the request.
func (q Request) dimension(dim string) (string, bool) {
	switch dim {
	case DimAppID:
		if q.AppID == 0 {
			return "", false
		}
		return strconv.FormatUint(uint64(q.AppID), 10), true
	case DimUserID:
		if q.UserID == 0 {
			return "", false
		}
		return strconv.FormatUint(uint64(q.UserID), 10), true
	case DimAPIKey:
		if q.APIKeyID != "" {
			return q.APIKeyID, true
		}
		// The limiter runs after authentication, so this is a credential
		// the gateway accepted: one counter per valid key, never one per
		// string an unauthenticated caller makes up.
		if q.authHash != "" {
			return q.authHash, true
		}
		if q.Authorization != "" {
			return hashAuthorization(q.Authorization), true
		}
		return "", false
	case DimGlobal:
		return "_", true
	case DimLLMSlug:
		return q.LLMSlug, q.LLMSlug != ""
	case DimModel:
		return q.Model, q.Model != ""
	case DimIdentityUserID:
		if q.IdentityUserID == 0 {
			return "", false
		}
		return strconv.FormatUint(uint64(q.IdentityUserID), 10), true
	case DimAgentType:
		return q.AgentType, q.AgentType != ""
	}
	return "", false
}

// dimensionKey builds the counter bucket key from the rule's dimensions. It
// reports false if the request lacks one of them: the rule is skipped.
func dimensionKey(r Rule, q Request) (string, bool) {
	if len(r.Dimensions) == 1 { // the usual case: nothing to sort or join
		val, ok := q.dimension(r.Dimensions[0])
		return r.Dimensions[0] + ":" + val, ok
	}
	return sortedDimensionKey(r.Dimensions, q)
}

// sortedDimensionKey is dimensionKey's general path.
func sortedDimensionKey(dims []string, q Request) (string, bool) {
	parts := make([]string, 0, len(dims))
	for _, dim := range dims {
		val, ok := q.dimension(dim)
		if !ok {
			return "", false
		}
		parts = append(parts, dim+":"+val)
	}
	// Sorted, so the order the dimensions are listed in does not matter
	sort.Strings(parts)
	return strings.Join(parts, "|"), true
}

// matches reports whether the request satisfies all of the rule's match
// conditions. A rule without conditions matches every request.
func matches(r Rule, q Request) bool {
	for dim, want := range r.Match {
		got, ok := q.dimension(dim)
		if !ok || got != want {
			return false
		}
	}
	return true
}

// coversModel reports whether the rule's models filter covers the request's
// model. An empty filter covers every request; a non-empty one only requests
// for a listed model.
func coversModel(r Rule, q Request) bool {
	if len(r.Models) == 0 {
		return true
	}
	for _, m := range r.Models {
		if m == q.Model {
			return true
		}
	}
	return false
}

// selected is a rule that applies to a request, with its counter bucket.
type selected struct {
	rule   Rule
	dimKey string
}

// selectRules returns the rules that apply to the request, in position order:
// enabled, covering the requested model, matching, and with every dimension
// present.
func selectRules(rules []Rule, q Request) []selected {
	byPosition := func(a, b Rule) int { return cmp.Compare(a.Position, b.Position) }
	sorted := rules
	if !slices.IsSortedFunc(rules, byPosition) { // rule sets usually arrive in order
		sorted = slices.Clone(rules)
		slices.SortStableFunc(sorted, byPosition)
	}

	var out []selected
	for _, r := range sorted {
		if !r.Enabled || !coversModel(r, q) || !matches(r, q) {
			continue
		}
		key, ok := dimensionKey(r, q)
		if !ok {
			continue // a dimension is missing: skipped, as the plugin does
		}
		out = append(out, selected{rule: r, dimKey: key})
	}
	return out
}

// windowKey is the key of a window bucket's counter. The limit type and the
// window are part of it, so rules sharing a counter group on different LLMs
// share a bucket only when they count the same thing over the same window.
func windowKey(group string, typ LimitType, windowSeconds int, dimKey string, bucketEpoch int64) string {
	return fmt.Sprintf("rl:w:%s:%s:%d:%s:%d", group, typ, windowSeconds, dimKey, bucketEpoch)
}

// concurrentKey is the key of a concurrent counter.
func concurrentKey(group, dimKey string) string {
	return fmt.Sprintf("rl:c:%s:%s", group, dimKey)
}
