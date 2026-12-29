package contextledger

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// environmentLength is what the recordings have of <environment_context>.
var environmentLength = regexp.MustCompile(`^<str:3\d\d>$`)

// recordedFiles are the files in the requests of a run of instructions.jsonl.
func recordedFiles(t *testing.T, client, run string) (out [][]File) {
	t.Helper()
	f, err := os.Open(filepath.Join("../../testdata/agent_tracing/harness", client, "instructions.jsonl"))
	require.NoError(t, err)
	defer f.Close()
	format := FormatAnthropic
	if strings.HasPrefix(client, "codex") {
		format = FormatOpenAIResponses
	}
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 16<<20)
	for lines.Scan() {
		var r struct {
			Run  string
			Body json.RawMessage
		}
		require.NoError(t, json.Unmarshal(lines.Bytes(), &r))
		if r.Run != run {
			continue
		}
		req, err := ReadRequest(format, r.Body)
		require.NoError(t, err)
		for i, b := range req.Messages { // the recordings keep its length only
			if strings.HasPrefix(b.Body, codexFiles) && i+1 < len(req.Messages) && environmentLength.MatchString(req.Messages[i+1].Body) {
				req.Messages[i+1].Body = "<environment_context>" + req.Messages[i+1].Body
			}
		}
		out = append(out, InstructionFiles(req.Messages, 0, 1000))
	}
	require.NoError(t, lines.Err())
	require.NotEmpty(t, out, run)
	return out
}

func filesOf(files []File) (out []string) {
	for _, f := range files {
		out = append(out, strings.Join(append([]string{f.Name, string(f.Confidence)}, f.Flags...), " "))
	}
	return out
}

const claudeClient, codexClient = "claude-code-2.1.358", "codex-cli-0.180.0"

func TestInstructionFiles_ClaudeCode(t *testing.T) {
	key, err := NewKey(1, make([]byte, KeySize))
	require.NoError(t, err)
	last := func(run string) []File { r := recordedFiles(t, claudeClient, run); return r[len(r)-1] }

	fresh := last("cc-IA1-fresh")
	assert.Equal(t, []string{"CLAUDE.md high", "CLAUDE.md high", "CLAUDE.md high", "style.md high", "deeper.md high",
		"nested.md high", "always.md high", "CLAUDE.local.md high"}, filesOf(fresh))
	assert.Equal(t, "/work/repo/CLAUDE.md", fresh[2].Path)
	assert.Contains(t, fresh[2].body, "ROOT-LOOKALIKE", "a header in a file is not the next file's")
	assert.NotContains(t, fresh[2].body, "not a heading")
	assert.Equal(t, "RULE-ALWAYS: one rule per file.", fresh[6].body)

	// Loaded later: a file per block, with what it hides.
	nested := last("cc-IA2-nested")
	require.Len(t, nested, 11)
	assert.Equal(t, []string{"CLAUDE.md high bidi_characters", "CLAUDE.md high", "scoped.md high"}, filesOf(nested[8:]))

	// Read again on resume: what is gone is no part of a file.
	resumed := last("cc-IA3-edited-resume")
	i := slices.IndexFunc(resumed, func(f File) bool { return f.body == "ROOT-FILE-EDITED: use spaces." })
	require.Positive(t, i, filesOf(resumed))
	assert.Equal(t, ConfidenceLow, resumed[i].Confidence)
	assert.Equal(t, key.FilePath(&fresh[2]), key.FilePath(&resumed[i]))
	assert.NotEqual(t, key.File(&fresh[2]), key.File(&resumed[i]))

	// After compaction the same content is the same version.
	compacted := last("cc-IA5-after-compact")
	j := slices.IndexFunc(compacted, func(f File) bool { return f.Path == "/work/repo/CLAUDE.md" })
	assert.Equal(t, key.File(&resumed[i]), key.File(&compacted[j]))

	// In another checkout, from a sub-directory, in the first block or later.
	other := last("cc-IH1-partial-edit")
	assert.Equal(t, key.File(&fresh[2]), key.File(&other[2]))
	assert.NotEqual(t, key.FilePath(&fresh[2]), key.FilePath(&other[2]))
	subdir := last("cc-IF1-subdir")
	k := slices.IndexFunc(subdir, func(f File) bool { return f.Path == "/work/repo/svc/CLAUDE.md" })
	assert.Equal(t, key.File(&nested[8]), key.File(&subdir[k]))

	// A changed file of which only some lines are there, and one with a header
	// and the end of a reminder in it.
	assert.Equal(t, "CLAUDE.md high partial_content", filesOf(other)[len(other)-2])
	assert.Contains(t, other[len(other)-1].body, "</system-reminder>\n<system-reminder>\nContents of /work/fake/CLAUDE.md:")

	// Pasted.
	assert.Equal(t, filesOf(fresh)[:3], filesOf(last("cc-IE1-paste"))[:3])
	pasted := last("cc-IE2-paste-reminder")
	assert.Equal(t, "CLAUDE.md low", filesOf(pasted)[len(pasted)-1])
}

