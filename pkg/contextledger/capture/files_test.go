package capture

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/contextledger"
)

func instructions(files ...string) string {
	var b strings.Builder
	b.WriteString("<system-reminder>\nCodebase and user instructions are shown below.\n\n")
	for i := 0; i < len(files); i += 2 {
		fmt.Fprintf(&b, "Contents of %s (project instructions, checked into the codebase):\n\n%s\n\n", files[i], files[i+1])
	}
	return b.String() + "</system-reminder>"
}

func TestRecord_InstructionFiles(t *testing.T) {
	e := newEdge(t, Options{})
	caller := models.IntegrityCaller{TraceSession: "root", EndUser: "jane"}
	send := func(thread string, texts ...string) *Entry {
		c := callOf(body(t, say(system, texts...)))
		c.Row.ThreadID, c.AgentType, c.SpanID = thread, "claude_code", []byte("spanspan")
		c.Caller = func() models.IntegrityCaller { return caller }
		return e.record(c)
	}
	seen := func(e *Entry) (out []string) {
		for _, f := range e.Files {
			out = append(out, strings.Join(append([]string{f.Name, f.Confidence}, f.Flags...), " "))
		}
		return out
	}
	start := instructions("/w/CLAUDE.md", "one")
	off := send("off", start)
	assert.Nil(t, off.Files)
	assert.Empty(t, off.AgentType)

	e.r.SetInstructionFiles(true)
	assert.Equal(t, []string{"CLAUDE.md high"}, seen(send("off", start)), "a thread from before")
	assert.Empty(t, send("off", start).Files)
	first := send("", start)
	assert.Equal(t, []string{"CLAUDE.md high"}, seen(first))
	assert.Equal(t, []any{"claude_code", []byte("spanspan"), int16(contextledger.FilesVersion)}, []any{first.AgentType, first.SpanID, first.Files[0].HashVersion})
	assert.Nil(t, first.Tools)
	assert.Equal(t, caller, first.IntegrityCaller)
	again := send("", start, "go on")
	assert.Empty(t, again.Files, "the hub has them")
	assert.Empty(t, again.AgentType)
	assert.Empty(t, again.IntegrityCaller)

	// A pasted text is less sure, and does not make the file a changed one.
	paste := instructions("/w/CLAUDE.md", "pasted")
	assert.Equal(t, []string{"CLAUDE.md low changed_in_session"}, seen(send("", start, "go on", paste)))
	// The history starts again, with the file and a second one.
	assert.Equal(t, []string{"CLAUDE.md high", "b.md high"}, seen(send("", instructions("/w/CLAUDE.md", "one", "/w/b.md", "b"))))
	changed := send("", instructions("/w/CLAUDE.md", "two", "/w/b.md", "b"))
	assert.Equal(t, []string{"CLAUDE.md high changed_in_session", "b.md high"}, seen(changed))
	assert.Equal(t, first.Files[0].PathHash, changed.Files[0].PathHash)
	assert.NotEqual(t, first.Files[0].Hash, changed.Files[0].Hash)
	assert.Equal(t, []string{"CLAUDE.md high", "c.md high"}, seen(send("", instructions("/w/CLAUDE.md", "one", "/w/c.md", "c"))), "a version it had")
	// A pasted version is a change once it is the file.
	assert.Equal(t, []string{"CLAUDE.md high changed_in_session"}, seen(send("", paste)))

	// An agent of the session has files of its own.
	assert.Equal(t, []string{"CLAUDE.md high", "other.md high"}, seen(send("sub", instructions("/w/CLAUDE.md", "for agents", "/w/other.md", "x"))))
	// So has another checkout, with the same content.
	other := send("other", instructions("/elsewhere/CLAUDE.md", "one"))
	assert.Equal(t, first.Files[0].Hash, other.Files[0].Hash)
	assert.NotEqual(t, first.Files[0].PathHash, other.Files[0].PathHash)
}

