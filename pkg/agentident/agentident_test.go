package agentident

import (
	"bufio"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hdr(kv ...string) http.Header {
	h := http.Header{}
	for i := 0; i+1 < len(kv); i += 2 {
		h.Add(kv[i], kv[i+1])
	}
	return h
}

func recordedHeaders(t testing.TB, file string) []http.Header {
	t.Helper()
	f, err := os.Open(file)
	require.NoError(t, err)
	defer f.Close()
	var out []http.Header
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var rec struct {
			Headers map[string]string `json:"headers"`
		}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec))
		h := http.Header{}
		for k, v := range rec.Headers {
			h.Set(k, v)
		}
		out = append(out, h)
	}
	require.NoError(t, sc.Err())
	require.NotEmpty(t, out)
	return out
}

// Every recorded request resolves to its agent, version and session.
func TestDetect_RecordedTraffic(t *testing.T) {
	want := map[string]struct{ typ, version, session string }{
		"claude-code-2.1.304": {ClaudeCode, "2.1.304", "X-Claude-Code-Session-Id"},
		"claude-code-2.1.355": {ClaudeCode, "2.1.355", "X-Claude-Code-Session-Id"},
		"claude-code-2.1.358": {ClaudeCode, "2.1.358", "X-Claude-Code-Session-Id"},
		"codex-cli-0.160.1":   {Codex, "0.160.1", "Session-Id"},
		"codex-cli-0.179.0":   {Codex, "0.179.0", "Session-Id"},
		"codex-cli-0.180.0":   {Codex, "0.180.0", "Session-Id"},
		"opencode-1.18.23":    {OpenCode, "1.18.23", "X-Session-Id"},
		"opencode-1.19.6":     {OpenCode, "1.19.6", "X-Opencode-Session-Id"},
		"opencode-2.6.6":      {OpenCode, "2.6.6", "X-Opencode-Session-Id"},
		"opencode-2.7.0":      {OpenCode, "2.7.0", "X-Opencode-Session-Id"},
		"goose-1.64.0":        {Goose, "", "Agent-Session-Id"}, // sends no version
		"copilot-cli-1.0.129": {Copilot, "1.0.129", "X-Client-Session-Id"},
	}
	files, err := filepath.Glob("../../testdata/agent_tracing/harness/*/*.jsonl")
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, file := range files {
		dir := filepath.Base(filepath.Dir(file))
		w, ok := want[dir]
		require.True(t, ok, "no expectation for %s", dir)
		seen[dir] = true
		for i, h := range recordedHeaders(t, file) {
			a := Detect(h)
			assert.Equal(t, a.Type != "", Detects(a.Type))
			assert.Equal(t, w.typ, a.Type, "%s:%d", file, i+1)
			assert.Equal(t, w.version, a.Version, "%s:%d", file, i+1)
			assert.True(t, a.SignalsVerified)
			assert.NotEmpty(t, h.Get(w.session), "%s:%d", file, i+1)
			assert.Equal(t, h.Get(w.session), a.SessionID(h), "%s:%d", file, i+1)
			_, sighted := (*Matcher)(nil).Sight(h)
			assert.False(t, sighted, "a recognised agent is not a sighting")
		}
	}
	assert.Len(t, seen, len(want), "a recording is missing")
}

func TestDetect_Versions(t *testing.T) {
	for _, tc := range []struct {
		ua, typ, version string
		verified         bool
	}{
		{"claude-cli/2.1.0", ClaudeCode, "2.1.0", true},
		{"claude-cli/2.0.99 (external, cli)", ClaudeCode, "2.0.99", false},
		{"claude-cli/2.1.304-beta.1", ClaudeCode, "2.1.304-beta.1", true},
		{"claude-cli/", ClaudeCode, "", false},
		{"claude-cli/x.y", ClaudeCode, "", false},
		{"claude-cli/2.1.3.4", ClaudeCode, "", false},
		{"claude-cli/2.1." + strings.Repeat("9", 100), ClaudeCode, "", false},
		{"claude-cli/2.1.304-" + strings.Repeat("a", 100), ClaudeCode, "", false},
		{"codex_cli_rs/0.160.0 (Mac OS)", Codex, "0.160.0", true},
		{"codex_exec/0.159.9", Codex, "0.159.9", false},
		{"codex", Codex, "", false},
		{"opencode/1.18.0", OpenCode, "1.18.0", true},
		{"opencode/latest/2.6.6/cli", OpenCode, "2.6.6", true},
		{"opencode/latest", OpenCode, "", false},
		{"copilot-agent-runtime/1.0.129", Copilot, "1.0.129", true},
		{"copilot-agent-runtime/1.0.128", Copilot, "1.0.128", false},
		{"copilot-agent-runtime", Copilot, "", false},
		{"copilot-agent-runtime-x/1.0.129", "", "", false},
		{"GitHubCopilotChat/0.30.0", "", "", false}, // no recording of it
		{"GeminiCLI-tui/0.74.1/gemini-3-pro (linux; x64; terminal)", GeminiCLI, "0.74.1", true},
		{"GeminiCLI/0.74.1/gemini-3-pro (linux; x64)", GeminiCLI, "0.74.1", true},
		{"GeminiCLI-tui/dev/gemini-3-pro", GeminiCLI, "", false},
		{"GeminiCLIx/0.74.1", "", "", false},
		{"google-genai-sdk/1.30.0 gl-node/v22", "", "", false},
		{"my-claude-cli/2.1.304", "", "", false},
		{"", "", "", false},
	} {
		a := Detect(hdr("User-Agent", tc.ua))
		assert.Equal(t, Agent{Type: tc.typ, Version: tc.version, SignalsVerified: tc.verified}, a, tc.ua)
	}
}

