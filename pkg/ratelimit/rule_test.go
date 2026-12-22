package ratelimit

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func validRule() Rule {
	return Rule{
		Name: "test", Enabled: true, Dimensions: []string{DimAppID},
		LimitType: LimitRequests, LimitValue: 100, WindowSeconds: 60, CounterGroup: "g1",
	}
}

func TestDimensionKey_SingleDimension(t *testing.T) {
	r := Rule{Dimensions: []string{DimAppID}}
	key, ok := dimensionKey(r, Request{AppID: 42})
	if !ok || key != "app_id:42" {
		t.Errorf("got %q, %v; want app_id:42", key, ok)
	}
}

// The single-dimension fast path builds the same key, byte for byte, as the
// general path, so counters do not move between the two.
func TestDimensionKey_FastPathMatchesTheGeneralPath(t *testing.T) {
	full := Request{AppID: 42, UserID: 7, APIKeyID: "key-1", LLMSlug: "openai", Model: "gpt-4o", IdentityUserID: 9, AgentType: "claude_code"}
	for dim := range ValidDimensions {
		for _, req := range []Request{full, {Authorization: "Bearer x"}, {}} {
			fast, fastOK := dimensionKey(Rule{Dimensions: []string{dim}}, req)
			general, generalOK := sortedDimensionKey([]string{dim}, req)
			if fastOK != generalOK || (fastOK && fast != general) {
				t.Errorf("%s %+v: fast %q %v, general %q %v", dim, req, fast, fastOK, general, generalOK)
			}
		}
	}
}

func TestDimensionKey_CompositeIsSorted(t *testing.T) {
	r := Rule{Dimensions: []string{DimLLMSlug, DimAppID}}
	key, ok := dimensionKey(r, Request{AppID: 42, LLMSlug: "gpt-4o"})
	if !ok || key != "app_id:42|llm_slug:gpt-4o" {
		t.Errorf("got %q, %v; want app_id:42|llm_slug:gpt-4o", key, ok)
	}
}

func TestDimensionKey_Global(t *testing.T) {
	key, ok := dimensionKey(Rule{Dimensions: []string{DimGlobal}}, Request{})
	if !ok || key != "global:_" {
		t.Errorf("got %q, %v; want global:_", key, ok)
	}
}

func TestDimensionKey_MissingDimensionSkipsTheRule(t *testing.T) {
	for _, tc := range []struct {
		name string
		dims []string
		req  Request
	}{
		{"app_id", []string{DimAppID}, Request{}},
		{"user_id", []string{DimUserID}, Request{}},
		{"llm_slug", []string{DimLLMSlug}, Request{Model: "gpt-4o"}},
		{"model", []string{DimModel}, Request{LLMSlug: "openai"}},
		{"api_key", []string{DimAPIKey}, Request{}},
		{"identity_user_id", []string{DimIdentityUserID}, Request{UserID: 7}},
		{"agent_type", []string{DimAgentType}, Request{AppID: 42}},
		{"partial", []string{DimAppID, DimUserID}, Request{AppID: 42}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, ok := dimensionKey(Rule{Dimensions: tc.dims}, tc.req); ok {
				t.Error("expected the rule to be skipped")
			}
		})
	}
}

func TestDimensionKey_APIKey(t *testing.T) {
	r := Rule{Dimensions: []string{DimAPIKey}}
	key, ok := dimensionKey(r, Request{APIKeyID: "key-abc", Authorization: "Bearer x"})
	if !ok || key != "api_key:key-abc" {
		t.Errorf("claims: got %q, %v; want api_key:key-abc", key, ok)
	}

	// Without the claim, the SHA-256 of the header's credential
	key, ok = dimensionKey(r, Request{Authorization: "Bearer sk-test-123"})
	sum := sha256.Sum256([]byte("sk-test-123"))
	if !ok || key != "api_key:"+hex.EncodeToString(sum[:]) {
		t.Errorf("header: got %q, %v", key, ok)
	}
	if strings.Contains(key, "sk-test") {
		t.Error("the key must not contain the credential")
	}
}

// Every spelling of one key the gateway accepts counts as one key; two keys
// count apart.
func TestDimensionKey_APIKeyIgnoresTheScheme(t *testing.T) {
	r := Rule{Dimensions: []string{DimAPIKey}}
	want, _ := dimensionKey(r, Request{Authorization: "Bearer k"})
	for _, auth := range []string{"xBearer k", "Bearer  k ", "k", " k"} {
		if got, _ := dimensionKey(r, Request{Authorization: auth}); got != want {
			t.Errorf("%q: key %q, want %q (the key of \"Bearer k\")", auth, got, want)
		}
	}
	if other, _ := dimensionKey(r, Request{Authorization: "Bearer k2"}); other == want {
		t.Error("two keys share a counter")
	}
}