// The lines around a change count only for a file the thread had.
func TestRecord_ChangeNotice(t *testing.T) {
	e := newEdge(t, Options{})
	e.r.SetInstructionFiles(true)
	send := func(paths ...string) (out []string) {
		r := say(system, instructions("/w/CLAUDE.md", "one"))
		for _, p := range paths {
			r.Messages = append(r.Messages, map[string]any{"role": "system",
				"content": "Note: " + p + " changed on disk since you last read it. Here are the relevant changes (shown with line numbers):\n1\ttwo"})
		}
		for _, f := range e.record(callOf(body(t, r))).Files {
			out = append(out, strings.Join(append([]string{f.Name}, f.Flags...), " "))
		}
		return out
	}
	assert.Equal(t, []string{"CLAUDE.md"}, send("/w/main.go"))
	assert.Equal(t, []string{"CLAUDE.md partial_content changed_in_session"}, send("/w/main.go", "/w/CLAUDE.md"))
}

// What is remembered of files has a limit, and counts to the state's.
func TestRecord_ManyFiles(t *testing.T) {
	e := newEdge(t, Options{Workers: 1})
	e.r.SetInstructionFiles(true)
	files := func(v string) (out []string) {
		for i := range contextledger.MaxFiles + 100 {
			out = append(out, fmt.Sprintf("/w/%d.md", i), v)
		}
		return out
	}
	assert.Len(t, e.say(instructions(files("one")...)).Files, contextledger.MaxFiles)
	require.Len(t, e.say(instructions(files("two")...)).Files, contextledger.MaxFiles)
	require.NoError(t, e.r.Close(t.Context()))
	s := e.r.shards[0].state
	th := threadOf(callOf(nil))
	assert.Len(t, s.files(th), contextledger.MaxFiles)
	assert.Equal(t, s.threads[th].Value.(*remembered).size(), s.bytes)
	assert.Greater(t, s.bytes, int64(contextledger.MaxFiles*33))
	s.max = 1000
	s.setFiles(th, s.files(th))
	assert.Zero(t, s.bytes)
	s.setFiles(th, nil)
	assert.Empty(t, s.threads)
}

// A thread with more versions than are remembered has neither a change in every
// call nor one that is none.
func TestRecord_FilesBeyondTheLimit(t *testing.T) {
	newThread := func(t *testing.T) (send func(files ...string) []string) {
		e := newEdge(t, Options{})
		e.r.SetInstructionFiles(true)
		return func(files ...string) (changed []string) {
			for _, f := range e.say(instructions(files...)).Files {
				if slices.Contains(f.Flags, contextledger.FlagChanged) {
					changed = append(changed, f.Name)
				}
			}
			return changed
		}
	}
	many := func(n int, prefix, v string) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("/w/%s%d.md", prefix, i), v)
		}
		return out
	}
	t.Run("a known file changes", func(t *testing.T) {
		send := newThread(t)
		all := many(contextledger.MaxFiles, "", "one")
		assert.Empty(t, send(all...))
		all[1] = "two"
		assert.Equal(t, []string{"0.md"}, send(all...))
		assert.Empty(t, send(slices.Concat(all[:200], []string{"/w/x.md", "x"})...), "a new file, and no change again")
		assert.Empty(t, send(all[:20]...))
		all[1] = "one"
		assert.Equal(t, []string{"0.md"}, send(all[:20]...), "back again")
		assert.Empty(t, send(all[:10]...))
	})
	t.Run("new files", func(t *testing.T) {
		send := newThread(t)
		assert.Empty(t, send("/w/CLAUDE.md", "one", "/w/old.md", "one"))
		assert.Equal(t, []string{"old.md"}, send("/w/CLAUDE.md", "one", "/w/old.md", "two"))
		for i := range 4 {
			assert.Empty(t, send(append(many(200, fmt.Sprint("d", i, "-"), "one"), "/w/CLAUDE.md", "one")...))
		}
		assert.Empty(t, send("/w/old.md", "one", "/w/CLAUDE.md", "one"), "forgotten")
		assert.Equal(t, []string{"CLAUDE.md"}, send("/w/CLAUDE.md", "two"), "seen all the time")
	})
}

// What may be pasted never takes the place of a file.
func TestRemember_Pasted(t *testing.T) {
	file := func(path, content int, sure bool) knownFile {
		return knownFile{contextledger.Hash{byte(path), byte(path >> 8)}, contextledger.Hash{byte(content)}, sure}
	}
	var known []knownFile
	for i := range contextledger.MaxFiles {
		known = append(known, file(i, 1, true))
	}
	for _, path := range []int{3, 1000} { // of a known file, and another
		got, ok := remember(slices.Clone(known), file(path, 2, false))
		assert.False(t, ok)
		assert.Equal(t, known, got)
	}
	known[7] = file(700, 1, false)
	got, ok := remember(slices.Clone(known), file(3, 2, false))
	assert.True(t, ok)
	assert.Equal(t, append(slices.Delete(slices.Clone(known), 7, 8), file(3, 2, false)), got)
	got, ok = remember(slices.Clone(known), file(1000, 1, true))
	assert.True(t, ok)
	assert.NotContains(t, got, known[7])
	assert.Contains(t, got, known[0])
}