// The version comes only from the agent's own User-Agent product. Codex
// recognised by its Originator alone has none, so its session is not read.
func TestDetect_VersionOfAnotherProduct(t *testing.T) {
	const id = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	for _, ua := range []string{"node/22.0.0", "OpenAI/Python 2.1.0", "Mozilla/5.0 codex/0.179.0", "x", ""} {
		h := hdr("User-Agent", ua, "Originator", "codex_vscode", "Session-Id", id, "Thread-Id", id)
		assert.Equal(t, Agent{Type: Codex}, Detect(h), ua)
		assert.Empty(t, Detect(h).SessionID(h), ua)
	}
	// Another agent's own User-Agent decides over an Originator.
	h := hdr("User-Agent", "opencode/1.19.6", "Originator", "codex_exec")
	assert.Equal(t, Agent{Type: OpenCode, Version: "1.19.6", SignalsVerified: true}, Detect(h))
	// Claude Code, OpenCode and Goose are recognised by no other header than
	// the one their version (Goose: none) comes from.
	for _, h := range []http.Header{
		hdr("User-Agent", "node/22.0.0", "X-Claude-Code-Session-Id", id),
		hdr("User-Agent", "node/22.0.0", "X-Opencode-Session-Id", "ses_12345678"),
		hdr("User-Agent", "node/22.0.0", "X-Client-Session-Id", id, "X-Initiator", "user"),
	} {
		assert.Equal(t, Agent{}, Detect(h))
	}
	h = hdr("User-Agent", "node/22.0.0", "Agent-Session-Id", "20261222_1")
	assert.Equal(t, Agent{Type: Goose, SignalsVerified: true}, Detect(h))
}

func TestSessions(t *testing.T) {
	const id = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	const cx, oc = "codex_exec/0.179.0", "opencode/latest/2.6.6/cli"
	for name, tc := range map[string]struct {
		h          http.Header
		own, group string
		invalid    []string
	}{
		"opencode v2 sub-agent": {hdr("User-Agent", oc, "X-Session-Id", "ses_rootroot", "X-Opencode-Session-Id", "ses_childchild"), "ses_childchild", "ses_rootroot", nil},
		"opencode own only":     {hdr("User-Agent", oc, "X-Opencode-Session-Id", "ses_childchild"), "ses_childchild", "ses_childchild", nil},
		"opencode 1.18":         {hdr("User-Agent", "opencode/1.18.23", "X-Session-Affinity", "ses_rootroot"), "ses_rootroot", "ses_rootroot", nil},
		"opencode bad and repeated": {hdr("User-Agent", oc, "X-Opencode-Session-Id", "nope", "X-Session-Id", "ses_rootroot", "X-Session-Id", "ses_rootroot"),
			"", "", []string{"x-opencode-session-id:format", "x-session-id:repeated"}},
		"codex thread only": {hdr("User-Agent", cx, "Thread-Id", id), id, id, nil},
		"empty value":       {hdr("User-Agent", cx, "Session-Id", " "), "", "", nil},
	} {
		var invalid []string
		own, group := Detect(tc.h).Sessions(tc.h, func(header, reason string) { invalid = append(invalid, header+":"+reason) })
		assert.Equal(t, tc.own, own, name)
		assert.Equal(t, tc.group, group, name)
		assert.Equal(t, tc.invalid, invalid, name)
		assert.Equal(t, own, Detect(tc.h).SessionID(tc.h), name)
	}
}

