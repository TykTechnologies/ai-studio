package toolrule

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

var issued = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	return pub, priv
}

func testBundle() Bundle {
	return Bundle{PackID: "eng", Version: "3", Checksum: "c", AgentType: "claude_code", IssuedAt: issued, ExpiresAt: issued.Add(Lifetime),
		Rules: []Rule{{ID: "a", Rule: "shell:rm *", Outcome: Deny, Mode: Enforce, OnUnavailable: Deny}},
		MCP:   &MCPRules{Mode: LogOnly, Allow: []MCPMatch{}}}
}

func TestBundle(t *testing.T) {
	pub, priv := newKey(t)
	otherPub, otherPriv := newKey(t)
	raw, err := Sign(testBundle(), "k1", priv)
	require.NoError(t, err)
	trusted := map[string]ed25519.PublicKey{"k0": otherPub, "k1": pub}

	got, err := Verify(raw, trusted, issued)
	require.NoError(t, err)
	assert.Equal(t, testBundle(), *got, "an empty allowlist stays one")

	for name, tc := range map[string]struct {
		at   time.Time
		want error
	}{
		"at the end":            {issued.Add(Lifetime), nil},
		"late, clock tolerance": {issued.Add(Lifetime + ClockTolerance), nil},
		"expired":               {issued.Add(Lifetime + ClockTolerance + time.Second), ErrExpired},
		"early, tolerance":      {issued.Add(-ClockTolerance), nil},
		"not valid yet":         {issued.Add(-ClockTolerance - time.Second), ErrNotYetValid},
	} {
		_, err := Verify(raw, trusted, tc.at)
		assert.ErrorIs(t, err, tc.want, name)
	}

	_, err = Verify(raw, map[string]ed25519.PublicKey{"k0": otherPub}, issued)
	assert.ErrorIs(t, err, ErrUnknownKey)
	_, err = Verify(raw, map[string]ed25519.PublicKey{"k1": otherPub}, issued)
	assert.ErrorIs(t, err, ErrSignature)
	_, err = Verify(raw, map[string]ed25519.PublicKey{"k1": pub[:5]}, issued)
	assert.ErrorIs(t, err, ErrSignature, "a key that is no key")
	wrong, err := Sign(testBundle(), "k1", otherPriv)
	require.NoError(t, err)
	_, err = Verify(wrong, trusted, issued)
	assert.ErrorIs(t, err, ErrSignature)

	var env envelope
	require.NoError(t, json.Unmarshal(raw, &env))
	env.Payload = bytes.Replace(env.Payload, []byte("deny"), []byte("ask"), 1)
	tampered, err := json.Marshal(env)
	require.NoError(t, err)
	_, err = Verify(tampered, trusted, issued)
	assert.ErrorIs(t, err, ErrSignature)
	for _, bad := range []string{"", "null", "{}", "[]", `{"key_id":"k1"}`, string(raw[:len(raw)/2])} {
		_, err = Verify([]byte(bad), trusted, issued)
		assert.Error(t, err, "%q", bad)
	}
}

func TestSign_Refuses(t *testing.T) {
	_, priv := newKey(t)
	b := testBundle()
	_, err := Sign(b, "", priv)
	assert.Error(t, err, "no key id")
	_, err = Sign(b, "k", priv[:3])
	assert.Error(t, err, "no key")
	b.Rules[0].Rule = "nope"
	_, err = Sign(b, "k", priv)
	assert.Error(t, err, "no client could read it")
	b = testBundle()
	b.ExpiresAt = time.Time{}
	_, err = Sign(b, "k", priv)
	assert.Error(t, err, "no expiry")

	for value, ok := range map[Outcome]bool{"": true, Allow: true, Deny: true, Ask: false, "block": false} {
		b = testBundle()
		b.Rules[0].OnUnavailable = value
		_, err = Sign(b, "k", priv)
		assert.Equal(t, ok, err == nil, "on_unavailable %q: %v", value, err)
	}
	for mode, ok := range map[Mode]bool{"": true, Enforce: true, LogOnly: true, "default": false} {
		b = testBundle()
		b.MCP = &MCPRules{Mode: mode}
		_, err = Sign(b, "k", priv)
		assert.Equal(t, ok, err == nil, "MCP mode %q: %v", mode, err)
	}
}

func TestSeed(t *testing.T) {
	pub, priv := newKey(t)
	raw, err := Sign(testBundle(), "k1", priv)
	require.NoError(t, err)
	file, err := json.Marshal(Seed{Studio: "https://studio.example.com", Keys: map[string]ed25519.PublicKey{"k1": pub}, Bundle: raw})
	require.NoError(t, err)

	// Expired for years as a download, and still in force as a seed.
	seed, b, err := ParseSeed(append([]byte("\ufeff"), file...))
	require.NoError(t, err)
	assert.Equal(t, "https://studio.example.com", seed.Studio)
	assert.Equal(t, testBundle(), *b)
	_, err = Verify(seed.Bundle, seed.Keys, issued.AddDate(3, 0, 0))
	assert.ErrorIs(t, err, ErrExpired)

	_, _, err = ParseSeed(bytes.Replace(file, []byte(`"payload":"`), []byte(`"payload":"AAAA`), 1))
	assert.Error(t, err)
	_, _, err = ParseSeed([]byte(`{}`))
	assert.Error(t, err)
}