// The path that makes room is the one not seen for longest, not that of the
// oldest version.
func TestRemember_Oldest(t *testing.T) {
	file := func(path, content int) knownFile {
		return knownFile{contextledger.Hash{byte(path), byte(path >> 8)}, contextledger.Hash{byte(content)}, true}
	}
	known := []knownFile{file(0, 1)}
	for i := range contextledger.MaxFiles - 2 {
		known = append(known, file(i+1, 1))
	}
	known = append(known, file(0, 2))
	got, ok := remember(slices.Clone(known), file(1000, 1))
	assert.True(t, ok)
	assert.Equal(t, append(slices.Delete(slices.Clone(known), 1, 2), file(1000, 1)), got)
}

// A notice of some changed lines is no version of the file: it takes no place
// among those remembered, below the limit and at it.
func TestFileSightings_ChangeNotice(t *testing.T) {
	key := testKey(t, 1)
	block := func(ordinal int, role contextledger.Role, body string) Block {
		return Block{LedgerBlock: models.LedgerBlock{Part: contextledger.PartInput, Ordinal: ordinal},
			Content: contextledger.Block{Kind: contextledger.KindText, Role: role, Body: body}}
	}
	notice := block(1, contextledger.RoleSystem, "Note: /w/0.md changed on disk since you last read it. Here are the relevant changes (shown with line numbers):\n1\ttwo")
	for _, n := range []int{10, contextledger.MaxFiles} {
		var files []string
		for i := range n {
			files = append(files, fmt.Sprintf("/w/%d.md", i), "one")
		}
		_, known := fileSightings(key, []Block{block(0, contextledger.RoleUser, instructions(files...))}, nil)
		require.Len(t, known, n)
		got, after := fileSightings(key, []Block{notice}, known)
		require.Len(t, got, 1)
		assert.Equal(t, []string{contextledger.FlagPartial, contextledger.FlagChanged}, got[0].Flags)
		assert.Equal(t, known, after)
	}
}

// changesOf records the requests of these runs of a recording, one after the
// other in one thread, and returns the files that changed at each run.
func changesOf(t *testing.T, client string, runs ...string) (out map[string][]string) {
	t.Helper()
	e := newEdge(t, Options{})
	e.r.SetInstructionFiles(true)
	raw, err := os.ReadFile("../../../testdata/agent_tracing/harness/" + client + "/instructions.jsonl")
	require.NoError(t, err)
	out = map[string][]string{}
	for _, run := range runs {
		n := 0
		for line := range bytes.Lines(raw) {
			var r struct {
				Run  string
				Body json.RawMessage
			}
			require.NoError(t, json.Unmarshal(line, &r))
			if r.Run != run {
				continue
			}
			n++
			c := callOf(r.Body)
			if strings.HasPrefix(client, "codex") {
				c.Row.WireFormat = contextledger.FormatOpenAIResponses
				// The recording has only the length of the block after the files.
				c.Request = regexp.MustCompile(`"<str:3\d\d>"`).ReplaceAll(c.Request, []byte(`"<environment_context>"`))
			}
			for _, f := range e.record(c).Files {
				if slices.Contains(f.Flags, contextledger.FlagChanged) {
					out[run] = append(out[run], f.Name+" "+f.Confidence)
				}
			}
		}
		require.NotZero(t, n, run)
	}
	return out
}

