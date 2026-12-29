package agentident

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDetect_CodexProducts(t *testing.T) {
	for v, want := range map[string]string{
		"codex_cli_rs/0.160.0 (Mac OS)": Codex, "codex_exec/0.179.0": Codex, "codex-tui/0.179.0": Codex,
		"codex_vscode/0.179.0": Codex, "codex_sdk_ts/0.179.0": Codex, "Codex Desktop/26.1.0": Codex,
		"codexboard/1.2.3": "", "codex_board/1.2.3": "", "Codexboard/1.2.3": "", "codexx": "",
	} {
		assert.Equal(t, want, Detect(hdr("User-Agent", v)).Type, "User-Agent %s", v)
		assert.Equal(t, want, Detect(hdr("User-Agent", "node/22.0.0", "Originator", strings.Split(v, "/")[0])).Type, "Originator %s", v)
	}
	c, ok := (*Matcher)(nil).Sight(hdr("User-Agent", "codexboard/1.2.3"))
	assert.True(t, ok, "it is a client of its own")
	assert.Equal(t, Client{Product: "codexboard", Version: "1.2.3"}, c)
}

func TestParsePattern(t *testing.T) {
	for in, want := range map[string]string{
		"acme-agent": "acme-agent", " Acme-Agent ": "acme-agent", "acme-*": "acme-*", "acm*": "acm*", "a": "a",
		"claude": "claude", "codexboard": "codexboard", strings.Repeat("a", 64): strings.Repeat("a", 64),
	} {
		got, err := ParsePattern(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	for _, in := range []string{
		"", "*", "ac*", "acme*agent", "acme**", "acme/1", "acme agent", "^acme.+$", "acme(", strings.Repeat("a", 65),
		"node", "Python-Requests", "python*", "moz*", // common clients
		"claude-cli", "claude*", "codex_exec", "codex*", "OpenCode", "open*", "copilot-agent-runtime", "copilot-*", "GeminiCLI", "GeminiCLI-tui", "geminicli-x", "gemini*", // built-in agents
	} {
		_, err := ParsePattern(in)
		assert.Error(t, err, in)
	}
}

func TestMatcher_Detect(t *testing.T) {
	m, err := NewMatcher([]CustomAgent{
		{Type: "acme_any", Pattern: "acme-*"}, {Type: "acme_ci", Pattern: "acme-ci-*"}, {Type: "acme_bot", Pattern: "acme-ci-bot"},
	})
	require.NoError(t, err)
	for ua, want := range map[string]Agent{
		"acme-x/1.2.3 (linux)":      {Type: "acme_any", Version: "1.2.3"},
		"ACME-CI-7/2.0":             {Type: "acme_ci", Version: "2.0"},
		"acme-ci-bot/dev":           {Type: "acme_bot"},
		"acme-ci-bot":               {Type: "acme_bot"},
		"acme-ci-bot (internal)":    {Type: "acme_bot"},
		"acme/1.0":                  {},
		"my-acme-x/1.0":             {},
		"Mozilla/5.0 acme-x/1.0":    {}, // only the first product counts
		"":                          {},
		"claude-cli/2.1.304 (x)":    Detect(hdr("User-Agent", "claude-cli/2.1.304")),
		strings.Repeat("acme-", 40): {},
	} {
		h := hdr("User-Agent", ua)
		a := m.Detect(h)
		assert.Equal(t, want, a, ua)
		if want.Type != "" {
			_, ok := m.Sight(h)
			assert.False(t, ok, ua)
		}
		if strings.HasPrefix(want.Type, "acme") {
			assert.Nil(t, a.Call(h))
			assert.Empty(t, a.SessionID(hdr("User-Agent", ua, "Session-Id", "0192f3a1-0000-7000-8000-000000000000")))
			_, ok := (*Matcher)(nil).Sight(h)
			assert.Equal(t, strings.Contains(ua, "/"), ok, "without the custom type %s is unknown", ua)
		}
	}
	// The longest beginning wins in either order.
	short, long := CustomAgent{Type: "acme_any", Pattern: "acme-*"}, CustomAgent{Type: "acme_ci", Pattern: "acme-ci-*"}
	for _, agents := range [][]CustomAgent{{short, long}, {long, short}} {
		m, err := NewMatcher(agents)
		require.NoError(t, err)
		assert.Equal(t, "acme_ci", m.Detect(hdr("User-Agent", "acme-ci-7/2.0")).Type)
		assert.Equal(t, "acme_any", m.Detect(hdr("User-Agent", "acme-x/2.0")).Type)
	}
	assert.Equal(t, Agent{Type: Goose, SignalsVerified: true}, m.Detect(hdr("Agent-Session-Id", "20261222_1")))
}

// What an edge gets from its hub is checked again; a bad entry costs only
// itself.
func TestNewMatcher_LeavesOutWhatItCannotUse(t *testing.T) {
	m, err := NewMatcher([]CustomAgent{{Type: "bad", Pattern: ".*"}, {Type: "", Pattern: "nameless"}, {Type: "good", Pattern: "good-agent"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"bad"`)
	assert.Equal(t, "good", m.Detect(hdr("User-Agent", "good-agent/1.0")).Type)
	assert.Empty(t, m.Detect(hdr("User-Agent", "nameless/1.0")).Type)

	many := make([]CustomAgent, MaxCustomAgents+5)
	for i := range many {
		many[i] = CustomAgent{Type: "t", Pattern: "agent-" + strings.Repeat("x", 1+i%50) + "*"}
	}
	m, err = NewMatcher(many)
	require.Error(t, err)
	assert.Len(t, m.prefixes, MaxCustomAgents)
}

// A type that had a pattern before the gateway recognised it itself keeps it:
// an older edge needs it, and it can name another client too.
func TestNewMatcher_TypeNowBuiltin(t *testing.T) {
	m, err := NewMatcher([]CustomAgent{{Type: Copilot, Pattern: "copilot-agent-runtime"}, {Type: GeminiCLI, Pattern: "our-gemini"}})
	require.NoError(t, err)
	assert.Equal(t, Copilot, m.Detect(hdr("User-Agent", "copilot-agent-runtime/1.0.129")).Type)
	assert.Equal(t, Agent{Type: GeminiCLI, Version: "1.2"}, m.Detect(hdr("User-Agent", "our-gemini/1.2")))
	_, err = NewMatcher([]CustomAgent{{Type: "ours", Pattern: "copilot-agent-runtime"}})
	assert.Error(t, err, "its calls are Copilot's now, which an admin should know")
	_, err = NewMatcher([]CustomAgent{{Type: GeminiCLI, Pattern: "copilot-agent-runtime"}})
	assert.Error(t, err, "another built-in type's")

	// A pattern with a "*" still names the other clients.
	for _, types := range [][2]string{{Copilot, GeminiCLI}, {"ours", "theirs"}} {
		m, err = NewMatcher([]CustomAgent{{Type: types[0], Pattern: "copilot*"}, {Type: types[1], Pattern: "gemini*"}, {Type: "grok_build", Pattern: "grok*"}})
		require.NoError(t, err)
		for ua, want := range map[string]string{
			"copilot-other/1.2": types[0], "gemini-other/1.2": types[1], "grok-shell/1.2": "grok_build",
			"copilot-agent-runtime/1.0.129": Copilot, "GeminiCLI/0.74.1/x (linux)": GeminiCLI, "GeminiCLI-tui/0.74.1/x (linux)": GeminiCLI,
		} {
			assert.Equal(t, want, m.Detect(hdr("User-Agent", ua)).Type, ua)
		}
	}
}

func TestParseClient(t *testing.T) {
	for _, c := range []Client{{Product: "acme"}, {Product: "acme-x.y_z", Version: "1.2.3-beta"}} {
		got, ok := ParseClient(c.String())
		assert.True(t, ok)
		assert.Equal(t, c, got)
	}
	for _, s := range []string{"", "/1.0", "Acme/1.0", "acme/dev", "acme x/1.0", "acme/1.0 (linux)", "acme/1.0/x", strings.Repeat("a", 65), "acme\x00", "<b>/1.0"} {
		_, ok := ParseClient(s)
		assert.False(t, ok, s)
	}
}

func TestOlderVersion(t *testing.T) {
	for _, tc := range []struct {
		v, floor  string
		older, ok bool
	}{
		{"2.1.0", "2.1.1", true, true}, {"2.1.1", "2.1.1", false, true}, {"2.10.0", "2.9.9", false, true},
		{"0.99", "1.0", true, true}, {"2.1.0-beta", "2.1.0", false, true}, {"", "2.1.0", false, false}, {"dev", "2.1.0", false, false},
	} {
		older, ok := OlderVersion(tc.v, tc.floor)
		assert.Equal(t, tc.older, older, tc.v)
		assert.Equal(t, tc.ok, ok, tc.v)
	}
}

// The matcher runs on every request: with the most patterns allowed, a
// client that matches none still costs little and allocates at most the
// lower-cased name.
func fullMatcher() *Matcher {
	agents := make([]CustomAgent, MaxCustomAgents)
	for i := range agents {
		agents[i] = CustomAgent{Type: "t", Pattern: "agent-" + strings.Repeat("x", 1+i%50) + "*"}
	}
	m, _ := NewMatcher(agents)
	return m
}

func TestMatcher_NoMatchDoesNotAllocate(t *testing.T) {
	m, h := fullMatcher(), hdr("User-Agent", "python-httpx/0.28.1")
	assert.Zero(t, testing.AllocsPerRun(100, func() { m.Detect(h); m.Sight(h) }))
}

func BenchmarkMatcher_FullNoMatch(b *testing.B) {
	m, h := fullMatcher(), hdr("User-Agent", "agent-"+strings.Repeat("x", 49)+"y/0.28.1")
	b.ReportAllocs()
	for b.Loop() {
		m.Detect(h)
	}
}