func TestSeedPath(t *testing.T) {
	assert.Equal(t, "/opt/tyk-ai/tyk-ai-rules-codex.json", SeedPath("linux", "codex"))
	assert.Equal(t, "/opt/tyk-ai/tyk-ai-rules-claude_code.json", SeedPath("darwin", "claude_code"))
	assert.Equal(t, `C:\Program Files\tyk-ai\tyk-ai-rules-codex.json`, SeedPath("windows", "codex"))
	for _, other := range []string{"", "../x", "a/b", `a\b`, "a.b", "a:b"} {
		assert.Empty(t, SeedPath("linux", other), "%q is no agent type", other)
	}
}

func TestMCPRules_Server(t *testing.T) {
	required := []MCPServer{{Name: "wiki", URL: "https://MCP.example.com/wiki"}, {Name: "local", Command: []string{"npx", "tool"}}}
	url := func(u string) []MCPMatch { return []MCPMatch{{URL: u}} }
	for name, tc := range map[string]struct {
		rules  MCPRules
		server string
		want   MCPResult
	}{
		"no lists":                   {MCPRules{}, "x", MCPAllowed},
		"nothing allowed":            {MCPRules{Allow: []MCPMatch{}}, "x", MCPDenied},
		"allowed by name":            {MCPRules{Allow: []MCPMatch{{Name: "x"}}}, "x", MCPAllowed},
		"an empty entry allows none": {MCPRules{Allow: []MCPMatch{{}}}, "x", MCPDenied},
		"another name":               {MCPRules{Allow: []MCPMatch{{Name: "x"}}}, "y", MCPDenied},
		"denied by name":             {MCPRules{Deny: []MCPMatch{{Name: "claude.ai Slack"}}}, "claude_ai_Slack", MCPDenied},
		"denied by URL, unknown":     {MCPRules{Deny: url("https://mcp.example.com/*")}, "x", MCPNotEvaluable},
		"denied by URL, mapped":      {MCPRules{Deny: url("https://mcp.example.com/*"), Required: required}, "wiki", MCPDenied},
		"other URL, mapped":          {MCPRules{Deny: url("https://evil.example.com/*"), Required: required}, "wiki", MCPAllowed},
		"denied by command, mapped":  {MCPRules{Deny: []MCPMatch{{Command: []string{"npx", "tool"}}}, Required: required}, "local", MCPDenied},
		"denied by command, unknown": {MCPRules{Deny: []MCPMatch{{Command: []string{"npx"}}}}, "x", MCPNotEvaluable},
		"allowed by URL, unknown":    {MCPRules{Allow: url("https://mcp.example.com/*")}, "x", MCPNotEvaluable},
		"allowed by URL, mapped":     {MCPRules{Allow: url("https://mcp.example.com/*"), Required: required}, "wiki", MCPAllowed},
		"pair, other name":           {MCPRules{Allow: []MCPMatch{{Name: "a", URL: "https://a"}}}, "x", MCPDenied},
		"pair, URL unknown":          {MCPRules{Allow: []MCPMatch{{Name: "x", URL: "https://a"}}}, "x", MCPNotEvaluable},
		"deny beats allow":           {MCPRules{Allow: []MCPMatch{{Name: "x"}}, Deny: []MCPMatch{{Name: "x"}}}, "x", MCPDenied},
		"not allowed, URL denied":    {MCPRules{Allow: []MCPMatch{}, Deny: url("https://a")}, "x", MCPDenied},
	} {
		assert.Equal(t, tc.want, tc.rules.Server(tc.server), name)
	}
}