// What the clients send when an instruction file changes in a session. An
// automatic compaction is not recorded.
func TestRecord_RecordedChanges(t *testing.T) {
	const claude, codex = "claude-code-2.1.358", "codex-cli-0.180.0"
	for name, c := range map[string]struct {
		client string
		runs   []string
		want   map[string][]string
	}{
		"Claude Code, resumed, then compacted": {claude, []string{"cc-IA1-fresh", "cc-IA2-nested", "cc-IA3-edited-resume", "cc-IA4-compact", "cc-IA5-after-compact"},
			map[string][]string{
				"cc-IA3-edited-resume": {"CLAUDE.md low", "CLAUDE.md high"}, // the root's, and one that is loaded later
			}},
		"Claude Code, compacted after an edit": {claude, []string{"cc-IA1-fresh", "cc-IA2-nested", "cc-IA5-after-compact"},
			map[string][]string{"cc-IA5-after-compact": {"CLAUDE.md low", "CLAUDE.md high"}}},
		"Claude Code, resumed after the gateway forgot the session": {claude, []string{"cc-IA3-edited-resume"},
			map[string][]string{"cc-IA3-edited-resume": {"CLAUDE.md low", "CLAUDE.md high"}}},
		"Claude Code, compacted after the gateway forgot the session": {claude, []string{"cc-IA5-after-compact"}, map[string][]string{}},
		"Claude Code, a pasted block":                                 {claude, []string{"cc-IE2-paste-reminder"}, map[string][]string{"cc-IE2-paste-reminder": {"CLAUDE.md low"}}},
		"Claude Code, a paste without the reminder":                   {claude, []string{"cc-IE1-paste"}, map[string][]string{}},
		"Codex, resumed, then compacted": {codex, []string{"cx-IA1-fresh", "cx-IA2-nested", "cx-IA3-edited-resume", "cx-IA4-compact"},
			map[string][]string{"cx-IA3-edited-resume": {"AGENTS.md low"}, "cx-IA4-compact": {"AGENTS.md high"}}},
		"Codex, resumed after the gateway forgot the session": {codex, []string{"cx-IA3-edited-resume"},
			map[string][]string{"cx-IA3-edited-resume": {"AGENTS.md low"}}},
		"Codex, a paste of another directory": {codex, []string{"cx-IE1-paste"}, map[string][]string{}},
	} {
		t.Run(name, func(t *testing.T) { assert.Equal(t, c.want, changesOf(t, c.client, c.runs...)) })
	}
}

// A text that may be pasted is a change only of what was the file for sure, not
// of another such text.
func TestRecord_UnsureChange(t *testing.T) {
	e := newEdge(t, Options{})
	e.r.SetInstructionFiles(true)
	changed := func(texts ...string) (out []string) {
		for _, f := range e.say(texts...).Files {
			if slices.Contains(f.Flags, contextledger.FlagChanged) {
				out = append(out, f.Name+" "+f.Confidence)
			}
		}
		return out
	}
	file := func(v string) string { return instructions("/w/CLAUDE.md", v) }
	assert.Empty(t, changed("hi", file("one")))
	assert.Empty(t, changed("hi", file("one"), file("two")))
	assert.Empty(t, changed(file("three")), "the first that is sure")
	assert.Equal(t, []string{"CLAUDE.md low"}, changed(file("three"), "go on", file("four")))
	assert.Empty(t, changed(file("three"), "go on", file("four"), file("two")), "the thread had it")
	assert.Equal(t, []string{"CLAUDE.md low"}, changed("summary", file("five")))
	assert.Empty(t, changed("summary", file("five"), "go on"))
}

// A text that may be pasted finds no room among as many files as are remembered. It
// is a change of the file all the same, in every call.
func TestFileSightings_PastedAtTheLimit(t *testing.T) {
	key := testKey(t, 1)
	block := func(ordinal int, body string) []Block {
		return []Block{{LedgerBlock: models.LedgerBlock{Part: contextledger.PartInput, Ordinal: ordinal},
			Content: contextledger.Block{Kind: contextledger.KindText, Role: contextledger.RoleUser, Body: body}}}
	}
	var files []string
	for i := range contextledger.MaxFiles {
		files = append(files, fmt.Sprintf("/w/%d.md", i), "one")
	}
	_, known := fileSightings(key, block(0, instructions(files...)), nil)
	require.Len(t, known, contextledger.MaxFiles)
	for range 2 {
		got, after := fileSightings(key, block(2, instructions("/w/0.md", "two", "/w/x.md", "one")), known)
		require.Len(t, got, 2)
		assert.Equal(t, []string{"low", "low"}, []string{got[0].Confidence, got[1].Confidence})
		assert.Equal(t, []string{contextledger.FlagChanged}, got[0].Flags)
		assert.Empty(t, got[1].Flags, "the thread had no such file")
		assert.Equal(t, known, after)
		known = after
	}
}
