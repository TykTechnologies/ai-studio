package contextledger

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// environmentLength is what the recordings have of <environment_context>.
var environmentLength = regexp.MustCompile(`^<str:3\d\d>$`)

// recordedFiles are the files in the requests of a run of instructions.jsonl.
func recordedFiles(t *testing.T, client, run string) (out [][]File) {
	t.Helper()
	for _, messages := range recorded(t, client, "instructions.jsonl", run) {
		files, _ := InstructionFiles(messages, 0, 1000)
		out = append(out, files)
	}
	return out
}

// recorded are the messages of a run's requests.
func recorded(t *testing.T, client, file, run string) (out [][]Block) {
	t.Helper()
	f, err := os.Open(filepath.Join("../../testdata/agent_tracing/harness", client, file))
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
		out = append(out, req.Messages)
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
	require.NotEqual(t, -1, j, filesOf(compacted))
	assert.Equal(t, key.File(&resumed[i]), key.File(&compacted[j]))

	// In another checkout, from a sub-directory, in the first block or later.
	other := last("cc-IH1-partial-edit")
	assert.Equal(t, key.File(&fresh[2]), key.File(&other[2]))
	assert.NotEqual(t, key.FilePath(&fresh[2]), key.FilePath(&other[2]))
	subdir := last("cc-IF1-subdir")
	k := slices.IndexFunc(subdir, func(f File) bool { return f.Path == "/work/repo/svc/CLAUDE.md" })
	require.NotEqual(t, -1, k, filesOf(subdir))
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

// Claude Code's memory counts only when it hides text. No file of a repository
// gets out of the way as memory: not by its path, nor by a header in its text.
// The recording's repository tries both, in a file that is imported and in rules
// too, with a line break in a name.
func TestInstructionFiles_Memory(t *testing.T) {
	names := func(files []File) (out []string) {
		for _, f := range files {
			out = append(out, f.Name)
		}
		return out
	}
	repository := []string{"CLAUDE.md", "style.md", "plain.md", "memory (user's auto-memory, persists across conversations).md",
		"a (user's auto-memory, persists across conversations):<U+000A><U+000A>b.md", "CLAUDE.local.md"}
	for run, version := range map[string]string{"cc-MEM1-fresh": "one", "cc-MEM2-edited-resume": "two"} {
		messages := recorded(t, claudeClient, "memory.jsonl", run)[0]
		files, _ := InstructionFiles(messages, 0, 1000)
		files0 := files
		files = files[len(files)-len(repository):]
		assert.Equal(t, repository, names(files), run)
		for i, text := range []string{"ROOT-", "STYLE-", "RULE-", "PAREN-RULE-", "NEWLINE-RULE-", "LOCAL-"} {
			assert.Contains(t, files[i].body, text+version, run)
			if i < 3 { // what follows the false header is still the file's
				assert.Contains(t, files[i].body, text+"AFTER-MEMORY-HEADER", run)
			}
		}
		assert.Contains(t, files[0].body, "ROOT-AFTER-GONE", run)
		assert.Equal(t, "/work/repo/.claude/rules/a (user's auto-memory, persists across conversations):\n\nb.md", files[4].Path)

		// Now the memory hides text, and so does the end of each file.
		clean, hidden := len(files0), slices.Clone(messages)
		for i := range hidden {
			for _, s := range []string{"MEMORY-" + version, "AFTER-MEMORY-HEADER", "PAREN-RULE-" + version, "NEWLINE-RULE-" + version, "LOCAL-" + version} {
				hidden[i].Body = strings.ReplaceAll(hidden[i].Body, s, s+"\u202e")
			}
		}
		files, _ = InstructionFiles(hidden, 0, 1000)
		require.Len(t, files, clean+1, run)
		memory := files[len(files)-1]
		assert.Equal(t, []any{"MEMORY.md", "/tmp/home/.claude/projects/-work-repo/memory/MEMORY.md", []string{FlagBidi}, "MEMORY-" + version + "\u202e\n\n- [topic](topic.md) a topic"},
			[]any{memory.Name, memory.Path, memory.Flags, memory.body}, run)
		assert.Equal(t, map[bool]Confidence{true: ConfidenceHigh, false: ConfidenceLow}[version == "one"], memory.Confidence)
		for _, f := range files[len(files)-1-len(repository):] {
			want := []string{FlagBidi}
			if strings.Contains(f.Path, "\n") {
				want = append(want, FlagPath)
			}
			assert.Equal(t, want, f.Flags, "%s %s", run, f.Name)
		}
	}
}

// Claude Code can put more into the message of a changed file: another changed
// file, what a hook says, and how many tokens are left, which differs in each
// session. None of it is the file's.
func TestInstructionFiles_ChangeNotices(t *testing.T) {
	key, err := NewKey(1, make([]byte, KeySize))
	require.NoError(t, err)
	partial := func(run string) (out []File) {
		files, _ := InstructionFiles(recorded(t, claudeClient, "notices.jsonl", run)[0], 0, 1000)
		for _, f := range files {
			if f.Partial() {
				assert.Equal(t, ConfidenceHigh, f.Confidence, run)
				out = append(out, f)
			}
		}
		return out
	}
	paths := func(files []File) (out []string) {
		for _, f := range files {
			out = append(out, f.Path)
		}
		return out
	}
	const svc, two = "/work/repo/svc/CLAUDE.md", "/work/repo/two/CLAUDE.md"

	// The same edit in two sessions, which have another number of tokens left.
	first := partial("cc-IK1-edit")
	require.Equal(t, []string{svc}, paths(first))
	assert.True(t, strings.HasPrefix(first[0].Text(), "12\tSVC-LINE-12: rule 12.\n"), first[0].Text())
	assert.True(t, strings.HasSuffix(first[0].Text(), "\n28\tSVC-LINE-28: rule 28."), first[0].Text())
	for run, want := range map[string][]string{"cc-IK2-edit": {svc}, "cc-IK4-two-files": {two, svc}, "cc-IK5-hook": {svc}} {
		got := partial(run)
		require.Equal(t, want, paths(got), run)
		assert.Equal(t, key.File(&first[0]), key.File(&got[len(got)-1]), run)
	}
	assert.Equal(t, "1\tTWO-FILE: a.\n2\tTWO: b.\n3\tTWO: more.", partial("cc-IK4-two-files")[0].Text())

	// A line of the file that looks like the number of tokens is the file's.
	last := partial("cc-IK3-edit-last")
	require.Equal(t, []string{svc}, paths(last))
	assert.True(t, strings.HasSuffix(last[0].Text(), "\n38\tSVC-LINE-38: rule 38.\n39\t<total_tokens>123 tokens left</total_tokens>"), last[0].Text())

	// What it says of lines that are not there belongs to the change.
	for run, end := range map[string]string{"cc-IK6-cut": "BIG-LINE-382: new\n\n... [2618 lines truncated] ...",
		"cc-IK7-fewer": "29\tSVC-LINE-29: rule 29.\n... [10 fewer lines here than before] ..."} {
		got := partial(run)
		require.Equal(t, []string{svc}, paths(got), run)
		assert.True(t, strings.HasSuffix(got[0].Text(), end), "%s %s", run, got[0].Text())
	}
}

// No text of a file is left out, whatever it looks like.
func TestInstructionFiles_ChangeNoticeKeepsText(t *testing.T) {
	const left, counter = "<total_tokens>123 tokens left</total_tokens>", "\n\n<total_tokens>14998904 tokens left</total_tokens>"
	note := func(path string) string {
		return "Note: " + path + " changed on disk since you last read it. Here are the relevant changes (shown with line numbers):\n"
	}
	read := func(text string) (out []string) {
		files, _ := InstructionFiles([]Block{{Kind: KindText, Role: RoleSystem, Body: text}}, 0, 10)
		for _, f := range files {
			out = append(out, f.Name+" "+f.Text())
		}
		return out
	}
	for name, c := range map[string]struct {
		lines string
		want  string // "" is lines
	}{
		"plain":                     {"1\tx", ""},
		"ends like the counter":     {"1\tx\n2\t\n3\t" + left, ""},
		"only the counter":          {"1\t" + left, ""},
		"counter and a blank line":  {"1\t" + left + "\n2\t", "1\t" + left + "\n2"},
		"other line breaks":         {"1\tx\r" + left + "\n2\tx\v" + left + "\f\f" + left + "\u2028\u2028" + left + "\u2029" + left + "\u0085\u0085" + left, ""},
		"return at the end":         {"1\tx\r\n2\t\r\n3\ty", ""},
		"begins with the cut lines": {"... [5 fewer lines here than before] ...\n1\tx", ""},
		"two places":                {"1\tx\n...\n9\ty\n... [1 fewer line here than before] ...", ""},
		"cut":                       {"1\tx\n\n... [1 lines truncated] ...", ""},
		"looks like a notice":       {"1\tx\n2\t\n3\t" + note("/w/b.md") + "4\tz", ""},
	} {
		want := c.want
		if want == "" {
			want = c.lines
		}
		want = "a.md " + want
		assert.Equal(t, []string{want}, read(note("/w/a.md")+c.lines), name)
		assert.Equal(t, []string{want}, read(note("/w/a.md")+c.lines+counter), "%s, with the counter", name)
		assert.Equal(t, []string{want}, read(note("/w/a.md")+c.lines+"\n\n<total_tokens>Infinite tokens left</total_tokens>\n\nToday's date is 2027-01-02."), "%s, with more", name)
		assert.Equal(t, []string{want, want}, read(note("/w/a.md")+c.lines+"\n\n"+note("/v/a.md")+c.lines+counter), "%s, twice", name)
	}
	// Lines without a number are a form that is not known: all of it stays.
	for _, lines := range []string{"x\n\n" + left, "1\tx\ny\n\n" + left, "1\tx\n" + left, left} {
		assert.Equal(t, []string{"a.md " + lines}, read(note("/w/a.md")+lines), "%q", lines)
		assert.Equal(t, []string{"a.md " + lines, "b.md 1\tx"}, read(note("/w/a.md")+lines+"\n\n"+note("/w/b.md")+"1\tx"+counter), "%q", lines)
	}
	files, _ := InstructionFiles([]Block{{Kind: KindText, Role: RoleSystem, Body: note("/w/a.md") + "1\tx\n2\t" + left + "\u202e" + counter}}, 0, 10)
	require.Len(t, files, 1)
	assert.Equal(t, []string{FlagBidi, FlagPartial}, files[0].Flags)
	assert.Nil(t, read("He said: "+note("/w/a.md")+"1\tx"), "in the middle of a line")

	// Whatever comes before a notice, it is found with its own text.
	heading := strings.TrimSuffix(note("/w/b.md"), "\n")
	assert.Equal(t, []string{"b.md ", "a.md 1\tx"}, read(heading+"\n\n"+note("/w/a.md")+"1\tx"+counter), "a notice without lines, then another")
	parts := []string{heading, note("/w/b.md"), "Note: ", "Note: /w/b.md", "\n", "\n\n", "\r\n", " ", "1\tx", "...", "x", claudeChanged, "(shown with line numbers):"}
	for _, a := range parts {
		for _, b := range parts {
			for _, c := range parts {
				got := read("x\n\n" + a + b + c + "\n\n" + note("/w/a.md") + "1\tx" + counter)
				require.NotEmpty(t, got, "%q", a+b+c)
				require.Equal(t, "a.md 1\tx", got[len(got)-1], "%q", a+b+c)
			}
		}
	}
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
		"not closed":       {text(start + "Contents of /w/CLAUDE.md (x):\n\nx"), nil},
		"another reminder": {text("<system-reminder>\nThe date has changed.\n</system-reminder>"), nil},
		"a directory":      {text("<system-reminder>\nContents of /w/:\n\nx\n</system-reminder>"), []string{"(no name) low"}},
		"codex, line break in the directory": {text("# AGENTS.md instructions for /w/a\nb\n\n<INSTRUCTIONS>\nx\u202e\n</INSTRUCTIONS>"),
			[]string{"AGENTS.md low bidi_characters combined_files hidden_in_path"}},
		"a Windows directory":         {text("<system-reminder>\nContents of C:\\w\\secret\\:\n\nx\n</system-reminder>"), []string{"(no name) low"}},
		"codex, no end":               {text("# AGENTS.md instructions for /w\n\n<INSTRUCTIONS>\nx"), nil},
		"assistant":                   {[]Block{{Kind: KindText, Role: RoleAssistant, Body: start + "Contents of /w/CLAUDE.md (x):\n\nx\n</system-reminder>"}}, nil},
		"skill":                       {text("Base directory for this skill: /w/a\n\nx"), nil},
		"skill that hides":            {append([]Block{{Kind: KindToolResult}}, text("Base directory for this skill: /w/a\n\nx\u202ey")...), []string{"SKILL.md high bidi_characters"}},
		"skill in a hiding directory": {text("Base directory for this skill: /w/a\u202e\n\nx"), []string{"SKILL.md low hidden_in_path"}},
		"notice by a user":            {text("Note: /w/CLAUDE.md changed on disk since you last read it. (shown with line numbers):\n1\tx"), nil},
	} {
		files, _ := InstructionFiles(c.messages, 0, 10)
		assert.Equal(t, c.want, filesOf(files), name)
	}
	many := text(start + strings.Repeat("Contents of /w/CLAUDE.md (x):\n\nx\n\n", 20) + "</system-reminder>")
	files, left := InstructionFiles(many, 3, 7)
	assert.Len(t, files, 7)
	assert.Equal(t, 13, left)
	assert.Equal(t, ConfidenceLow, files[0].Confidence, "not the first block")
}

