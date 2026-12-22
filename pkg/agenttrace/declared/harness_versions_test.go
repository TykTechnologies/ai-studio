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