// The Authorization hash is computed once per request and gives the same
// key as hashing on the spot.
func TestWithAPIKeyHash(t *testing.T) {
	r := Rule{Dimensions: []string{DimAPIKey}}
	plain := Request{Authorization: "Bearer sk-1"}
	prepared := plain.withAPIKeyHash()
	if prepared.authHash == "" {
		t.Fatal("hash not computed")
	}
	a, _ := dimensionKey(r, plain)
	b, _ := dimensionKey(r, prepared)
	if a != b {
		t.Errorf("%q != %q", a, b)
	}
	if (Request{APIKeyID: "k", Authorization: "x"}).withAPIKeyHash().authHash != "" {
		t.Error("a key id needs no hash")
	}
}

func TestDimensionKey_LLMSlugAndModelAreDifferent(t *testing.T) {
	req := Request{LLMSlug: "openai-prod", Model: "gpt-4o"}
	slug, _ := dimensionKey(Rule{Dimensions: []string{DimLLMSlug}}, req)
	model, _ := dimensionKey(Rule{Dimensions: []string{DimModel}}, req)
	if slug != "llm_slug:openai-prod" || model != "model:gpt-4o" {
		t.Errorf("llm_slug key %q, model key %q", slug, model)
	}
}

func TestMatches(t *testing.T) {
	tests := []struct {
		name  string
		match map[string]string
		req   Request
		want  bool
	}{
		{"nil match matches everything", nil, Request{AppID: 1}, true},
		{"empty match matches everything", map[string]string{}, Request{AppID: 1}, true},
		{"single hit", map[string]string{DimLLMSlug: "a"}, Request{LLMSlug: "a"}, true},
		{"single miss", map[string]string{DimLLMSlug: "a"}, Request{LLMSlug: "b"}, false},
		{"absent dimension", map[string]string{DimAppID: "5"}, Request{}, false},
		{"multi all hit", map[string]string{DimAppID: "10", DimModel: "gpt-4o"}, Request{AppID: 10, Model: "gpt-4o"}, true},
		{"multi one miss", map[string]string{DimAppID: "10", DimModel: "gpt-4o"}, Request{AppID: 99, Model: "gpt-4o"}, false},
		{"user", map[string]string{DimUserID: "3"}, Request{UserID: 3}, true},
		{"signed-in user", map[string]string{DimIdentityUserID: "3"}, Request{IdentityUserID: 3}, true},
		{"signed-in user is not the App owner", map[string]string{DimIdentityUserID: "3"}, Request{UserID: 3}, false},
		{"agent type", map[string]string{DimAgentType: "codex"}, Request{AgentType: "codex"}, true},
		{"no agent type", map[string]string{DimAgentType: "codex"}, Request{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := matches(Rule{Match: tt.match}, tt.req); got != tt.want {
				t.Errorf("matches() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCoversModel(t *testing.T) {
	all := Rule{}
	onlyA := Rule{Models: []string{"model-a"}}
	if !coversModel(all, Request{Model: "model-b"}) || !coversModel(all, Request{}) {
		t.Error("an empty models filter covers every request")
	}
	if !coversModel(onlyA, Request{Model: "model-a"}) {
		t.Error("a rule for model A covers a request for model A")
	}
	if coversModel(onlyA, Request{Model: "model-b"}) || coversModel(onlyA, Request{}) {
		t.Error("a rule for model A does not cover model B or an unknown model")
	}
}

func TestSelectRules(t *testing.T) {
	rules := []Rule{
		{Name: "c", Enabled: true, Position: 3, Dimensions: []string{DimGlobal}},
		{Name: "disabled", Enabled: false, Position: 0, Dimensions: []string{DimGlobal}},
		{Name: "a", Enabled: true, Position: 1, Dimensions: []string{DimGlobal}},
		{Name: "other-model", Enabled: true, Position: 1, Models: []string{"model-b"}, Dimensions: []string{DimGlobal}},
		{Name: "no-match", Enabled: true, Position: 1, Match: map[string]string{DimAppID: "2"}},
		{Name: "missing-dim", Enabled: true, Position: 1, Dimensions: []string{DimUserID}},
		{Name: "b", Enabled: true, Position: 2, Models: []string{"model-a"}, Match: map[string]string{DimAppID: "1"}},
	}
	before := rules[0].Name
	got := selectRules(rules, Request{AppID: 1, Model: "model-a"})
	if rules[0].Name != before {
		t.Error("selectRules reordered the caller's rules")
	}
	var names []string
	for _, s := range got {
		names = append(names, s.rule.Name)
	}
	if strings.Join(names, ",") != "a,b,c" {
		t.Errorf("selected %v, want [a b c]", names)
	}
}

func TestValidate(t *testing.T) {
	mod := func(f func(*Rule)) Rule { r := validRule(); f(&r); return r }
	tests := []struct {
		name    string
		rule    Rule
		wantErr string
	}{
		{"valid rule", validRule(), ""},
		{"empty name", mod(func(r *Rule) { r.Name = "" }), "rule name is required"},
		{"no dimensions and no match", mod(func(r *Rule) { r.Dimensions = nil }), "at least one dimension or match condition is required"},
		{"match only", mod(func(r *Rule) { r.Dimensions = nil; r.Match = map[string]string{DimLLMSlug: "a"} }), ""},
		{"invalid match dimension", mod(func(r *Rule) { r.Match = map[string]string{"bogus": "1"} }), "invalid match dimension: bogus"},
		{"llm_id is not a dimension", mod(func(r *Rule) { r.Dimensions = []string{"llm_id"} }), "invalid dimension: llm_id"},
		{"empty match value", mod(func(r *Rule) { r.Match = map[string]string{DimAppID: ""} }), "match value for app_id must not be empty"},
		{"global as match key", mod(func(r *Rule) { r.Match = map[string]string{DimGlobal: "_"} }), "'global' is not valid as a match condition"},
		{"invalid dimension", mod(func(r *Rule) { r.Dimensions = []string{"invalid"} }), "invalid dimension: invalid"},
		{"invalid limit type", mod(func(r *Rule) { r.LimitType = "invalid" }), "invalid limit type: invalid (must be requests, tokens, or concurrent)"},
		{"zero value", mod(func(r *Rule) { r.LimitValue = 0 }), "limit value must be > 0"},
		{"invalid action", mod(func(r *Rule) { r.Action = "invalid" }), "action must be 'enforce' or 'log'"},
		{"log action", mod(func(r *Rule) { r.LimitType = LimitTokens; r.LimitValue = 50000; r.Action = ActionLog }), ""},
		{"window too short", mod(func(r *Rule) { r.WindowSeconds = 9 }), "window_seconds must be between 10 and 3600"},
		{"window too long", mod(func(r *Rule) { r.LimitType = LimitTokens; r.WindowSeconds = 3601 }), "window_seconds must be between 10 and 3600"},
		{"window bounds", mod(func(r *Rule) { r.WindowSeconds = 3600 }), ""},
		{"concurrent needs no window", mod(func(r *Rule) { r.LimitType = LimitConcurrent; r.WindowSeconds = 0 }), ""},
		{"empty model name", mod(func(r *Rule) { r.Models = []string{"gpt-4o", " "} }), "model names must not be empty"},
		{"no counter group", mod(func(r *Rule) { r.CounterGroup = "" }), "counter group is required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.rule.Validate()
			if tt.wantErr == "" && err != nil {
				t.Errorf("unexpected error: %v", err)
			}
			if tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
				t.Errorf("error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestValidateRulesNamesTheRule(t *testing.T) {
	bad := validRule()
	bad.Name = "second"
	bad.LimitValue = 0
	err := ValidateRules([]Rule{validRule(), bad})
	if err == nil || err.Error() != `rule 2 ("second"): limit value must be > 0` {
		t.Errorf("error = %v", err)
	}
	other := validRule()
	other.Name = "copy"
	err = ValidateRules([]Rule{validRule(), other})
	if err == nil || err.Error() != `rule 2 ("copy"): counter group "g1" is used by another rule of this LLM` {
		t.Errorf("shared counter group: error = %v", err)
	}
	if err := ValidateRules(nil); err != nil {
		t.Errorf("an empty rule set is valid: %v", err)
	}
}

func TestCounterKeys(t *testing.T) {
	if k := windowKey("g1", LimitTokens, 60, "app_id:42|model:gpt-4o", 1711900800); k != "rl:w:g1:tokens:60:app_id:42|model:gpt-4o:1711900800" {
		t.Errorf("window key %s", k)
	}
	if k := concurrentKey("g1", "app_id:42"); k != "rl:c:g1:app_id:42" {
		t.Errorf("concurrent key %s", k)
	}
}
