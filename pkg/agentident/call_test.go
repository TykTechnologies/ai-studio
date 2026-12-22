package agentident

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	id1 = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	id2 = "01a29c67-4362-70f2-88e5-c1e59a813e77"
	id3 = "01a29c67-44bb-75b3-8c8a-bf8c0432992f"
)

// recordedCalls are the calls of one recorded run, in order.
func recordedCalls(t *testing.T, file, run string) []*Call {
	t.Helper()
	var out []*Call
	for _, h := range recordedRun(t, file, run) {
		c := Detect(h).Call(h)
		require.NotNil(t, c)
		out = append(out, c)
	}
	return out
}

// recordedRun are the headers of one recorded run's requests, in order.
func recordedRun(t *testing.T, file, run string) []http.Header {
	t.Helper()
	f, err := os.Open(filepath.Join("../../testdata/agent_tracing/harness", file))
	require.NoError(t, err)
	defer f.Close()
	var out []http.Header
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var rec struct {
			Run     string            `json:"run"`
			Headers map[string]string `json:"headers"`
		}
		require.NoError(t, json.Unmarshal(sc.Bytes(), &rec))
		if rec.Run != run {
			continue
		}
		h := http.Header{}
		for k, v := range rec.Headers {
			h.Set(k, v)
		}
		out = append(out, h)
	}
	require.NoError(t, sc.Err())
	require.NotEmpty(t, out, "%s has no run %s", file, run)
	return out
}