// The lists mean the same here as in the settings that package emit writes for
// the agents.
func TestMCPRules_AsEmit(t *testing.T) {
	servers := []MCPServer{
		{Name: "wiki", URL: "https://mcp.example.com/wiki"},
		{Name: "Wiki", URL: "https://mcp.example.com/WIKI"},
		{Name: "wiki", URL: "HTTPS://MCP.Example.com/wiki"},
		{Name: "port", URL: "https://mcp.example.com:443/wiki"},
		{Name: "port", URL: "https://mcp.example.com:8443/wiki"},
		{Name: "dot", URL: "https://mcp.example.com./wiki"},
		{Name: "bare", URL: "https://mcp.example.com"},
		{Name: "query", URL: "https://mcp.example.com/wiki?a=B"},
		{Name: "local", Command: []string{"npx", "tool"}},
		{Name: "local", Command: []string{"npx", "Tool"}},
		{Name: "local", Command: []string{"npx", "tool", "x"}},
		{Name: "neither"},
		{Name: "a.b", URL: "https://a.b/c"},
		{Name: "a_b"},
		{Name: "claude.ai Slack"},
	}
	entries := []MCPMatch{
		{}, {Name: "wiki"}, {Name: "WIKI"}, {Name: "a.b"}, {Name: "a_b"}, {Name: "claude.ai Slack"}, {Name: "claude_ai_Slack"}, {Name: "*"}, {Name: "wi*"},
		{URL: "https://mcp.example.com/wiki"}, {URL: "https://MCP.example.com/wiki"}, {URL: "https://mcp.example.com/*"}, {URL: "https://mcp.example.com*"},
		{URL: "https://mcp.example.com:443/*"}, {URL: "https://mcp.example.com:*/wiki"}, {URL: "https://*.example.com/w*i"}, {URL: "https://mcp.example.com"}, {URL: "*"}, {URL: "https://a.b/C"},
		{Command: []string{"npx", "tool"}}, {Command: []string{"npx"}}, {Command: []string{"npx", "*"}}, {Command: []string{}},
		{Name: "wiki", URL: "https://mcp.example.com/*"}, {Name: "local", URL: "https://mcp.example.com/*"}, {Name: "local", Command: []string{"npx", "tool"}},
	}
	// These differ on purpose. The hook only sees the name as Claude Code
	// spells it, so here two names are the same if they are spelled the same.
	// An agent's settings have the name itself.
	spelling := map[[2]string]bool{{"a.b", "a_b"}: true, {"a_b", "a.b"}: true, {"claude_ai_Slack", "claude.ai Slack"}: true}
	for _, s := range servers {
		for _, e := range entries {
			want := emit.MatchServers([]agentpolicy.MCPMatch{{Name: e.Name, URL: e.URL, Command: e.Command}})(agentpolicy.MCPServer{Name: s.Name, URL: s.URL, Command: s.Command}) ||
				spelling[[2]string{e.Name, s.Name}]
			required := []MCPServer{s}
			denied := (&MCPRules{Deny: []MCPMatch{e}, Required: required}).Server(s.Name) == MCPDenied
			allowed := (&MCPRules{Allow: []MCPMatch{e}, Required: required}).Server(s.Name) == MCPAllowed
			assert.Equal(t, [2]bool{want, want}, [2]bool{denied, allowed}, "%+v on %+v", e, s)
		}
	}
	// A policy without the section says nothing.
	assert.Empty(t, (*MCPRules)(nil).Server("wiki"))
	// Two servers with one spelling: which one it is cannot be told.
	two := MCPRules{Deny: []MCPMatch{{URL: "https://b"}}, Required: []MCPServer{{Name: "a.b", URL: "https://a"}, {Name: "a_b", URL: "https://b"}}}
	assert.Equal(t, MCPNotEvaluable, two.Server("a_b"))
}

// A policy's MCP section means the same after its way through a bundle. An
// empty allow list allows no server, and a missing one any.
func TestMCPRules_JSON(t *testing.T) {
	_, priv := newKey(t)
	for section, server := range map[string]MCPResult{
		`{}`:           MCPAllowed,
		`{"allow":[]}`: MCPDenied,
		`{"allow":[],"required":[{"name":"x","command":["a","b"]}]}`:                                                                                      MCPDenied,
		`{"allow":[{"name":"y"},{"url":"https://a/*"},{"name":"z","command":["a"]}],"deny":[{"name":"w"}],"required":[{"name":"x","url":"https://a/b"}]}`: MCPAllowed,
	} {
		var policy agentpolicy.MCP
		require.NoError(t, json.Unmarshal([]byte(section), &policy))
		written, err := json.Marshal(policy)
		require.NoError(t, err)
		b := testBundle()
		b.MCP = nil
		require.NoError(t, json.Unmarshal(written, &b.MCP))
		assert.Equal(t, server, b.MCP.Server("x"), section)

		raw, err := Sign(b, "k", priv)
		require.NoError(t, err)
		got, err := verify(raw, map[string]ed25519.PublicKey{"k": priv.Public().(ed25519.PublicKey)})
		require.NoError(t, err)
		assert.Equal(t, policy.Allow == nil, got.MCP.Allow == nil, section)
		assert.Equal(t, server, got.MCP.Server("x"), section)
		back, err := json.Marshal(got.MCP)
		require.NoError(t, err)
		assert.JSONEq(t, section, string(back))
	}

	// The types have the same fields, except for enforcement (see MCPRules) and
	// the mode, which is tested where bundles are made.
	fields := func(v any) (out []string) {
		for _, f := range reflect.VisibleFields(reflect.TypeOf(v)) {
			tag := f.Tag.Get("json")
			if name, _, _ := strings.Cut(tag, ","); name != "" && name != "enforcement" && name != "mode" {
				out = append(out, f.Name+" "+tag)
			}
		}
		return out
	}
	assert.Equal(t, fields(agentpolicy.MCP{}), fields(MCPRules{}))
	assert.Equal(t, fields(agentpolicy.MCPMatch{}), fields(MCPMatch{}))
	assert.Equal(t, fields(agentpolicy.MCPServer{}), fields(MCPServer{}))
}