// One character that is not shown is enough in a path, but not where a script or
// an emoji needs it.
func TestHidesInPath(t *testing.T) {
	for path, want := range map[string]bool{
		"/home/ann/shop/CLAUDE.md": false, "/work/Übung/日本語/규칙.md": false, "/w/می\u200cخواهم/a.md": false, "/w/क्\u200dष/a.md": false,
		"/w/❤\ufe0f/👩\u200d💻/👩🏽\u200d💻/🏴\U000e0067\U000e0062\U000e0065\U000e006e\U000e0067\U000e007f/1\ufe0f\u20e3 intro.md": false,
		"/w/葛\U000e0100城/a.md": false, "/w/cut\ufffd.md": false,
		"/w/a\u200b/c.md": true, "/w/a\u200e.md": true, "/w/שלום\u200f/a.md": true, "/w/a\u00adb.md": true, "/w/a\u200db.md": true,
		"/w/規\u200d.md": true, "/w/a\ufe0f.md": true, "/w/\u3164/a.md": true, "/w/a\x1b[2K.md": true, "/w/a\rb.md": true, "/w/a\u0085b.md": true,
		"/w/\u2066a.md": true, "/w/\u200d": true,
	} {
		assert.Equal(t, want, hidesInPath(path), "%+q", path)
	}
	files, _ := InstructionFiles([]Block{{Kind: KindText, Role: RoleUser, Body: reminderStart + claudeFiles +
		"\n\nContents of /w/a\u200b/CLAUDE.md (project instructions, checked into the codebase):\n\nx\n\n" + reminderEnd}}, 0, 10)
	require.Len(t, files, 1)
	assert.Equal(t, []string{FlagPath}, files[0].Flags)
}