func classes(calls []*Call) string {
	var out []string
	for _, c := range calls {
		s := c.RequestClass
		if s == "" {
			s = "-"
		}
		if c.Compaction != "" {
			s += ":" + c.Compaction
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

// No recorded header is reported as malformed, and unrecognised clients have
// no call.
func TestCall_RecordedTrafficIsValid(t *testing.T) {
	files, err := filepath.Glob("../../testdata/agent_tracing/harness/*/*.jsonl")
	require.NoError(t, err)
	require.NotEmpty(t, files, "no recordings")
	for _, file := range files {
		for i, h := range recordedHeaders(t, file) {
			c := Detect(h).Call(h)
			if strings.Contains(file, "copilot") {
				assert.Nil(t, c)
				continue
			}
			require.NotNil(t, c, "%s:%d", file, i+1)
			assert.Empty(t, c.Invalid, "%s:%d", file, i+1)
		}
	}
}

func TestCall_ClaudeCodeRecorded(t *testing.T) {
	const file = "claude-code-2.1.355/anthropic-messages.jsonl"
	for run, want := range map[string]string{
		"cc-N1-nohints":     "- -",
		"cc-A1-fresh":       "main main",
		"cc-A3-compact":     "compaction:manual",
		"cc-D1-subagent":    "main subagent subagent subagent main",
		"cc-T1-interactive": "main main auxiliary auxiliary main auxiliary",
		"cc-E1-autocompact": "main main compaction:auto main compaction:auto main",
	} {
		calls := recordedCalls(t, file, run)
		assert.Equal(t, want, classes(calls), run)
		for _, c := range calls {
			hinted := c.RequestClass == ClassMain || c.RequestClass == ClassSubagent
			assert.Equal(t, hinted, c.TurnID != "", "%s: a turn only when the harness names it", run)
			want := AutonomyAutonomous
			if run == "cc-T1-interactive" {
				want = AutonomyInteractive
			}
			assert.Equal(t, want, c.Autonomy, run)
			assert.Empty(t, c.ParentSessionID)
		}
	}

	// Nested sub-agents: one turn, and each names the one that started it.
	nested := recordedCalls(t, file, "cc-D2-nested")
	parents := map[string]string{}
	for _, c := range nested {
		assert.Equal(t, nested[0].TurnID, c.TurnID)
		if c.SubagentID != "" {
			parents[c.SubagentID] = c.ParentSubagentID
		}
	}
	assert.Equal(t, map[string]string{
		"aa46c44678f0611a6": "",
		"ab6aeba587b65db13": "aa46c44678f0611a6",
		"a01ec6a9d17e2d79f": "ab6aeba587b65db13",
	}, parents)

	// 2.1.304 without hints still tells its sub-agents apart.
	assert.Equal(t, "- subagent subagent -", classes(recordedCalls(t, "claude-code-2.1.304/anthropic-messages.jsonl", "cc-D-subagent")))
}

func TestCall_CodexRecorded(t *testing.T) {
	const file = "codex-cli-0.179.0/openai-responses.jsonl"
	assert.Equal(t, "main main", classes(recordedCalls(t, "codex-cli-0.160.1/openai-responses.jsonl", "cx-A1-fresh")))
	assert.Equal(t, "compaction:auto main compaction:auto main", classes(recordedCalls(t, file, "cx-oai-A3-compact")))
	assert.Equal(t, "subagent subagent subagent subagent", classes(recordedCalls(t, file, "cx-oai-R1-review")))

	calls := recordedCalls(t, file, "cx-oai-D1-subagent")
	assert.Equal(t, "main main subagent subagent main", classes(calls))
	for _, c := range calls {
		assert.Equal(t, calls[0].TurnID, c.TurnID, "a sub-agent's calls belong to the user's prompt")
		assert.Equal(t, AutonomyAutonomous, c.Autonomy)
		assert.Empty(t, c.ParentSessionID, "the session is shared")
		assert.Empty(t, c.ParentSubagentID, "started by the main thread")
		assert.Equal(t, c.RequestClass == ClassSubagent, c.SubagentID != "")
	}
	assert.NotEmpty(t, calls[0].TurnID)
}

func TestCall_OpenCodeRecorded(t *testing.T) {
	for file, run := range map[string]string{
		"opencode-1.19.6/anthropic-messages.jsonl": "oc-v1-ant-D1-subagent",
		"opencode-1.19.6/openai-responses.jsonl":   "oc-v1-oai-D1-subagent",
		"opencode-2.6.6/anthropic-messages.jsonl":  "oc-v2-ant-D1-subagent",
		"opencode-2.6.6/openai-responses.jsonl":    "oc-v2-oai-D1-subagent",
	} {
		// The run starts in the main session.
		headers := recordedRun(t, file, run)
		main := Detect(headers[0]).SessionID(headers[0])
		require.NotEmpty(t, main, run)
		children := 0
		for _, h := range headers {
			c := Detect(h).Call(h)
			require.NotNil(t, c, run)
			assert.Empty(t, c.TurnID)
			assert.Equal(t, AutonomyUnknown, c.Autonomy)
			assert.Equal(t, c.ParentSessionID != "", c.RequestClass == ClassSubagent)
			if own := Detect(h).SessionID(h); own != main {
				assert.Equal(t, main, c.ParentSessionID, run)
				children++
			} else {
				assert.Empty(t, c.ParentSessionID, run)
			}
		}
		assert.Positive(t, children, run)
	}
}

func TestCall_GooseRecorded(t *testing.T) {
	for _, c := range recordedCalls(t, "goose-1.64.0/anthropic-messages.jsonl", "gs-ant-D1-subagent") {
		assert.Regexp(t, `^\d{8}_\d+$`, c.SessionID)
		assert.Equal(t, &Call{Agent: Goose, SessionID: c.SessionID, Autonomy: AutonomyUnknown}, c)
	}
}

func TestCall_Malformed(t *testing.T) {
	const (
		claude = "claude-cli/2.1.355 (external, cli)"
		codex  = "codex_cli_rs/0.179.0"
		oc     = "opencode/1.19.6"
	)
	meta := func(s string) http.Header {
		return hdr("User-Agent", codex, "Session-Id", id1, "Thread-Id", id1, "X-Codex-Turn-Metadata", s)
	}
	for _, tc := range []struct {
		name string
		h    http.Header
		want Call
	}{
		{"claude: everything malformed", hdr("User-Agent", claude, "X-Claude-Code-Session-Id", "x",
			"X-Claude-Code-Prompt-Id", "not-a-uuid", "X-Claude-Code-Agent-Id", "a b", "X-Claude-Code-Parent-Agent-Id", strings.Repeat("a", 65),
			"X-Claude-Code-Compaction", "never", "X-Claude-Code-Request-Class", "root"),
			Call{Agent: ClaudeCode, Autonomy: AutonomyInteractive, Invalid: []string{"x-claude-code-session-id", "x-claude-code-prompt-id",
				"x-claude-code-agent-id", "x-claude-code-parent-agent-id", "x-claude-code-compaction", "x-claude-code-request-class"}}},
		{"claude: a repeated header", hdr("User-Agent", claude, "X-Claude-Code-Prompt-Id", id1, "X-Claude-Code-Prompt-Id", id2),
			Call{Agent: ClaudeCode, Autonomy: AutonomyInteractive, Invalid: []string{"x-claude-code-prompt-id"}}},
		{"claude: an empty header", hdr("User-Agent", claude, "X-Claude-Code-Agent-Id", ""),
			Call{Agent: ClaudeCode, Autonomy: AutonomyInteractive}},
		{"claude: a bad class falls back to the sub-agent", hdr("User-Agent", claude, "X-Claude-Code-Agent-Id", "a1", "X-Claude-Code-Request-Class", "?"),
			Call{Agent: ClaudeCode, SubagentID: "a1", RequestClass: ClassSubagent, Autonomy: AutonomyInteractive, Invalid: []string{"x-claude-code-request-class"}}},
		{"claude: its own parent", hdr("User-Agent", claude, "X-Claude-Code-Agent-Id", "a1", "X-Claude-Code-Parent-Agent-Id", "a1"),
			Call{Agent: ClaudeCode, SubagentID: "a1", RequestClass: ClassSubagent, Autonomy: AutonomyInteractive}},
		{"claude: a parent without a sub-agent", hdr("User-Agent", claude, "X-Claude-Code-Parent-Agent-Id", "a1"),
			Call{Agent: ClaudeCode, Autonomy: AutonomyInteractive}},
		{"claude: a compaction without a class", hdr("User-Agent", claude, "X-Claude-Code-Compaction", "auto"),
			Call{Agent: ClaudeCode, RequestClass: ClassCompaction, Compaction: "auto", Autonomy: AutonomyInteractive}},
		{"claude: another entry point", hdr("User-Agent", "claude-cli/2.1.355 (external, sdk-ts, agent-sdk/0.3)"),
			Call{Agent: ClaudeCode, Autonomy: AutonomyUnknown}},
		{"claude: no comment", hdr("User-Agent", "claude-cli/2.1.355"), Call{Agent: ClaudeCode, Autonomy: AutonomyUnknown}},
		{"codex: not JSON", meta("{"), Call{Agent: Codex, Autonomy: AutonomyUnknown, Invalid: []string{"x-codex-turn-metadata"}}},
		{"codex: a wrong type keeps nothing", meta(`{"root_turn_id":"` + id3 + `","request_kind":7}`),
			Call{Agent: Codex, Autonomy: AutonomyUnknown, Invalid: []string{"x-codex-turn-metadata"}}},
		{"codex: empty metadata", meta(" "), Call{Agent: Codex, Autonomy: AutonomyUnknown}},
		{"codex: too long", meta(`{"turn_id":"` + id3 + `","workspaces":"` + strings.Repeat("x", maxTurnMetadata) + `"}`),
			Call{Agent: Codex, Autonomy: AutonomyUnknown, Invalid: []string{"x-codex-turn-metadata"}}},
		{"codex: a turn that is not an id", meta(`{"turn_id":"one","request_kind":"turn"}`),
			Call{Agent: Codex, RequestClass: ClassMain, Autonomy: AutonomyUnknown, Invalid: []string{"x-codex-turn-metadata"}}},
		{"codex: no root turn", meta(`{"turn_id":"` + id3 + `","request_kind":"something_new"}`),
			Call{Agent: Codex, TurnID: id3, Autonomy: AutonomyUnknown}},
		{"codex: metadata sent twice", hdr("User-Agent", codex, "Session-Id", id1, "Thread-Id", id1,
			"X-Codex-Turn-Metadata", `{"turn_id":"`+id3+`"}`, "X-Codex-Turn-Metadata", `{"turn_id":"`+id2+`"}`),
			Call{Agent: Codex, Autonomy: AutonomyUnknown, Invalid: []string{"x-codex-turn-metadata"}}},
		{"codex: its own parent", hdr("User-Agent", codex, "Session-Id", id1, "Thread-Id", id2, "X-Codex-Parent-Thread-Id", id2),
			Call{Agent: Codex, SubagentID: id2, RequestClass: ClassSubagent, Autonomy: AutonomyUnknown}},
		{"codex: a nested sub-agent compacting", hdr("User-Agent", codex, "Session-Id", id1, "Thread-Id", id2, "X-Codex-Parent-Thread-Id", id3,
			"X-Codex-Turn-Metadata", `{"request_kind":"compaction","compaction":{"trigger":"manual"}}`),
			Call{Agent: Codex, SubagentID: id2, ParentSubagentID: id3, RequestClass: ClassCompaction, Compaction: "manual", Autonomy: AutonomyUnknown}},
		{"opencode: malformed ids", hdr("User-Agent", oc, "X-Opencode-Session-Id", "ses_1", "X-Opencode-Parent-Session-Id", "ses_!!!!!!!!!"),
			Call{Agent: OpenCode, Autonomy: AutonomyUnknown, Invalid: []string{"x-opencode-session-id", "x-opencode-parent-session-id"}}},
		{"opencode: its own parent", hdr("User-Agent", oc, "X-Opencode-Session-Id", "ses_12345678", "X-Opencode-Parent-Session-Id", "ses_12345678"),
			Call{Agent: OpenCode, SessionID: "ses_12345678", Autonomy: AutonomyUnknown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Detect(tc.h).Call(tc.h)
			require.NotNil(t, got)
			if tc.want.Agent == Codex {
				tc.want.SessionID = id1 // every codex case sends it
			}
			assert.Equal(t, tc.want, *got)
		})
	}
}

func TestCall_UnverifiedVersion(t *testing.T) {
	h := hdr("User-Agent", "claude-cli/2.0.9 (external, cli)", "X-Claude-Code-Prompt-Id", id1)
	assert.Nil(t, Detect(h).Call(h))
	assert.Nil(t, CallFrom(context.Background()))
}

// Nothing of the Codex metadata but the turn, kind and trigger is kept.
func TestCall_CodexMetadataIsNotKept(t *testing.T) {
	h := hdr("User-Agent", "codex_exec/0.179.0", "Session-Id", id1, "Thread-Id", id1, "X-Codex-Turn-Metadata",
		`{"turn_id":"`+id3+`","installation_id":"secret-install","workspaces":{"/home/secret":{}},"request_kind":"turn"}`)
	b, err := json.Marshal(Detect(h).Call(h))
	require.NoError(t, err)
	assert.NotContains(t, string(b), "secret")
	assert.Contains(t, string(b), id3)
}
