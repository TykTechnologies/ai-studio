package declared

import (
	"strings"
	"testing"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentident"
)

// The newer recordings are labelled with their harness; OpenCode v2 puts its
// release channel before the version ("opencode/latest/2.6.6/cli"). Goose
// has no tracing extractor.
func TestRecordedHarnessVersions(t *testing.T) {
	x := defaultExtractor()
	for file, want := range map[string]HarnessInfo{
		"claude-code-2.1.355/anthropic-messages.jsonl": {Name: HarnessClaudeCode, Version: "2.1.355"},
		"codex-cli-0.179.0/openai-responses.jsonl":     {Name: HarnessCodexCLI, Version: "0.179.0"},
		"opencode-1.19.6/anthropic-messages.jsonl":     {Name: HarnessOpenCode, Version: "1.19.6"},
		"opencode-2.6.6/anthropic-messages.jsonl":      {Name: HarnessOpenCode, Version: "2.6.6"},
		"goose-1.64.0/anthropic-messages.jsonl":        {},
	} {
		for _, rec := range loadRecorded(t, file) {
			r := x.Extract(rec.header(), "", nil)
			if r.Harness.Name != want.Name || r.Harness.Version != want.Version {
				t.Fatalf("%s %s: %+v, invalid %v", file, rec.Run, r.Harness, r.Invalid)
			}
			for _, inv := range r.Invalid {
				t.Errorf("%s %s: %s", file, rec.Run, inv)
			}
		}
	}
}

// Tracing and the identity read the same session ids by the same rules. They
// differ on purpose only for an OpenCode v2 sub-agent, which tracing groups
// under its root session.
func TestSessionMatchesIdentity(t *testing.T) {
	x := defaultExtractor()
	differ := 0
	for _, file := range []string{
		"claude-code-2.1.355/anthropic-messages.jsonl", "codex-cli-0.179.0/openai-responses.jsonl",
		"opencode-1.18.23/openai-responses.jsonl", "opencode-1.19.6/anthropic-messages.jsonl", "opencode-2.6.6/anthropic-messages.jsonl",
	} {
		for _, rec := range loadRecorded(t, file) {
			h := rec.header()
			own := agentident.Detect(h).SessionID(h)
			trace := x.Extract(h, "", nil).Declared.SessionID
			if own == trace {
				continue
			}
			differ++
			if parent := h.Get("X-Opencode-Parent-Session-Id"); !strings.HasPrefix(file, "opencode-2") || trace != parent {
				t.Errorf("%s %s: identity %q, tracing %q", file, rec.Run, own, trace)
			}
		}
	}
	if differ == 0 {
		t.Error("no OpenCode v2 sub-agent in the recordings")
	}

	for n, ok := range map[int]bool{60: true, 61: false, 64: false} {
		// Not X-Session-Id, which the OpenRouter family reads too.
		h := hdr("User-Agent", "opencode/1.19.6", "X-Session-Affinity", "ses_"+strings.Repeat("a", n))
		own, trace := agentident.Detect(h).SessionID(h), x.Extract(h, "", nil).Declared.SessionID
		if own != trace || (own != "") != ok {
			t.Errorf("%d bytes: identity %q, tracing %q", n+4, own, trace)
		}
	}
}

// An OpenCode v2 sub-agent's call is grouped under the root session its other
// headers name, also when only X-Session-Affinity carries it.
func TestExtract_OpenCodeSubagentGroup(t *testing.T) {
	h := hdr("User-Agent", "opencode/2.6.6", "X-Opencode-Session-Id", "ses_child12345678", "X-Session-Affinity", "ses_root123456789")
	if got := defaultExtractor().Extract(h, "", nil).Declared.SessionID; got != "ses_root123456789" {
		t.Errorf("grouped under %q", got)
	}
}

// Claude Code's prompt id is the turn, and its request class comes along, for
// each kind of call of a whole session. Tracing and the identity agree.
func TestRecordedClaudeCodeTurns(t *testing.T) {
	x := defaultExtractor()
	classes := map[string]int{}
	for i, rec := range loadRecorded(t, "claude-code-2.1.358/sessions.jsonl") {
		h := rec.header()
		r := x.Extract(h, "", nil)
		if len(r.Invalid) != 0 {
			t.Errorf("call %d: invalid %v", i+1, r.Invalid)
		}
		d, class := r.Declared, h.Get("X-Claude-Code-Request-Class")
		if d.TurnID != h.Get("X-Claude-Code-Prompt-Id") || d.RequestClass != class || d.SubAgentID != h.Get("X-Claude-Code-Agent-Id") {
			t.Errorf("call %d: turn %q, class %q, sub-agent %q", i+1, d.TurnID, d.RequestClass, d.SubAgentID)
		}
		if own := class == agentident.ClassMain || class == agentident.ClassSubagent; own != (d.TurnID != "") {
			t.Errorf("call %d: %s with turn %q", i+1, class, d.TurnID)
		}
		if c := agentident.Detect(h).Call(h); c.TurnID != d.TurnID || c.RequestClass != d.RequestClass || c.SubagentID != d.SubAgentID {
			t.Errorf("call %d: identity %+v, tracing %+v", i+1, c, d)
		}
		classes[class]++
	}
	if classes[agentident.ClassMain] != 11 || classes[agentident.ClassSubagent] != 2 || classes[agentident.ClassCompaction] != 3 || classes[agentident.ClassAuxiliary] != 1 {
		t.Errorf("recorded classes: %v", classes)
	}
}

// Without the hint headers there is no turn, and a class only for a sub-agent.
// A prompt id that cannot be used does not cost the call its other facts.
func TestExtract_ClaudeCodeWithoutTurn(t *testing.T) {
	const session = "c8f8137c-8377-4e3d-81ad-c20c1b346bb2"
	for name, tc := range map[string]struct {
		header, value string
		class         string
		invalid       int
	}{
		"no hint headers":     {"X-Unrelated", "1", "", 0},
		"sub-agent":           {"X-Claude-Code-Agent-Id", "a1", agentident.ClassSubagent, 0},
		"compaction":          {"X-Claude-Code-Compaction", "manual", agentident.ClassCompaction, 0},
		"malformed prompt id": {"X-Claude-Code-Prompt-Id", "not-a-uuid", "", 1},
	} {
		h := hdr("User-Agent", "claude-cli/2.1.358 (external, cli)", "X-Claude-Code-Session-Id", session, tc.header, tc.value)
		r := defaultExtractor().Extract(h, "", nil)
		if d := r.Declared; d.TurnID != "" || d.RequestClass != tc.class || d.SessionID != session || d.Harness != HarnessClaudeCode || len(r.Invalid) != tc.invalid {
			t.Errorf("%s: %+v, invalid %v", name, d, r.Invalid)
		}
	}
}
