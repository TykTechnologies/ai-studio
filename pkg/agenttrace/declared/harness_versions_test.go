package declared

import "testing"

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