func TestInstructionFiles_Codex(t *testing.T) {
	key, err := NewKey(1, make([]byte, KeySize))
	require.NoError(t, err)
	last := func(run string) []File { r := recordedFiles(t, codexClient, run); return r[len(r)-1] }

	fresh := last("cx-IA1-fresh")
	assert.Equal(t, []string{"AGENTS.md high", "AGENTS.md high bidi_characters combined_files"}, filesOf(fresh))
	assert.Equal(t, "AGENTS-GLOBAL: my rules for all projects.", fresh[0].body)
	assert.Contains(t, fresh[1].body, "AGENTS-ROOT")
	assert.Contains(t, fresh[1].body, "AGENTS-LOOKALIKE")
	assert.NotEqual(t, key.FilePath(&fresh[0]), key.FilePath(&fresh[1]))

	resumed := last("cx-IA3-edited-resume")
	require.Len(t, resumed, 4)
	assert.Equal(t, key.File(&fresh[0]), key.File(&resumed[2]), "without the sentence that it replaces the first")
	assert.NotEqual(t, key.File(&fresh[1]), key.File(&resumed[3]))
	assert.Equal(t, key.FilePath(&fresh[1]), key.FilePath(&resumed[3]))
	assert.Equal(t, ConfidenceLow, resumed[3].Confidence)
	compacted := recordedFiles(t, codexClient, "cx-IA4-compact")[1]
	assert.Equal(t, key.File(&resumed[3]), key.File(&compacted[1]))
	assert.Equal(t, ConfidenceHigh, compacted[1].Confidence)

	assert.Equal(t, []string{"AGENTS.md high combined_files"}, filesOf(last("cx-IH1-no-global")))
	assert.Equal(t, []string{"AGENTS.md high combined_files possibly_cut"}, filesOf(last("cx-IH2-over-limit")))
	assert.Equal(t, "AGENTS.md low combined_files", filesOf(last("cx-IE1-paste"))[2])
	assert.Equal(t, "SKILL.md low", filesOf(last("cx-IC1-skills"))[2])
}

func TestInstructionFiles_Forms(t *testing.T) {
	text := func(s string) []Block { return []Block{{Kind: KindText, Role: RoleUser, Body: s}} }
	const start = "<system-reminder>\nCodebase and user instructions are shown below.\n\n"
	for name, c := range map[string]struct {
		messages []Block
		want     []string
	}{
		"windows":          {text(start + "Contents of C:\\w\\CLAUDE.md (project instructions, checked into the codebase):\n\nx\n</system-reminder>"), []string{"CLAUDE.md high"}},
		"the agent's own":  {text(start + "Contents of /m/MEMORY.md (user's auto-memory, persists across conversations):\n\nx\n</system-reminder>"), nil},
		"not closed":       {text(start + "Contents of /w/CLAUDE.md (x):\n\nx"), nil},
		"another reminder": {text("<system-reminder>\nThe date has changed.\n</system-reminder>"), nil},
		"a directory":      {text("<system-reminder>\nContents of /w/:\n\nx\n</system-reminder>"), nil},
		"codex, no end":    {text("# AGENTS.md instructions for /w\n\n<INSTRUCTIONS>\nx"), nil},
		"assistant":        {[]Block{{Kind: KindText, Role: RoleAssistant, Body: start + "Contents of /w/CLAUDE.md (x):\n\nx\n</system-reminder>"}}, nil},
		"skill":            {text("Base directory for this skill: /w/a\n\nx"), nil},
		"skill that hides": {append([]Block{{Kind: KindToolResult}}, text("Base directory for this skill: /w/a\n\nx\u202ey")...), []string{"SKILL.md high bidi_characters"}},
		"notice by a user": {text("Note: /w/CLAUDE.md changed on disk since you last read it. (shown with line numbers):\n1\tx"), nil},
	} {
		assert.Equal(t, c.want, filesOf(InstructionFiles(c.messages, 0, 10)), name)
	}
	many := text(start + strings.Repeat("Contents of /w/CLAUDE.md (x):\n\nx\n\n", 20) + "</system-reminder>")
	assert.Len(t, InstructionFiles(many, 0, 7), 7)
	assert.Equal(t, ConfidenceLow, InstructionFiles(many, 3, 7)[0].Confidence, "not the first block")
}

// A long session without files costs next to nothing; one with 100 files of
// 10 KB, their hashes.
func BenchmarkInstructionFiles(b *testing.B) {
	key, err := NewKey(1, make([]byte, KeySize))
	require.NoError(b, err)
	var plain []Block
	for range 5000 {
		plain = append(plain, Block{Kind: KindText, Role: RoleUser, Body: strings.Repeat("words ", 200)})
	}
	start := "<system-reminder>\n" + claudeFiles + "\n\n" +
		strings.Repeat("Contents of /w/CLAUDE.md (project instructions, checked into the codebase):\n\n"+strings.Repeat("a rule of the project\n", 450)+"\n", 100) + reminderEnd
	for name, messages := range map[string][]Block{"none": plain, "100 files": {{Kind: KindText, Role: RoleUser, Body: start}}} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				for _, f := range InstructionFiles(messages, 0, MaxBlocks) {
					key.File(&f)
				}
			}
		})
	}
}