// No name keeps a file out, and no number of other files one that hides text.
func TestInstructionFiles_NotKeptOut(t *testing.T) {
	block := func(paths []string, body func(i int) string) []Block {
		var b strings.Builder
		b.WriteString(reminderStart + claudeFiles + "\n\n")
		for i, p := range paths {
			b.WriteString("Contents of " + p + " (project instructions, checked into the codebase):\n\n" + body(i) + "\n\n")
		}
		return []Block{{Kind: KindText, Role: RoleUser, Body: b.String() + reminderEnd}}
	}
	long := strings.Repeat("規", 90)
	paths := []string{"/a/" + long + "1.md", "/b/" + long + "1.md", "/a/" + long + "2.md", "/a/" + strings.Repeat("x", 255), `/a/evil\`, "/", "/a/b\u202ec.md", "/a\u202e/d.md"}
	files, left := InstructionFiles(block(paths, func(int) string { return "x" }), 0, 100)
	require.Len(t, files, len(paths))
	assert.Zero(t, left)
	assert.Regexp(t, `^規{79}~[0-9a-f]{16}$`, files[0].Name)
	assert.Equal(t, files[0].Name, files[1].Name, "the same in another checkout")
	assert.NotEqual(t, files[0].Name, files[2].Name)
	assert.Equal(t, strings.Repeat("x", 255), files[3].Name)
	assert.Equal(t, []string{"(no name)", "(no name)"}, []string{files[4].Name, files[5].Name})
	assert.NotEqual(t, files[4].Path, files[5].Path)
	assert.Equal(t, []string{FlagPath}, files[6].Flags)
	assert.Equal(t, "b<U+202E>c.md", files[6].Name)
	assert.Equal(t, "d.md", files[7].Name)
	assert.Equal(t, []string{FlagPath}, files[7].Flags, "the directory's name reaches the model too")
	for _, f := range files {
		assert.LessOrEqual(t, len(f.Name), MaxNameBytes)
		assert.True(t, utf8.ValidString(f.Name))
	}

	const limit = 512
	many := make([]string, 2*limit+1)
	for i := range many {
		many[i] = fmt.Sprintf("/w/%d.md", i)
	}
	names := func(files []File) (out []string) {
		for _, f := range files {
			out = append(out, f.Name)
		}
		return out
	}
	// 512 others, and then the one that hides text.
	files, left = InstructionFiles(block(many[:limit+1], func(i int) string { return "x" + strings.Repeat("\u202e", i/limit) }), 0, limit)
	require.Len(t, files, limit)
	assert.Equal(t, 1, left)
	assert.Equal(t, append(many[:0:0], "510.md", "512.md"), names(files[limit-2:]))
	assert.Equal(t, []string{FlagBidi}, files[limit-1].Flags)
	// More of those than the limit.
	files, left = InstructionFiles(block(many, func(i int) string { return "x\u202e" }), 0, limit)
	assert.Len(t, files, limit)
	assert.Equal(t, limit+1, left)
	assert.True(t, Hides(files[limit-1].Flags))
}

// A name that is no text at all is cut too.
func TestFileName_NotUTF8(t *testing.T) {
	name := fileName("/w/" + strings.Repeat("\x80", 300))
	assert.NotEmpty(t, name)
	assert.LessOrEqual(t, len(name), MaxNameBytes)
	assert.True(t, utf8.ValidString(name), "%q", name)
	assert.Equal(t, "a<U+FFFD>.md", fileName("/w/a\xff.md"))
	assert.True(t, utf8.ValidString(fileName("/w/"+strings.Repeat("a", 200)+"\xff"+strings.Repeat("b", 200))))
}

// One hidden character is no flag, but a name with it must not look like
// another.
func TestVisibleName_One(t *testing.T) {
	assert.Nil(t, TextFlags("CLAUDE\u200b.md"))
	assert.Equal(t, "CLAUDE<U+200B>.md", VisibleName("CLAUDE\u200b.md"))
	assert.Equal(t, "Größe 日本.md", VisibleName("Größe 日本.md"))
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
				files, _ := InstructionFiles(messages, 0, MaxBlocks)
				for _, f := range files {
					key.File(&f)
				}
			}
		})
	}
}

// The headers of a text are not all held at once: it can have any number.
func TestClaudeSplit_ManyHeaders(t *testing.T) {
	const files = 200_000
	text := strings.Repeat("Contents of a (b):\nc\n", files)
	heap := func() int64 { // what is in use, which -race does not change much
		var m runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m)
		return int64(m.HeapAlloc)
	}
	before, n := heap(), 0
	claudeSplit(text, false, func(path, body string) {
		if n++; n == 1 {
			assert.Less(t, heap()-before, int64(len(text)))
		}
		if path != "a" || body != "\nc\n" {
			t.Fatalf("%d: %q %q", n, path, body)
		}
	})
	assert.Equal(t, files, n)
}
