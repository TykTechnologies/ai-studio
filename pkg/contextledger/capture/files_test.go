package capture

import (
	"fmt"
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
		for i := range maxFiles + 100 {
			out = append(out, fmt.Sprintf("/w/%d.md", i), v)
		}
		return out
	}
	assert.Len(t, e.say(instructions(files("one")...)).Files, maxFiles)
	require.Len(t, e.say(instructions(files("two")...)).Files, maxFiles)
	require.NoError(t, e.r.Close(t.Context()))
	s := e.r.shards[0].state
	th := threadOf(callOf(nil))
	assert.Len(t, s.files(th), maxFiles)
	assert.Equal(t, s.threads[th].Value.(*remembered).size(), s.bytes)
	assert.Greater(t, s.bytes, int64(maxFiles*33))
	s.max = 1000
	s.setFiles(th, s.files(th))
	assert.Zero(t, s.bytes)
	s.setFiles(th, nil)
	assert.Empty(t, s.threads)
}