func TestSessionID(t *testing.T) {
	const id = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	const cc, cx, oc = "claude-cli/2.1.304", "codex_exec/0.179.0", "opencode/latest/2.6.6/cli"
	for name, tc := range map[string]struct {
		h    http.Header
		want string
	}{
		"lower case":             {hdr("User-Agent", cc, "X-Claude-Code-Session-Id", strings.ToUpper(id)), id},
		"unverified version":     {hdr("User-Agent", "claude-cli/1.0.0", "X-Claude-Code-Session-Id", id), ""},
		"not a uuid":             {hdr("User-Agent", cc, "X-Claude-Code-Session-Id", "nope"), ""},
		"repeated":               {hdr("User-Agent", cc, "X-Claude-Code-Session-Id", id, "X-Claude-Code-Session-Id", id), ""},
		"another agent's header": {hdr("User-Agent", cx, "X-Claude-Code-Session-Id", id), ""},
		"codex root session":     {hdr("User-Agent", cx, "Session-Id", id, "Thread-Id", "01a29c67-4362-70f2-88e5-c1e59a813e77"), id},
		"opencode v2 sub-agent":  {hdr("User-Agent", oc, "X-Session-Id", "ses_rootroot", "X-Opencode-Session-Id", "ses_childchild"), "ses_childchild"},
		"opencode too long":      {hdr("User-Agent", oc, "X-Session-Id", "ses_"+strings.Repeat("a", 5000)), ""},
		"goose":                  {hdr("Agent-Session-Id", "20261222_1"), "20261222_1"},
		"goose shape only":       {hdr("Agent-Session-Id", "20261222_"), ""},
		"another Agent-Session":  {hdr("Agent-Session-Id", id), ""},
	} {
		assert.Equal(t, tc.want, Detect(tc.h).SessionID(tc.h), name)
	}
}

// Values copied from headers are at most 64 bytes.
func TestDetect_LengthCaps(t *testing.T) {
	version := "2.1.304-" + strings.Repeat("a", 56) // 64 bytes
	assert.Equal(t, version, Detect(hdr("User-Agent", "claude-cli/"+version)).Version)
	assert.Equal(t, Agent{Type: ClaudeCode}, Detect(hdr("User-Agent", "claude-cli/"+version+"a")))

	session := "ses_" + strings.Repeat("a", 60) // 64 bytes
	h := hdr("User-Agent", "opencode/1.19.6", "X-Session-Id", session)
	assert.Equal(t, session, Detect(h).SessionID(h))
	h = hdr("User-Agent", "opencode/1.19.6", "X-Session-Id", session+"a")
	assert.Empty(t, Detect(h).SessionID(h))
}

func TestSight(t *testing.T) {
	for ua, want := range map[string]Client{
		"Cursor-Agent/3.2.1 (linux)":     {Product: "cursor-agent", Version: "3.2.1"},
		"myagent/dev":                    {Product: "myagent"},
		"OpenAI/Python 2.1.0":            {},
		"Mozilla/5.0 (X11)":              {},
		"python-httpx/0.28.1":            {},
		"claude-cli/2.1.304":             {},
		"no version here":                {},
		"bad product/1.0":                {},
		strings.Repeat("a", 65) + "/1.0": {},
		"evil\"><script>/1.0":            {},
		"":                               {},
	} {
		got, ok := (*Matcher)(nil).Sight(hdr("User-Agent", ua))
		assert.Equal(t, want, got, ua)
		assert.Equal(t, want.Product != "", ok, ua)
	}
}

// Most traffic is no agent at all; it must cost no allocation.
func TestDetect_NoMatchDoesNotAllocate(t *testing.T) {
	h := noMatch()
	assert.Zero(t, testing.AllocsPerRun(100, func() {
		if a := Detect(h); a.Type != "" || a.SessionID(h) != "" {
			t.Fatal("matched")
		}
	}))
}

func noMatch() http.Header {
	return hdr("User-Agent", "OpenAI/Python 2.1.0", "Authorization", "Bearer x", "Content-Type", "application/json",
		"X-Stainless-Lang", "python", "X-Stainless-Retry-Count", "0", "Accept", "application/json")
}

func BenchmarkDetect(b *testing.B) {
	for _, c := range []struct {
		name string
		h    http.Header
	}{
		{"no-match", noMatch()},
		{"claude-code", hdr("User-Agent", "claude-cli/2.1.304 (external, cli)", "X-Claude-Code-Session-Id", "c8f8137c-8377-4e3d-81ad-c20c1b346bb2")},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = Detect(c.h).SessionID(c.h)
			}
		})
	}
}
