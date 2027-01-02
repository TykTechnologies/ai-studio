package hook

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

const fixtures = "../../../../testdata/agent_hooks/"

// drive is what makes the paths of the tests absolute here, and hostOS the system
// that follows them.
var drive, hostOS = "", "linux"

func init() {
	if runtime.GOOS == "windows" {
		drive, hostOS = "C:", "windows"
	}
}

// recordedDir is the working directory of the recordings.
func recordedDir() string { return drive + "/probe/work" }

var clients = map[string]string{ClaudeCode: "claude-code-2.1.358", Codex: "codex-cli-0.180.0", GrokBuild: "grok-cli-1.0.122"}

// recorded are the events that a real client sent (testdata/agent_hooks).
type recorded struct {
	Case, Event string
	Payload     json.RawMessage
}

func recordings(t *testing.T, agent string) (out []recorded) {
	t.Helper()
	f, err := os.Open(fixtures + clients[agent] + "/linux-x64/payloads.jsonl")
	require.NoError(t, err)
	defer f.Close()
	lines := bufio.NewScanner(f)
	lines.Buffer(nil, 1<<20)
	for lines.Scan() {
		var r recorded
		require.NoError(t, json.Unmarshal(bytes.ReplaceAll(lines.Bytes(), []byte("/probe/work"), []byte(recordedDir())), &r))
		out = append(out, r)
	}
	require.NoError(t, lines.Err())
	require.NotEmpty(t, out)
	return out
}

// payload is the recorded event of a tool, with replacements in its text.
func payload(t *testing.T, agent, event, tool string, replace ...string) string {
	t.Helper()
	for _, r := range recordings(t, agent) {
		var p struct {
			Tool string `json:"tool_name"`
		}
		require.NoError(t, json.Unmarshal(r.Payload, &p))
		if r.Event == event && p.Tool == tool {
			return strings.NewReplacer(replace...).Replace(string(r.Payload))
		}
	}
	t.Fatalf("%s has no recorded %s of %q", agent, event, tool)
	return ""
}

// world is a machine with a seed and a cache.
type world struct {
	t     *testing.T
	agent string
	now   time.Time
	dir   string
	keys  map[string]ed25519.PrivateKey
	// options changes what Check gets.
	options func(*Options)
}

func newWorld(t *testing.T, agent string) *world {
	w := &world{t: t, agent: agent, now: time.Now(), dir: t.TempDir(), keys: map[string]ed25519.PrivateKey{}}
	for _, id := range []string{"a", "b", "c"} {
		_, k, err := ed25519.GenerateKey(nil)
		require.NoError(t, err)
		w.keys[id] = k
	}
	return w
}

func (w *world) public(ids ...string) map[string]ed25519.PublicKey {
	out := map[string]ed25519.PublicKey{}
	for _, id := range ids {
		out[id] = w.keys[id].Public().(ed25519.PublicKey)
	}
	return out
}

func deny(id, rule string) toolrule.Rule {
	return toolrule.Rule{ID: id, Rule: rule, Outcome: toolrule.Deny, Reason: "No " + id + "."}
}

func closed(r toolrule.Rule) toolrule.Rule  { r.OnUnavailable = toolrule.Deny; return r }
func logOnly(r toolrule.Rule) toolrule.Rule { r.Mode = toolrule.LogOnly; return r }

func with(outcome toolrule.Outcome, r toolrule.Rule) toolrule.Rule { r.Outcome = outcome; return r }

// bundle is signed by key, was issued age ago and names the keys that are to
// be trusted.
func (w *world) bundle(key string, age time.Duration, names []string, rules ...toolrule.Rule) []byte {
	return w.sign(key, toolrule.Bundle{IssuedAt: w.now.Add(-age), Keys: w.public(names...), Rules: rules})
}

func (w *world) sign(key string, b toolrule.Bundle) []byte {
	w.t.Helper()
	b.PackID, b.Version = "pack", "1.0.0"
	if b.AgentType == "" {
		b.AgentType = AgentType(w.agent)
	}
	b.ExpiresAt = b.IssuedAt.Add(toolrule.Lifetime)
	raw, err := toolrule.Sign(b, key, w.keys[key])
	require.NoError(w.t, err)
	return raw
}

func (w *world) seedPath() string { return filepath.Join(w.dir, "seed.json") }
func (w *world) cache() Cache     { return Cache{Dir: filepath.Join(w.dir, "cache")} }

// seed installs a seed that trusts key a and is from 24 hours ago.
func (w *world) seed(rules ...toolrule.Rule) {
	w.seedOf(w.bundle("a", 24*time.Hour, []string{"a"}, rules...))
}

func (w *world) seedOf(bundle []byte) {
	w.t.Helper()
	raw, err := json.Marshal(toolrule.Seed{Studio: "https://Studio.example.com/", Keys: w.public("a"), Bundle: bundle})
	require.NoError(w.t, err)
	require.NoError(w.t, os.WriteFile(w.seedPath(), raw, 0o600))
}

// serve saves a bundle as the sync does.
func (w *world) serve(raw []byte) error {
	w.t.Helper()
	s, err := ReadSeed(w.seedPath(), w.agent)
	require.NoError(w.t, err)
	return w.cache().Save(s, raw, `"etag"`, w.now)
}

// rules serves a current bundle.
func (w *world) rules(rules ...toolrule.Rule) {
	w.t.Helper()
	require.NoError(w.t, w.serve(w.bundle("a", time.Hour, []string{"a"}, rules...)))
}

// lists serves a bundle with the names of MCP servers, nil for no such list.
func (w *world) lists(allow, deny []string) {
	w.t.Helper()
	m := toolrule.MCPRules{}
	for _, name := range allow {
		m.Allow = append(m.Allow, toolrule.MCPMatch{Name: name})
	}
	for _, name := range deny {
		m.Deny = append(m.Deny, toolrule.MCPMatch{Name: name})
	}
	raw := w.sign("a", toolrule.Bundle{IssuedAt: w.now.Add(-time.Hour), Keys: w.public("a"), MCP: &m})
	require.NoError(w.t, w.serve(raw))
}

func (w *world) check(event string) Result {
	w.t.Helper()
	return w.checkFrom(strings.NewReader(event))
}

func (w *world) checkFrom(in io.Reader) Result {
	w.t.Helper()
	o := Options{Agent: w.agent, In: in, SeedPath: w.seedPath(), Now: func() time.Time { return w.now }, Deadline: time.Now().Add(time.Minute),
		Cache: func(studio string) Cache {
			assert.Equal(w.t, "https://studio.example.com", studio)
			return w.cache()
		},
		machine:    machine{os: "linux", home: "/home/dev", resolve: func(p string) string { return p }},
		powerShell: func() bool { return false }}
	if w.options != nil {
		w.options(&o)
	}
	return Check(o)
}

// here has the hook run on this system, for a test with real paths.
func (w *world) here() { w.options = func(o *Options) { o.machine.os = hostOS } }

// answered is what the client gets.
func (w *world) answered(r Result) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = Answer(w.agent, r, &out, &errOut)
	return code, out.String(), errOut.String()
}

func shellEvent(t *testing.T, agent, command string) string {
	raw, err := json.Marshal(command)
	require.NoError(t, err)
	return payload(t, agent, "PreToolUse", map[string]string{ClaudeCode: "Bash", Codex: "Bash", GrokBuild: "run_terminal_command"}[agent],
		`"echo ok > marker.txt"`, string(raw))
}

// TestRecordings: each event that a client sent is about what it should be.
func TestRecordings(t *testing.T) {
	type call struct {
		kind                     permission.Kind
		command, path, srv, tool string
	}
	echo, notes, made := call{kind: permission.Shell, command: "echo ok > marker.txt"}, "notes.txt", "made.txt"
	mcp := call{kind: permission.MCP, srv: "probe", tool: "echo"}
	want := map[string]map[string]call{
		ClaudeCode: {"Bash": echo, "Monitor": echo, "mcp__probe__echo": mcp,
			"Read":  {kind: permission.Read, path: "/probe/work/" + notes},
			"Write": {kind: permission.Write, path: "/probe/work/" + made}, "Edit": {kind: permission.Write, path: "/probe/work/" + notes}},
		Codex: {"Bash": echo, "mcp__probe__echo": mcp, "apply_patch": {kind: permission.Write, path: "/probe/work/" + made}},
		GrokBuild: {"run_terminal_command": echo, "monitor": echo, "probe__echo": mcp, "": echo, "echo": mcp,
			"read_file": {kind: permission.Read, path: notes}, "grep": {kind: permission.Read, path: "."},
			"write": {kind: permission.Write, path: made}, "search_replace": {kind: permission.Write, path: notes}},
	}
	resolved := func(p string) string { return "/real" + p }
	for agent := range clients {
		seen := map[string]bool{}
		for _, r := range recordings(t, agent) {
			e, err := parse(agent, r.Payload, machine{os: "linux", home: "/home/dev", resolve: resolved})
			require.NoError(t, err, "%s %s", agent, r.Payload)
			e.follow(machine{resolve: resolved})
			var p struct {
				Tool string `json:"tool_name"`
			}
			require.NoError(t, json.Unmarshal(r.Payload, &p))
			assert.Equal(t, r.Event == "SessionStart", e.SessionStart)
			assert.NotEmpty(t, e.Session)
			decides := r.Event == "PreToolUse" || strings.HasPrefix(r.Event, "before")
			c, ok := want[agent][p.Tool]
			if !decides || !ok {
				assert.Empty(t, e.Kind, "%s %s", agent, r.Payload)
				continue
			}
			seen[p.Tool] = true
			assert.NotEmpty(t, e.ToolUse)
			assert.Equal(t, c.kind, e.Kind, "%s %s", agent, p.Tool)
			for _, got := range e.Calls {
				if strings.HasSuffix(got.Command, "echo ok > marker.txt") {
					got.Command = c.command // models put something before it
				}
				got.Path = strings.TrimPrefix(got.Path, drive)
				assert.Equal(t, c, call{got.Kind, got.Command, strings.Replace(got.Path, "/probe/work/./", "", 1), got.Server, got.Tool}, "%s %s", agent, p.Tool)
				assert.Equal(t, recordedDir(), got.Cwd, "%s %s", agent, r.Payload)
				assert.Equal(t, "/home/dev", got.Home)
				if c.path != "" {
					assert.Equal(t, "/real"+filepath.Join(recordedDir(), strings.TrimPrefix(c.path, "/probe/work")), got.ResolvedPath)
				}
			}
			assert.Len(t, e.Calls, 1)
		}
		assert.Len(t, seen, len(want[agent]), "%s: %v", agent, seen)
	}
}

// TestAnswers: the clients get what they were recorded to act on.
func TestAnswers(t *testing.T) {
	reason := "No push. (rule push)"
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed()
		w.rules(deny("push", "shell:git push *"), with(toolrule.Ask, toolrule.Rule{ID: "ask", Rule: "shell:npm publish"}),
			with(toolrule.Allow, toolrule.Rule{ID: "ls", Rule: "shell:ls *", Reason: "Fine."}),
			with(toolrule.Allow, toolrule.Rule{ID: "git", Rule: "shell:git *"}), with(toolrule.Allow, toolrule.Rule{ID: "npm", Rule: "shell:npm *"})) // deny and ask win
		terminal := func(decision, reason string) string {
			return `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"` + decision + `","permissionDecisionReason":"` + reason + `"}}` + "\n"
		}
		ask := terminal("ask", "The policy asks for a confirmation of this call. (rule ask)")
		allow := terminal("allow", "Fine.")
		if agent == Codex {
			ask = terminal("deny", "This call needs a confirmation, which this agent cannot ask for. (rule ask)")
			allow = "" // it does not know this answer
		}
		for command, want := range map[string]string{"git push x": terminal("deny", reason), "npm publish": ask, "ls x": allow, "make x": ""} {
			code, out, errOut := w.answered(w.check(shellEvent(t, agent, command)))
			assert.Equal(t, ExitOK, code)
			assert.Equal(t, want, out, "%s %s", agent, command)
			assert.Empty(t, errOut)
		}
	}
}

func TestAnswers_Desktop(t *testing.T) {
	w := newWorld(t, GrokBuild)
	w.seed()
	w.rules(with(toolrule.Ask, deny("x", "shell:other *")), with(toolrule.Ask, deny("probe", "mcp:probe/*")), with(toolrule.Ask, deny("env", "read:**/.env")), with(toolrule.Ask, deny("w", "write:**/.env")))
	said := func(event, decision, reason string) {
		code, out, _ := w.answered(w.check(event))
		assert.Equal(t, ExitOK, code)
		assert.Equal(t, `{"permission":"`+decision+`","user_message":"`+reason+`","agent_message":"`+reason+`"}`+"\n", out)
	}
	said(payload(t, GrokBuild, "beforeShellExecution", "", "echo ok > marker.txt", "other x"), "ask", "No x. (rule x)")
	said(payload(t, GrokBuild, "beforeMCPExecution", "echo"), "ask", "No probe. (rule probe)")
	said(`{"hook_event_name":"beforeReadFile","conversation_id":"c","file_path":"/w/.env","content":"A=b","workspace_roots":["/w"]}`,
		"deny", "This call needs a confirmation, which this agent cannot ask for. No env. (rule env)")
	said(`{"hook_event_name":"preToolUse","conversation_id":"c","tool_name":"Write","tool_input":{"file_path":"/w/.env"},"cwd":"/w"}`,
		"deny", "This call needs a confirmation, which this agent cannot ask for. No w. (rule w)")
}

// desktopCalls has a call for each event of the desktop app, the one of a shell
// command first.
func desktopCalls(t *testing.T) []string {
	return []string{
		payload(t, GrokBuild, "beforeShellExecution", "", "echo ok > marker.txt", "make x"),
		`{"hook_event_name":"beforeMCPExecution","conversation_id":"c","mcp_server_name":"other","tool_name":"echo","cwd":"/w"}`,
		`{"hook_event_name":"beforeReadFile","conversation_id":"c","file_path":"/w/a.txt","content":"A=b","workspace_roots":["/w"]}`,
		`{"hook_event_name":"preToolUse","conversation_id":"c","tool_name":"Write","tool_input":{"file_path":"/w/a.txt"},"cwd":"/w"}`,
	}
}

// decisionIn is the decision in an answer, "" if there is no answer.
func decisionIn(t *testing.T, out string) string {
	t.Helper()
	if out == "" {
		return ""
	}
	var a struct {
		Permission string `json:"permission"`
		Specific   struct {
			Decision string `json:"permissionDecision"`
		} `json:"hookSpecificOutput"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &a), out)
	return a.Permission + a.Specific.Decision
}

// TestAnswers_NoDecision: only a rule allows a call. For one that the hook
// neither denies nor asks about, it says nothing, and the agent's own
// permissions decide.
func TestAnswers_NoDecision(t *testing.T) {
	logged := deny("log", "shell:make *")
	logged.Mode = toolrule.LogOnly
	push, shut := deny("push", "shell:git push *"), closed(deny("shut", "read:/shut"))
	desktop := desktopCalls(t)
	shell := desktop[:1]
	for name, tc := range map[string]struct {
		setup  func(w *world)
		events []string
		gap    string
	}{
		"no rule":                      {func(w *world) { w.rules(push) }, desktop, ""},
		"no rule, one is fail-closed":  {func(w *world) { w.rules(push, shut) }, desktop, ""},
		"a log-only rule":              {func(w *world) { w.rules(logged) }, shell, ""},
		"no valid rules":               {func(*world) {}, desktop, GapMissing},
		"too late":                     {func(w *world) { w.rules(deny("make", "shell:make *")); w.slowly() }, shell, GapDeadline},
		"too late, one is fail-closed": {func(w *world) { w.rules(deny("make", "shell:make *"), shut); w.slowly() }, shell, GapDeadline},
	} {
		w := newWorld(t, GrokBuild)
		w.seed()
		tc.setup(w)
		for _, event := range tc.events {
			for _, closed := range []bool{false, true} {
				r := w.check(event)
				r.FailClosed = closed
				if tc.gap != "" {
					require.NotNil(t, r.Decision, name)
					assert.Equal(t, tc.gap, r.Decision.Gap, name)
				}
				code, out, errOut := w.answered(r)
				assert.Equal(t, ExitOK, code, name)
				assert.Empty(t, out, "%s %s", name, event)
				assert.Empty(t, errOut)
			}
		}
	}

	// An allow is from a rule, in each form and for each agent.
	allow := func(id, rule string) toolrule.Rule {
		return with(toolrule.Allow, toolrule.Rule{ID: id, Rule: rule})
	}
	for agent := range clients {
		events := []string{shellEvent(t, agent, "make x")}
		if agent == GrokBuild {
			events = append(events, desktop...)
		}
		for want, rules := range map[string][]toolrule.Rule{
			"":      {push},
			"allow": {allow("make", "shell:make *"), allow("mcp", "mcp:other/*"), allow("read", "read:**"), allow("write", "write:**")},
		} {
			w := newWorld(t, agent)
			w.seed()
			w.rules(rules...)
			for _, event := range events {
				r := w.check(event)
				r.FailClosed = true
				code, out, errOut := w.answered(r)
				assert.Equal(t, ExitOK, code)
				assert.Empty(t, errOut)
				require.NotNil(t, r.Decision)
				assert.Equal(t, want, r.Decision.Outcome, "%s %s", agent, event)
				said := want
				if agent == Codex {
					said = "" // it does not know this answer
				}
				assert.Equal(t, said, decisionIn(t, out), "%s %s", agent, event)
			}
		}
	}
}

// brokenWriter takes nothing.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, os.ErrClosed }

// TestAnswers_FailClosed: with the flag, the hook denies what it cannot read or
// check at all, in the desktop app's form, whatever it knows about the event.
func TestAnswers_FailClosed(t *testing.T) {
	push, shut := deny("push", "shell:git push *"), closed(deny("shut", "read:/shut"))
	call := desktopCalls(t)[0]
	unread := map[string]string{"half an object": "{", "no JSON": "make x", "nothing": ""}
	answered := func(w *world, event string, flag bool) (code int, out, errOut string) {
		r := w.check(event)
		r.FailClosed = flag
		return w.answered(r)
	}
	isDeny := func(code int, out, errOut, at string) {
		t.Helper()
		assert.Equal(t, ExitOK, code, at)
		var a map[string]string
		require.NoError(t, json.Unmarshal([]byte(out), &a), at)
		assert.Equal(t, "deny", a["permission"], at)
		assert.Contains(t, a["user_message"], unchecked, at)
		assert.Equal(t, unchecked, a["agent_message"], at)
		assert.Empty(t, errOut, at)
	}
	for name, event := range unread {
		for rule, r := range map[string]toolrule.Rule{"none is fail-closed": push, "one is fail-closed": shut} {
			w := newWorld(t, GrokBuild)
			w.seed(r)
			w.rules(r)
			code, out, errOut := answered(w, event, true)
			isDeny(code, out, errOut, name+", "+rule)
			code, out, _ = answered(w, event, false)
			assert.Equal(t, map[bool]int{true: ExitDeny, false: ExitFailed}[r.ID == "shut"], code, name)
			assert.Empty(t, out)
		}
	}

	// An event that it does not know.
	w := newWorld(t, GrokBuild)
	w.seed(push)
	const unknown = `{"hook_event_name":"beforeLunch","conversation_id":"c","command":"make x"}`
	code, out, errOut := answered(w, unknown, true)
	isDeny(code, out, errOut, "an unknown event")
	code, out, _ = answered(w, unknown, false)
	assert.Equal(t, ExitOK, code)
	assert.Empty(t, out)

	// The rules on the machine are missing or damaged.
	w = newWorld(t, GrokBuild)
	code, out, errOut = answered(w, call, true)
	isDeny(code, out, errOut, "no rules")
	require.NoError(t, os.WriteFile(w.seedPath(), []byte("{"), 0o600))
	code, out, errOut = answered(w, call, true)
	isDeny(code, out, errOut, "damaged rules")

	// A call that it can read is denied only if such a rule could be about it.
	w = newWorld(t, GrokBuild)
	w.seed()
	w.rules(closed(deny("make", "shell:make *")))
	w.slowly()
	code, out, errOut = answered(w, call, true)
	assert.Equal(t, ExitOK, code)
	assert.Equal(t, "deny", decisionIn(t, out))
	assert.Empty(t, errOut)

	// Without a place for the answer, the exit code denies.
	for name, r := range map[string]Result{"no decision": {Err: errPayload}, "a rule": {Unread: true, Outcome: toolrule.Deny, Reason: unchecked}} {
		r.FailClosed = true
		var said bytes.Buffer
		assert.Equal(t, ExitDeny, Answer(GrokBuild, r, brokenWriter{}, &said), name)
		assert.Contains(t, said.String(), unchecked, name)
	}

	// The start of a session is never denied, and the flag is not for others.
	for name, tc := range map[string]struct {
		agent string
		r     Result
	}{
		"a session":     {GrokBuild, Result{Err: errPayload, Event: Event{SessionStart: true, form: desktop}}},
		"another agent": {ClaudeCode, Result{Err: errPayload}},
	} {
		tc.r.FailClosed = true
		var said, errors bytes.Buffer
		assert.Equal(t, ExitFailed, Answer(tc.agent, tc.r, &said, &errors), name)
		assert.Empty(t, said.String(), name)
	}
	w = newWorld(t, GrokBuild)
	w.seed(push)
	code, out, _ = answered(w, `{"hook_event_name":"sessionStart","conversation_id":"c"}`, true)
	assert.Equal(t, ExitOK, code)
	assert.Empty(t, out)
}

// TestStates has a case for each row of the design's table.
func TestStates(t *testing.T) {
	other, shut := deny("other", "shell:other *"), closed(deny("shut", "shell:shut *"))
	for name, tc := range map[string]struct {
		setup func(w *world)
		// denied are the commands of other, shut and new that are denied.
		denied []string
		gap    string
	}{
		"a current bundle": {func(w *world) { w.rules(other, shut, deny("new", "shell:new *")) }, []string{"other", "shut", "new"}, ""},
		"no bundle":        {func(*world) {}, []string{"other", "shut"}, GapMissing},
		"an expired bundle": {func(w *world) {
			w.rules(other, shut)
			w.now = w.now.Add(toolrule.Lifetime + time.Hour)
		}, []string{"shut"}, GapExpired},
		"a changed bundle": {func(w *world) {
			w.rules(other, shut)
			raw, err := os.ReadFile(w.cache().bundlePath())
			require.NoError(w.t, err)
			i := bytes.Index(raw, []byte(`"payload":"`)) + 60
			raw[i] ^= 1
			require.NoError(w.t, os.WriteFile(w.cache().bundlePath(), raw, 0o600))
		}, []string{"shut"}, GapInvalid},
		"half a bundle": {func(w *world) {
			w.rules(other, shut)
			require.NoError(w.t, os.Truncate(w.cache().bundlePath(), 100))
		}, []string{"shut"}, GapInvalid},
		"a bundle of another agent": {func(w *world) {
			raw := w.sign("a", toolrule.Bundle{AgentType: "opencode", IssuedAt: w.now})
			require.Error(w.t, w.serve(raw))
			file, _ := json.Marshal(cached{Bundle: raw})
			require.NoError(w.t, os.MkdirAll(w.cache().Dir, 0o700))
			require.NoError(w.t, os.WriteFile(w.cache().bundlePath(), file, 0o600))
		}, []string{"shut"}, GapInvalid},
		"a bundle from before the seed": {func(w *world) {
			require.NoError(w.t, w.serve(w.bundle("a", 48*time.Hour, []string{"a"}, deny("new", "shell:new *"))))
		}, []string{"other", "shut"}, GapRollback},
		"an old seed": {func(w *world) { w.now = w.now.Add(365 * 24 * time.Hour) }, []string{"other", "shut"}, GapMissing},
		"a deleted bundle": {func(w *world) {
			w.rules(other, shut, deny("new", "shell:new *"))
			require.NoError(w.t, os.Remove(w.cache().bundlePath()))
		}, []string{"other", "shut"}, GapMissing},
	} {
		w := newWorld(t, ClaudeCode)
		w.seed(other, shut)
		tc.setup(w)
		var denied []string
		for _, command := range []string{"other", "shut", "new"} {
			r := w.check(shellEvent(t, ClaudeCode, command+" x"))
			require.NoError(t, r.Err, name)
			if r.Outcome == toolrule.Deny {
				denied = append(denied, command)
				assert.Equal(t, command, r.Decision.RuleID)
			} else {
				assert.Empty(t, r.Outcome, name)
			}
			assert.Equal(t, tc.gap, r.Decision.Gap, name)
			assert.Equal(t, "pack", r.Decision.PackID)
		}
		assert.Equal(t, tc.denied, denied, name)
	}
}

// TestBeforeSignIn: until Studio has served rules, all of the seed's apply as
// they would later, with its lists of MCP servers.
func TestBeforeSignIn(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	logged := deny("logged", "shell:logged *")
	logged.Mode = toolrule.LogOnly
	w.seed(with(toolrule.Ask, deny("ask", "shell:ask *")), with(toolrule.Allow, deny("allow", "shell:allow *")), logged)
	for command, want := range map[string]struct {
		outcome        toolrule.Outcome
		recorded, mode string
	}{
		"ask":    {toolrule.Ask, "ask", "enforce"},
		"allow":  {toolrule.Allow, "allow", "enforce"},
		"logged": {"", "deny", "log_only"},
		"make":   {},
	} {
		r := w.check(shellEvent(t, ClaudeCode, command+" x"))
		require.NoError(t, r.Err, command)
		assert.Equal(t, want.outcome, r.Outcome, command)
		assert.Equal(t, want.recorded, r.Decision.Outcome, command)
		assert.Equal(t, want.mode, r.Decision.Mode, command)
		assert.Equal(t, GapMissing, r.Decision.Gap, command)
	}
}

// TestNoSeed: without a seed the hook fails, also when there is a cache, and
// the client's own setting decides.
func TestNoSeed(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	w.seed(closed(deny("x", "shell:x *")))
	w.rules(deny("x", "shell:x *"))
	seed, err := os.ReadFile(w.seedPath())
	require.NoError(t, err)
	other := newWorld(t, Codex)
	other.seed()
	foreign, err := os.ReadFile(other.seedPath())
	require.NoError(t, err)
	for name, content := range map[string][]byte{"missing": nil, "half": seed[:200], "changed": bytes.Replace(seed, []byte(`"payload":"`), []byte(`"payload":"AAAA`), 1), "of another agent": foreign} {
		if content == nil {
			require.NoError(t, os.Remove(w.seedPath()))
		} else {
			require.NoError(t, os.WriteFile(w.seedPath(), content, 0o600))
		}
		r := w.check(shellEvent(t, ClaudeCode, "x y"))
		require.ErrorIs(t, r.Err, ErrNoSeed, name)
		code, out, errOut := w.answered(r)
		assert.Equal(t, ExitFailed, code, name)
		assert.Empty(t, out)
		assert.Contains(t, errOut, "not installed")
	}
}

func TestKeyRotation(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	w.seed(closed(deny("seed", "shell:seed *")))
	outcome := func() (toolrule.Outcome, string) {
		r := w.check(shellEvent(t, ClaudeCode, "x y"))
		return r.Outcome, r.Decision.Gap
	}
	x := deny("x", "shell:x *")
	unknown := w.bundle("b", 0, []string{"a", "b"}, x)
	require.ErrorIs(t, w.serve(unknown), toolrule.ErrUnknownKey, "nothing has named b yet")

	require.NoError(t, w.serve(w.bundle("a", time.Hour, []string{"a", "b"}, x)))
	require.NoError(t, w.serve(unknown))
	got, gap := outcome()
	assert.Equal(t, toolrule.Deny, got)
	assert.Empty(t, gap)

	// b names c, and by then the bundle of a has expired.
	require.NoError(t, w.serve(w.bundle("b", 0, []string{"a", "b", "c"}, x)))
	w.now = w.now.Add(30 * 24 * time.Hour)
	require.NoError(t, w.serve(w.bundle("c", 0, []string{"a", "b", "c"}, x)))
	got, gap = outcome()
	assert.Equal(t, toolrule.Deny, got)
	assert.Empty(t, gap)

	// Without the bundles that named the keys, or with one that was changed,
	// only the seed counts.
	list, err := os.ReadFile(w.cache().keysPath())
	require.NoError(t, err)
	_, own, err := ed25519.GenerateKey(nil)
	require.NoError(t, err)
	w.keys["mine"] = own
	forged, err := json.Marshal([]json.RawMessage{w.bundle("mine", 0, []string{"a", "b", "c", "mine"}, x)})
	require.NoError(t, err)
	for name, content := range map[string][]byte{"missing": []byte("[]"), "changed": bytes.Replace(list, []byte(`"payload":"`), []byte(`"payload":"AAAA`), 1),
		"signed with a key of the user": forged, "keys only": []byte(`{"c":"` + "AAAA" + `"}`)} {
		require.NoError(t, os.WriteFile(w.cache().keysPath(), content, 0o600))
		got, gap = outcome()
		assert.Empty(t, got, name)
		assert.Equal(t, GapInvalid, gap, name)
	}
	require.NoError(t, os.WriteFile(w.cache().keysPath(), list, 0o600))
	got, _ = outcome()
	assert.Equal(t, toolrule.Deny, got)
}

// TestOlderBundle: what Studio serves counts, also if it is older than what it
// served before.
func TestOlderBundle(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	w.seed()
	w.rules(deny("x", "shell:x *"))
	require.NoError(t, w.serve(w.bundle("a", 3*time.Hour, []string{"a"}, deny("y", "shell:y *"))))
	assert.Empty(t, w.check(shellEvent(t, ClaudeCode, "x y")).Outcome)
	r := w.check(shellEvent(t, ClaudeCode, "y x"))
	assert.Equal(t, toolrule.Deny, r.Outcome)
	assert.Empty(t, r.Decision.Gap)
}

// slowly makes the evaluation wait until the test ends.
func (w *world) slowly() {
	stop := make(chan struct{})
	w.t.Cleanup(func() { close(stop) })
	w.options = func(o *Options) {
		o.Deadline = time.Now().Add(50 * time.Millisecond)
		o.evaluate = func(*toolrule.Set, toolrule.Call) toolrule.Decision {
			<-stop
			return toolrule.Decision{Outcome: toolrule.Allow}
		}
	}
}

func TestDeadline(t *testing.T) {
	shellRule, readRule := closed(deny("s", "shell:s *")), closed(deny("r", "read:r"))
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed()
		w.slowly()
		event := shellEvent(t, agent, "x y")

		w.rules(shellRule)
		start := time.Now()
		r := w.check(event)
		assert.Less(t, time.Since(start), Budget)
		code, out, _ := w.answered(r)
		assert.Equal(t, ExitOK, code)
		assert.Contains(t, out, `"permissionDecision":"deny"`)
		assert.Equal(t, GapDeadline, r.Decision.Gap)
		assert.Equal(t, "deny", r.Decision.Outcome)

		w.rules(readRule, deny("open", "shell:x *"))
		r = w.check(event)
		code, out, _ = w.answered(r)
		assert.Equal(t, ExitOK, code)
		assert.Empty(t, out, "no rule for this kind of tool is fail-closed")
		assert.Equal(t, GapDeadline, r.Decision.Gap)
		assert.Empty(t, r.Decision.Outcome)
	}
}

// TestDeadline_NoEvent: what the call is about is not known.
func TestDeadline_NoEvent(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	in, out := io.Pipe()
	defer out.Close()
	w.options = func(o *Options) { o.Deadline = time.Now().Add(20 * time.Millisecond) }
	w.seed(closed(deny("r", "read:r")))
	code, stdout, stderr := w.answered(w.checkFrom(in))
	assert.Equal(t, ExitDeny, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "could not be checked")

	w.seed(deny("r", "read:r"))
	code, _, _ = w.answered(w.checkFrom(in))
	assert.Equal(t, ExitFailed, code)
}

// TestDeadline_Files: a disk that does not answer keeps the hook from the rules
// or from where a path leads.
func TestDeadline_Files(t *testing.T) {
	stop := make(chan struct{})
	defer close(stop)
	w := newWorld(t, ClaudeCode)
	event := payload(t, ClaudeCode, "PreToolUse", "Read")
	hang := func(change func(*Options)) {
		w.options = func(o *Options) {
			o.Deadline = time.Now().Add(30 * time.Millisecond)
			change(o)
		}
	}
	hang(func(o *Options) { o.Cache = func(string) Cache { <-stop; return w.cache() } })
	w.seed(closed(deny("s", "shell:s *")))
	r := w.check(event)
	assert.Equal(t, toolrule.Deny, r.Outcome, "the rules in force are not known, so any fail-closed one counts")
	assert.Equal(t, []string{"read", GapDeadline}, []string{r.Decision.ToolKind, r.Decision.Gap})
	w.seed(deny("r", "read:**"))
	r = w.check(event)
	assert.Empty(t, r.Outcome)
	assert.NoError(t, r.Err)

	hang(func(o *Options) { o.machine.resolve = func(string) string { <-stop; return "" } })
	r = w.check(event)
	assert.Equal(t, toolrule.Deny, r.Outcome, "a rule for the path as written needs no look at the files")
	assert.Equal(t, []string{"r", GapMissing}, []string{r.Decision.RuleID, r.Decision.Gap}, "only the rules of the seed are there")
	w.seed(deny("r", "read:**/other"))
	r = w.check(event)
	assert.Empty(t, r.Outcome)
	assert.Equal(t, []string{"read", GapDeadline}, []string{r.Decision.ToolKind, r.Decision.Gap}, "the kind of the call is known")

	// The rules of the seed are older than those in the cache.
	w.rules(closed(deny("new", "read:**/.env")))
	r = w.check(event)
	assert.Equal(t, toolrule.Deny, r.Outcome, "a rule in the cache is known before a path is looked up")
	assert.Equal(t, []string{"read", GapDeadline}, []string{r.Decision.ToolKind, r.Decision.Gap})
	w.rules(closed(deny("new", "write:**/.env")))
	assert.Empty(t, w.check(event).Outcome, "it is about another kind of call")
}

// TestLinkedDirectories: home and the working directory are behind links, which
// the client names, and the agent names the file either way.
func TestLinkedDirectories(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(names ...string) string { return filepath.Join(append([]string{root}, names...)...) }
	for _, dir := range []string{at("real", "dev", ".ssh"), at("real", "app", "src")} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}
	for link, to := range map[string]string{"dev": at("real", "dev"), "app": at("real", "app"),
		"real/app/src/out": at("real", "dev"), "real/app/in": at("real", "app", "src")} {
		if runtime.GOOS == "windows" {
			b, err := exec.Command("cmd", "/c", "mklink", "/J", at(link), to).CombinedOutput()
			require.NoError(t, err, "%s", b)
			continue
		}
		require.NoError(t, os.Symlink(to, at(link)))
	}
	broken := func(p string) string {
		if p == at("dev") || p == at("app") {
			return ""
		}
		return resolve(p)
	}
	for _, tc := range []struct{ home, cwd string }{{"dev", "real/app"}, {"real/dev", "app"}, {"dev", "app"}, {"real/dev", "real/app"}} {
		for agent, tool := range writes {
			file := tool[1]
			if strings.HasPrefix(file, "/") {
				file = drive + file
			}
			w := newWorld(t, agent)
			w.seed()
			check := func(path string, with func(string) string) (toolrule.Outcome, string) {
				w.options = func(o *Options) { o.machine = machine{os: hostOS, home: at(tc.home), resolve: with} }
				r := w.check(payload(t, agent, "PreToolUse", tool[0], file, filepath.ToSlash(path), recordedDir(), filepath.ToSlash(at(tc.cwd))))
				require.NotNil(t, r.Decision)
				return r.Outcome, r.Decision.Gap
			}
			for rule, names := range map[string][2]string{"write:~/.ssh/**": {"dev", ".ssh/new"}, "write:src/**": {"app", "src/new"}, "write:~/**": {"dev", "new"}} {
				for _, name := range []string{at(names[0], names[1]), at("real", names[0], names[1])} {
					for _, outcome := range []toolrule.Outcome{toolrule.Deny, toolrule.Ask} {
						w.rules(with(outcome, deny("r", rule)))
						got, gap := check(name, resolve)
						assert.Equal(t, []string{string(outcome), ""}, []string{string(got), gap}, "%s %+v %s %s", agent, tc, rule, name)
					}
					w.rules(closed(deny("r", rule)))
					got, _ := check(name, broken)
					assert.Equal(t, toolrule.Deny, got, "not resolved: %s %+v %s %s", agent, tc, rule, name)
				}
			}
			w.rules(with(toolrule.Allow, deny("r", "write:src/**")))
			got, _ := check(at(tc.cwd, "src", "new"), resolve)
			assert.Equal(t, toolrule.Allow, got, "%s %+v", agent, tc)
			got, _ = check(at(tc.cwd, "new"), resolve)
			assert.Empty(t, got, "%s %+v", agent, tc)
			for _, name := range []string{"src/out/new", "in/new"} {
				got, _ = check(at(tc.cwd, name), resolve)
				assert.Empty(t, got, "an allow needs the file with and without links in the folder: %s %+v %s", agent, tc, name)
			}
		}
	}
}

// TestReasonOfFolder: a fail-closed rule blocks because of where a folder is. The
// developer has to be told that, since another call would not help.
func TestReasonOfFolder(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	at := func(name string) string { return filepath.Join(root, name) }
	inHome, inCwd, any := closed(deny("r", "write:~/.ssh/**")), closed(deny("r", "write:src/**")), closed(deny("r", "write:**/.env"))
	for _, tc := range []struct {
		rule          toolrule.Rule
		unknown, file string
		want          string // "" for not blocked
	}{
		{inHome, "home", "other/a", uncheckedHome}, {inHome, "home", "home/a", uncheckedHome}, {inHome, "cwd", "other/a", ""},
		{inCwd, "cwd", "other/a", uncheckedCwd}, {inCwd, "cwd", "cwd/a", uncheckedCwd}, {inCwd, "home", "other/a", ""},
		{any, "cwd", "cwd/a", uncheckedPath}, {any, "home", "other/a", ""},
		{inHome, "other", "other/a", uncheckedPath}, {inCwd, "other", "other/a", uncheckedPath},
	} {
		for agent, tool := range writes {
			file := tool[1]
			if strings.HasPrefix(file, "/") {
				file = drive + file
			}
			w := newWorld(t, agent)
			w.seed()
			w.rules(tc.rule)
			w.options = func(o *Options) {
				o.machine = machine{os: hostOS, home: at("home"), resolve: func(p string) string {
					if p == at(tc.unknown) || strings.HasPrefix(p, at(tc.unknown)+string(filepath.Separator)) {
						return ""
					}
					return resolve(p)
				}}
			}
			r := w.check(payload(t, agent, "PreToolUse", tool[0], file, filepath.ToSlash(at(tc.file)), recordedDir(), filepath.ToSlash(at("cwd"))))
			assert.Equal(t, tc.want, r.Reason, "%s %+v", agent, tc)
			if tc.want == "" {
				assert.Empty(t, r.Outcome, "%s %+v", agent, tc)
				continue
			}
			assert.Equal(t, toolrule.Deny, r.Outcome, "%s %+v", agent, tc)
			_, stdout, stderr := w.answered(r)
			assert.Contains(t, stdout+stderr, tc.want, agent)
		}
	}
}

func TestPanicAndBadInput(t *testing.T) {
	bad := []string{"", "null", "[]", "{", "{}", `{"hook_event_name":"PreToolUse"}`, `{"hook_event_name":"PreToolUse","tool_name":7}`}
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed(closed(deny("r", "read:r")))
		for _, in := range bad {
			code, stdout, _ := w.answered(w.check(in))
			assert.Equal(t, ExitDeny, code, in)
			assert.Empty(t, stdout)
		}
		w.options = func(o *Options) {
			o.evaluate = func(*toolrule.Set, toolrule.Call) toolrule.Decision { panic("boom") }
		}
		w.rules(closed(deny("s", "shell:s *")))
		r := w.check(shellEvent(t, agent, "x y"))
		assert.Equal(t, toolrule.Deny, r.Outcome)
		assert.Equal(t, GapError, r.Decision.Gap)
		w.rules(deny("s", "shell:s *"))
		r = w.check(shellEvent(t, agent, "x y"))
		assert.Empty(t, r.Outcome)
		assert.Equal(t, GapError, r.Decision.Gap)

		w.seed()
		for _, in := range bad {
			code, stdout, _ := w.answered(w.check(in))
			assert.Equal(t, ExitFailed, code, in)
			assert.Empty(t, stdout)
		}
	}
}

// TestGaps: a rule that cannot be decided denies if it is fail-closed.
func TestGaps(t *testing.T) {
	const code = `python3 -c "print(1)"`
	pushes, ask := deny("push", "shell:git push *"), with(toolrule.Ask, deny("py", "shell:python3 *"))
	for name, tc := range map[string]struct {
		rules   []toolrule.Rule
		outcome toolrule.Outcome
		rule    string
	}{
		"a gap":                             {[]toolrule.Rule{pushes}, "", ""},
		"fail-closed":                       {[]toolrule.Rule{closed(pushes)}, toolrule.Deny, ""},
		"fail-closed for files":             {[]toolrule.Rule{pushes, closed(deny("r", "read:x"))}, "", ""},
		"an ask with a gap":                 {[]toolrule.Rule{pushes, ask}, toolrule.Ask, "py"},
		"an ask with a gap and fail-closed": {[]toolrule.Rule{closed(pushes), ask}, toolrule.Deny, ""},
	} {
		w := newWorld(t, ClaudeCode)
		w.seed()
		w.rules(tc.rules...)
		r := w.check(shellEvent(t, ClaudeCode, code))
		assert.Equal(t, tc.outcome, r.Outcome, name)
		assert.Equal(t, toolrule.RunsCode, r.Decision.Gap, name)
		assert.Equal(t, tc.rule, r.Decision.RuleID, name)
	}
	w := newWorld(t, ClaudeCode)
	w.seed()
	w.rules(pushes)
	r := w.check(shellEvent(t, ClaudeCode, "echo "+strings.Repeat("x", 200_000)))
	assert.Equal(t, toolrule.WorkLimit, r.Decision.Gap, "not the same as other gaps")
}

func TestLogOnly(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	w.seed()
	push := logOnly(deny("push", "shell:git push *"))
	w.rules(push, with(toolrule.Allow, deny("git", "shell:git *")))
	r := w.check(shellEvent(t, ClaudeCode, "git push x"))
	assert.Equal(t, toolrule.Allow, r.Outcome)
	assert.Equal(t, []string{"deny", "log_only", "push", ""}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID, r.Decision.Gap})
	r = w.check(shellEvent(t, ClaudeCode, "git pull"))
	assert.Equal(t, []string{"allow", "enforce", "git"}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID})
	w.rules(push)
	r = w.check(shellEvent(t, ClaudeCode, `python3 -c "print(1)"`))
	assert.Empty(t, r.Outcome)
	assert.Equal(t, []string{"", "", "", toolrule.RunsCode}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID, r.Decision.Gap})
	r = w.check(shellEvent(t, ClaudeCode, "make"))
	assert.Equal(t, []string{"", "", "", ""}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID, r.Decision.Gap}, "recorded, though no rule matched")
}

func TestMCP(t *testing.T) {
	lists := func(mode toolrule.Mode) *toolrule.MCPRules {
		return &toolrule.MCPRules{Mode: mode, Deny: []toolrule.MCPMatch{{Name: "probe"}, {URL: "https://x.example.com/*"}}}
	}
	for agent, name := range map[string]string{ClaudeCode: "mcp__probe__echo", Codex: "mcp__probe__echo", GrokBuild: "probe__echo"} {
		w := newWorld(t, agent)
		w.seed()
		serve := func(m *toolrule.MCPRules, rules ...toolrule.Rule) {
			require.NoError(t, w.serve(w.sign("a", toolrule.Bundle{IssuedAt: w.now, MCP: m, Rules: rules})))
		}
		event := payload(t, agent, "PreToolUse", name)
		other := strings.ReplaceAll(event, "probe", "other")
		allow := with(toolrule.Allow, deny("all", "mcp:*/*"))

		serve(nil)
		r := w.check(event)
		assert.Empty(t, r.Outcome)
		assert.Equal(t, []string{"mcp", "probe", "echo", "", ""}, []string{r.Decision.ToolKind, r.Decision.MCPServer, r.Decision.Tool, r.Decision.Outcome, r.Decision.Gap})

		for _, mode := range []toolrule.Mode{"", toolrule.Enforce} {
			serve(lists(mode), allow)
			r = w.check(event)
			assert.Equal(t, toolrule.Deny, r.Outcome)
			assert.Equal(t, []string{"deny", "enforce", MCPRule}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID})
			r = w.check(other)
			assert.Empty(t, r.Outcome, "its address could be on the list, so it is not allowed")
			assert.Equal(t, toolrule.NotEvaluable, r.Decision.Gap)
		}

		serve(lists(toolrule.LogOnly))
		r = w.check(event)
		assert.Empty(t, r.Outcome)
		assert.Equal(t, []string{"deny", "log_only", MCPRule}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.RuleID})
		r = w.check(other)
		assert.Empty(t, r.Outcome)
		assert.Equal(t, []string{"", "", toolrule.NotEvaluable}, []string{r.Decision.Outcome, r.Decision.Mode, r.Decision.Gap})
	}
}

// Rules and lists that are only logged stop no call that a client sent, and the
// record has what they would have stopped.
func TestLogOnlyStopsNothing(t *testing.T) {
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed()
		serve := func(mode toolrule.Mode) {
			var rules []toolrule.Rule
			for _, rule := range []string{"shell:*", "read:**", "write:**"} {
				r := deny(strings.TrimRight(rule, ":*"), rule)
				r.Mode = mode
				rules = append(rules, r)
			}
			m := &toolrule.MCPRules{Mode: mode, Allow: []toolrule.MCPMatch{{Name: "approved"}}}
			require.NoError(t, w.serve(w.sign("a", toolrule.Bundle{IssuedAt: w.now, Rules: rules, MCP: m})))
		}
		var stopped, recorded []string
		byList := false
		for _, mode := range []toolrule.Mode{toolrule.Enforce, toolrule.LogOnly} {
			serve(mode)
			for i, r := range recordings(t, agent) {
				got := w.check(string(r.Payload))
				id := fmt.Sprint(i, r.Case, r.Event)
				if mode == toolrule.Enforce {
					if got.Outcome == toolrule.Deny && got.Decision.Outcome == "deny" {
						stopped = append(stopped, id+" "+got.Decision.RuleID)
						byList = byList || got.Decision.RuleID == MCPRule
					}
					continue
				}
				assert.Empty(t, got.Outcome, id)
				code, _, _ := w.answered(got)
				assert.Zero(t, code, id)
				if got.Decision != nil && got.Decision.Outcome == "deny" {
					assert.Equal(t, "log_only", got.Decision.Mode, id)
					recorded = append(recorded, id+" "+got.Decision.RuleID)
				}
			}
		}
		assert.NotEmpty(t, stopped, agent)
		assert.True(t, byList, agent)
		assert.Equal(t, stopped, recorded, agent)
	}
}

func TestParse(t *testing.T) {
	event := func(tool, input string) string {
		return `{"hook_event_name":"PreToolUse","session_id":"s","tool_use_id":"u","cwd":"` + drive + `/w","tool_name":"` + tool + `","tool_input":` + input + `}`
	}
	get := func(agent, os, raw string) *Event {
		m := machine{os: os, home: "/home/dev", resolve: func(p string) string { return p }}
		e, err := parse(agent, []byte(raw), m)
		require.NoError(t, err)
		e.follow(m)
		return e
	}
	shell := func(agent, os, tool string) toolrule.Shell {
		return get(agent, os, event(tool, `{"command":"x"}`)).Calls[0].Shell
	}
	assert.Equal(t, toolrule.POSIX, shell(ClaudeCode, "windows", "Bash"))
	assert.Equal(t, toolrule.PowerShell, shell(ClaudeCode, "windows", "PowerShell"))
	assert.Equal(t, toolrule.POSIX, shell(ClaudeCode, "darwin", "Monitor"))
	assert.Empty(t, shell(ClaudeCode, "windows", "Monitor"))
	assert.Empty(t, shell(Codex, "windows", "Bash"), "Codex calls PowerShell Bash")
	assert.Empty(t, shell(Codex, "linux", "Bash"))
	assert.Empty(t, shell(GrokBuild, "windows", "run_terminal_command"))
	grok := strings.Replace(event("Bash", `{"command":"x"}`), "{", `{"hookEventName":"pre_tool_use",`, 1)
	assert.Empty(t, get(ClaudeCode, "windows", grok).Calls[0].Shell, "grok also runs hooks for Claude Code")

	e := get(ClaudeCode, "linux", event("Bash", `{"command":"one","Command":"two","COMMAND":"three"}`))
	assert.Equal(t, "one", e.Calls[0].Command)
	for _, input := range []string{`{}`, `{"command":7}`, `{"Command":"x"}`, `null`, `"x"`} {
		e = get(ClaudeCode, "linux", event("Bash", input))
		assert.Equal(t, permission.Shell, e.Kind, input)
		assert.Equal(t, toolrule.NotEvaluable, e.Gap, input)
		assert.Empty(t, e.Calls, input)
	}
	assert.Empty(t, get(ClaudeCode, "linux", event("Monitor", `{"ws":{"url":"wss://x"}}`)).Kind)

	patch := `{"command":"*** Begin Patch\n*** Update File: a.txt\n*** Move to: b.txt\n@@\n-x\n+*** Add File: no.txt\n*** Delete File: /etc/c\n*** End Patch"}`
	var paths []string
	for _, c := range get(Codex, "linux", event("apply_patch", patch)).Calls {
		assert.Equal(t, permission.Write, c.Kind)
		paths = append(paths, c.Path)
	}
	assert.Equal(t, []string{"a.txt", "b.txt", "/etc/c"}, paths)
	assert.Equal(t, toolrule.NotEvaluable, get(Codex, "linux", event("apply_patch", `{"command":"x"}`)).Gap)

	e = get(Codex, "linux", strings.Replace(event("apply_patch", patch), "{", `{"tool_target_is_remote":true,`, 1))
	assert.Equal(t, GapUnresolved, e.Gap)
	assert.Equal(t, filepath.FromSlash(drive+"/w/a.png"), get(Codex, "linux", event("view_image", `{"path":"a.png"}`)).Calls[0].ResolvedPath)

	names := func(tool string) (out []string) {
		for _, c := range get(Codex, "linux", event(tool, `{"server":"jira"}`)).Calls {
			out = append(out, c.Server+"/"+c.Tool)
		}
		return out
	}
	assert.Equal(t, []string{"a/b__c", "a__b/c"}, names("mcp__a__b__c"), "it can be either")
	assert.Equal(t, []string{"jira/read_mcp_resource"}, names("read_mcp_resource"))
	assert.Equal(t, []string{"jira_mcp/x"}, names("mcp__jira_mcp__x"), "the input does not name the server")
	assert.Empty(t, names("webrun"))
	e = get(ClaudeCode, "linux", strings.Replace(event("mcp__a_b__c__d", `{}`), "{", `{"mcp_server":{"name":"a b__c"},`, 1))
	assert.Equal(t, []toolrule.Call{{Kind: permission.MCP, Server: "a b__c", Tool: "d", Cwd: drive + "/w", Home: "/home/dev", OS: "linux"}}, e.Calls)
	e = get(ClaudeCode, "linux", strings.Replace(event("mcp__sér__ü__d", `{}`), "{", `{"mcp_server":{"name":"sér__ü"},`, 1))
	require.Len(t, e.Calls, 1, "a name with letters of several bytes")
	assert.Equal(t, []string{"sér__ü", "d"}, []string{e.Calls[0].Server, e.Calls[0].Tool})
}

// TestServerNames: grok's names have no prefix, and a name can be one of several
// servers.
func TestServerNames(t *testing.T) {
	grok := func(tool string) string {
		return strings.ReplaceAll(payload(t, GrokBuild, "PreToolUse", "probe__echo"), "probe__echo", tool)
	}
	w := newWorld(t, GrokBuild)
	w.seed()
	w.lists([]string{"jira"}, nil)
	assert.Empty(t, w.check(grok("jira__echo")).Outcome)
	for _, server := range []string{"other", "mcp"} {
		r := w.check(grok(server + "__echo"))
		assert.Equal(t, toolrule.Deny, r.Outcome, server)
		assert.Equal(t, server, r.Decision.MCPServer)
		assert.Empty(t, r.Decision.Gap)
	}
	r := w.check(grok("jira__a__b"))
	assert.Equal(t, toolrule.Deny, r.Outcome)
	assert.Contains(t, r.Reason, "does not say clearly which MCP server")
	assert.Contains(t, r.Reason, ": jira, jira__a.")
	assert.Equal(t, []string{GapServer, MCPRule, "jira__a"}, []string{r.Decision.Gap, r.Decision.RuleID, r.Decision.MCPServer})
	w.lists([]string{"jira", "jira__a"}, nil)
	assert.Empty(t, w.check(grok("jira__a__b")).Outcome)
	w.lists(nil, []string{"mcp"})
	assert.Equal(t, toolrule.Deny, w.check(grok("mcp__a__x")).Outcome)
}

// TestDelete: the desktop app has a tool of its own to delete a file.
func TestDelete(t *testing.T) {
	w := newWorld(t, GrokBuild)
	w.here()
	w.seed()
	w.rules(closed(deny("src", "write:"+drive+"/w/src/**")))
	event := func(input string) string {
		return `{"hook_event_name":"preToolUse","conversation_id":"c","tool_name":"Delete","tool_input":` + input + `,"cwd":"` + drive + `/w"}`
	}
	assert.Equal(t, "src", w.check(event(`{"file_path":"`+drive+`/w/src/a"}`)).Decision.RuleID)
	assert.Empty(t, w.check(event(`{"file_path":"`+drive+`/w/a"}`)).Outcome)
	r := w.check(event(`{"other":"` + drive + `/w/src/a"}`))
	assert.Equal(t, toolrule.Deny, r.Outcome)
	assert.Equal(t, toolrule.NotEvaluable, r.Decision.Gap)
}

// TestSeveral: a call that does several things needs each of them allowed.
func TestSeveral(t *testing.T) {
	w := newWorld(t, Codex)
	w.here()
	w.seed()
	w.rules(with(toolrule.Allow, deny("src", "write:src/**")), deny("env", "write:**/.env"))
	check := func(files ...string) Result {
		patch := "*** Begin Patch"
		for _, f := range files {
			patch += `\n*** Add File: ` + f + `\n+x`
		}
		return w.check(payload(t, Codex, "PreToolUse", "apply_patch", `*** Begin Patch\n*** Add File: `+recordedDir()+`/made.txt\n+hello`, patch))
	}
	assert.Equal(t, toolrule.Allow, check("src/a", "src/b").Outcome)
	assert.Empty(t, check("src/a", "b").Outcome)
	assert.Empty(t, check("b", "src/a").Outcome)
	r := check("src/a", "b", "x/.env")
	assert.Equal(t, toolrule.Deny, r.Outcome)
	assert.Equal(t, "env", r.Decision.RuleID)
}

func TestTruncated(t *testing.T) {
	w := newWorld(t, GrokBuild)
	w.seed()
	cut := func(command string) Result {
		return w.check(strings.Replace(shellEvent(t, GrokBuild, command), `"toolInputTruncated":false`, `"toolInputTruncated":true`, 1))
	}
	w.rules(with(toolrule.Allow, deny("ls", "shell:ls *")), deny("push", "shell:git push *"))
	r := cut("ls x")
	assert.Empty(t, r.Outcome)
	assert.Equal(t, GapTruncated, r.Decision.Gap)
	assert.Equal(t, toolrule.Deny, cut("git push x").Outcome)
	w.rules(with(toolrule.Allow, deny("ls", "shell:ls *")), closed(deny("push", "shell:git push *")))
	assert.Equal(t, toolrule.Deny, cut("ls x").Outcome)
	w.rules(closed(deny("env", "read:.env")))
	assert.Empty(t, cut("ls x").Outcome, "the rule is about another kind of tool")
}

func TestPaths(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	work, out := filepath.Join(root, "work"), filepath.Join(root, "out")
	require.NoError(t, os.MkdirAll(filepath.Join(work, "src"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(out, "deep"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(out, "file"), nil, 0o600))
	for link, to := range map[string]string{"src/link": out, "src/file": filepath.Join(out, "file"), "src/dangling": filepath.Join(out, "none"), "src/deep": filepath.Join(out, "deep")} {
		if err := os.Symlink(to, filepath.Join(work, link)); err != nil {
			t.Skip("no symbolic links here:", err)
		}
	}
	m := machine{resolve: resolve}
	for p, want := range map[string]string{
		"src/a": work + "/src/a", "src/new/deeper/a": work + "/src/new/deeper/a", "src/link/a": out + "/a", "src/link/new/a": out + "/new/a",
		"src/file": out + "/file", "src/dangling": "", "src/dangling/x": "", "src/../src/a": work + "/src/a", "src/deep/../a": "", "~/a": "",
		out + "/deep": out + "/deep", "../out/file": out + "/file",
	} {
		assert.Equal(t, filepath.FromSlash(want), m.target(toolrule.Call{Path: p, Cwd: work}), p)
	}
	assert.Empty(t, m.target(toolrule.Call{Path: "a"}), "relative to a directory that is not known")

	d := decider{work: work, tools: writes}
	d.each(t, func(check func(string) (toolrule.Outcome, string), rules func(...toolrule.Rule), name string) {
		rules(with(toolrule.Allow, deny("src", "write:src/**")))
		for p, want := range map[string][2]string{"src/a": {"allow", ""}, "src/link/a": {"", ""}, "src/dangling": {"", GapUnresolved}, work + "/src/a": {"allow", ""}} {
			outcome, gap := check(p)
			assert.Equal(t, want, [2]string{string(outcome), gap}, "%s %s", name, p)
		}
		rules(deny("out", "write:"+filepath.ToSlash(out)+"/**"))
		outcome, _ := check("src/link/a")
		assert.Equal(t, toolrule.Deny, outcome, name)
		rules(closed(deny("out", "write:"+filepath.ToSlash(out)+"/**")))
		outcome, gap := check("src/dangling")
		assert.Equal(t, toolrule.Deny, outcome, name)
		assert.Equal(t, GapUnresolved, gap, name)
	})
}

// Looking at a path that is not on a drive can sign in to a server, so its text
// decides alone. This holds for the file and for the folders of the event.
func TestPaths_NotOpened(t *testing.T) {
	raw, err := os.ReadFile("../../../../pkg/agentpolicy/toolrule/testdata/windows_paths.json")
	require.NoError(t, err)
	var places map[string][]string
	require.NoError(t, json.Unmarshal(raw, &places))
	var looked []string
	m := machine{os: "windows", home: `C:\Users\dev`, resolve: func(p string) string { looked = append(looked, p); return "" }}
	refused := slices.Concat(places["on_share"], places["elsewhere"], places["partly"])
	require.Greater(t, len(refused), 50)
	for _, p := range refused {
		for _, form := range []string{p, strings.ReplaceAll(p, `\`, "/")} {
			assert.Empty(t, m.target(toolrule.Call{Path: form, Cwd: `C:\w`}))
			assert.Empty(t, m.target(toolrule.Call{Path: `a\b`, Cwd: form}))
			dir := m.directory(form)
			assert.True(t, dir == "" || dir == toolrule.Unresolved, "%q", dir)
			assert.Empty(t, looked, "%q", form)
			if runtime.GOOS == "windows" {
				assert.Empty(t, resolve(form), "%q", form)
			}
		}
	}
	if runtime.GOOS == "windows" {
		for _, p := range places["relative"] {
			if p[0] != '~' {
				m.target(toolrule.Call{Path: p, Cwd: `C:\w`})
				assert.NotEmpty(t, looked, "%q", p)
				looked = nil
			}
		}
	}
}

// decider asks about paths in the events of the clients that send a relative
// path, and of those that do not.
type decider struct {
	work  string
	tools map[string][2]string // by agent: the tool, and its path in the recording
}

var (
	writes = map[string][2]string{ClaudeCode: {"Write", "/probe/work/made.txt"}, Codex: {"apply_patch", "/probe/work/made.txt"}, GrokBuild: {"write", "made.txt"}}
	reads  = map[string][2]string{ClaudeCode: {"Read", "/probe/work/notes.txt"}, GrokBuild: {"read_file", "notes.txt"}}
)

func (d decider) each(t *testing.T, run func(check func(path string) (toolrule.Outcome, string), rules func(...toolrule.Rule), name string)) {
	for agent, tool := range d.tools {
		file := tool[1]
		if strings.HasPrefix(file, "/") {
			file = drive + file
		}
		event := payload(t, agent, "PreToolUse", tool[0], file, "PATH", recordedDir(), filepath.ToSlash(d.work))
		for form, spell := range map[string]func(string) string{"slashes": filepath.ToSlash, "backslashes": filepath.FromSlash} {
			w, name := newWorld(t, agent), agent+" "+tool[0]+" with "+form
			w.options = func(o *Options) { o.machine.resolve, o.machine.os = resolve, hostOS }
			w.seed()
			run(func(p string) (toolrule.Outcome, string) {
				quoted, err := json.Marshal(spell(p))
				require.NoError(t, err)
				r := w.check(strings.ReplaceAll(event, "PATH", strings.Trim(string(quoted), `"`)))
				if !assert.NotNil(t, r.Decision, "%s %s: %s", name, p, r.Outcome) {
					return r.Outcome, "no decision"
				}
				return r.Outcome, r.Decision.Gap
			}, w.rules, name)
		}
	}
}

// TestJunctions: any user of Windows can make a junction, a symbolic link needs
// a right.
func TestJunctions(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("only on Windows")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	work, out := filepath.Join(root, "work"), filepath.Join(root, "out")
	require.NoError(t, os.MkdirAll(filepath.Join(work, "src"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(out, "deep"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(out, "deep", "file"), nil, 0o600))
	links := [][2]string{{"src/j", out}, {"src/deep", filepath.Join(out, "deep")}, {"again", filepath.Join(work, "src", "j")},
		{"src/none", filepath.Join(out, "none")}, {"src/self", filepath.Join(work, "src", "self")}}
	// HOOK_TEST_DRIVE is an empty folder on another drive, if there is one.
	other := os.Getenv("HOOK_TEST_DRIVE")
	if other != "" {
		require.NoError(t, os.WriteFile(filepath.Join(other, "file"), nil, 0o600))
		t.Cleanup(func() { assert.NoError(t, os.Remove(filepath.Join(other, "file"))) })
		links = append(links, [2]string{"src/other", other})
	}
	for _, l := range links {
		b, err := exec.Command("cmd", "/c", "mklink", "/J", filepath.Join(work, l[0]), l[1]).CombinedOutput()
		require.NoError(t, err, "%s: %s", l[0], b)
	}
	// A drive that is the folder out.
	drive := ""
	for c := 'Z'; c > 'D' && drive == ""; c-- {
		if _, err := os.Stat(string(c) + `:\`); errors.Is(err, os.ErrNotExist) {
			drive = string(c) + ":"
		}
	}
	require.NotEmpty(t, drive)
	b, err := exec.Command("subst", drive, out).CombinedOutput()
	require.NoError(t, err, "%s", b)
	t.Cleanup(func() { assert.NoError(t, exec.Command("subst", drive, "/D").Run()) })
	m := machine{resolve: resolve}
	for p, want := range map[string]string{
		"src/a": work + "/src/a", "src/j": out, "src/j/a": out + "/a", "src/j/new/a": out + "/new/a", "src/j/deep/file": out + "/deep/file",
		"again/deep/file": out + "/deep/file", "src/deep/file": out + "/deep/file", work + "/src/j/a": out + "/a",
		"src/none": "", "src/none/a": "", "src/self/a": "", "src/deep/../a": "", "src/../src/j/a": out + "/a",
	} {
		assert.Equal(t, filepath.FromSlash(want), m.target(toolrule.Call{Path: p, Cwd: work}), p)
	}
	share := `\\localhost\` + strings.Replace(out, ":", "$", 1)
	for p, want := range map[string]string{
		drive + "/deep/file": out + "/deep/file", drive + "/new": out + "/new", drive + "/": out, strings.ToLower(drive) + "/a": out + "/a", drive + "a": "",
		`\\?\` + work + `\src\j\a`: out + "/a", `\\.\` + work + `\src\j\a`: out + "/a", `\\?\GLOBALROOT\x`: "", share + `\deep`: "", `\\?\UNC` + share[1:]: "",
		`\Windows`: "", "/Windows": "",
	} {
		assert.Equal(t, filepath.FromSlash(want), m.target(toolrule.Call{Path: p, Cwd: work}), p)
	}
	assert.Equal(t, filepath.Join(out, "a"), m.target(toolrule.Call{Path: "a", Cwd: drive + `\`}), "a working directory on that drive")
	if other != "" {
		assert.Equal(t, filepath.Join(other, "file"), m.target(toolrule.Call{Path: "src/other/file", Cwd: work}))
		assert.Equal(t, filepath.Join(other, "new"), m.target(toolrule.Call{Path: "src/other/new", Cwd: work}))
	}
	long := strings.Repeat("n", 100)
	require.NoError(t, os.MkdirAll(filepath.Join(out, long, long, long), 0o700))
	assert.Equal(t, filepath.Join(out, long, long, long, "a"), m.target(toolrule.Call{Path: filepath.Join("src", "j", long, long, long, "a"), Cwd: work}), "a long path")
	// The short name of a folder, where the drive has them.
	if b, err := exec.Command("cmd", "/c", "for", "%i", "in", "("+filepath.Join(out, long)+")", "do", "@echo", "%~si").Output(); err == nil {
		short := strings.TrimSpace(string(b))
		t.Log("short name:", short)
		if short != "" {
			assert.Equal(t, filepath.Join(out, long, "a"), m.target(toolrule.Call{Path: filepath.Join(short, "a"), Cwd: work}), short)
		}
	}
	for _, p := range []string{share, `C:\Users\Public`, `C:\Documents and Settings`, drive + `\deep`, filepath.Join(work, "NUL")} {
		to, err := follow(p)
		t.Log("Windows names", p, "as", to, err)
	}
	for kind, tools := range map[string]map[string][2]string{"write": writes, "read": reads} {
		decider{work: work, tools: tools}.each(t, func(check func(string) (toolrule.Outcome, string), rules func(...toolrule.Rule), name string) {
			rule := deny("out", kind+":"+filepath.ToSlash(out)+"/deep/**")
			for _, p := range []string{out + "/deep/file", "src/j/deep/file", "again/deep/file", "src/deep/file", "src/deep/new", drive + "/deep/file"} {
				rules(rule)
				outcome, gap := check(p)
				assert.Equal(t, toolrule.Deny, outcome, "%s %s", name, p)
				assert.Empty(t, gap, "%s %s", name, p)
				rules(with(toolrule.Allow, deny("src", kind+":src/**")))
				outcome, _ = check(p)
				assert.Empty(t, outcome, "%s %s: it is not in src", name, p)
			}
			for p, want := range map[string]string{"src/none/a": GapUnresolved, "src/self/a": GapUnresolved, share + `\deep\file`: toolrule.NotEvaluable} {
				rules(rule)
				outcome, gap := check(p)
				assert.Empty(t, outcome, "%s %s", name, p)
				assert.Equal(t, want, gap, "%s %s", name, p)
				rules(closed(rule))
				outcome, _ = check(p)
				assert.Equal(t, toolrule.Deny, outcome, "%s %s", name, p)
			}
		})
	}
}

// TestSlowShare: a folder leads to a server that does not answer. What counts is
// when the process has ended, since a client waits for that. HOOK_TEST_SHARE is a
// share on such a server, which a link to it does not ask. HOOK_TEST_MAPPED is a
// drive that is one. Making the link needs a right.
func TestSlowShare(t *testing.T) {
	share, seed := os.Getenv("HOOK_TEST_SHARE"), os.Getenv("HOOK_TEST_SEED")
	if share == "" {
		t.Skip("HOOK_TEST_SHARE is not set")
	}
	if seed != "" {
		started := time.Now()
		r := Check(Options{Agent: ClaudeCode, In: os.Stdin, SeedPath: seed, Now: time.Now, Deadline: started.Add(Budget),
			Cache: func(string) Cache { return Cache{Dir: os.Getenv("HOOK_TEST_CACHE")} }})
		if r.Decision != nil {
			os.Stdout.WriteString(string(r.Outcome) + " " + r.Decision.Gap + " after " + time.Since(started).String() + "\n")
		}
		os.Exit(0)
	}
	w := newWorld(t, ClaudeCode)
	w.now = time.Now()
	w.seed()
	w.rules(closed(deny("env", "read:**/.env")))
	work := t.TempDir()
	b, err := exec.Command("cmd", "/c", "mklink", "/D", filepath.Join(work, "link"), share).CombinedOutput()
	require.NoError(t, err, "%s", b)
	paths := []string{filepath.Join(work, "link", "a"), filepath.Join(work, "link", "deep", "a")}
	mapped := os.Getenv("HOOK_TEST_MAPPED")
	if mapped != "" {
		paths = append(paths, mapped+`\a`, mapped+`\deep\a`)
	}
	for _, p := range paths {
		cmd := exec.Command(os.Args[0], "-test.run=TestSlowShare$")
		cmd.Env = append(os.Environ(), "HOOK_TEST_SEED="+w.seedPath(), "HOOK_TEST_CACHE="+w.cache().Dir)
		cmd.Stdin = strings.NewReader(payload(t, ClaudeCode, "PreToolUse", "Read", recordedDir()+"/notes.txt", filepath.ToSlash(p), recordedDir(), filepath.ToSlash(work)))
		started := time.Now()
		out, err := cmd.CombinedOutput()
		took := time.Since(started)
		require.NoError(t, err, "%s", out)
		t.Logf("%s: %s; the process ended after %s, the hook has %s", p, strings.TrimSpace(string(out)), took, Budget)
		assert.Contains(t, string(out), "deny ")
		assert.Less(t, took, Budget+time.Second)
		if mapped == "" || !strings.HasPrefix(p, mapped) {
			assert.Contains(t, string(out), GapUnresolved+" ", "the server is not asked")
			assert.Less(t, took, time.Second)
		}
	}
}

// TestSearch: a search in a folder reads files that the call does not name.
func TestSearch(t *testing.T) {
	w := newWorld(t, ClaudeCode)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".env"), nil, 0o600))
	dir = filepath.ToSlash(dir)
	w.here()
	w.seed()
	check := func(input string) [2]string {
		r := w.check(`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"` + dir + `","tool_name":"Grep","tool_input":` + input + `}`)
		return [2]string{string(r.Outcome), r.Decision.Gap}
	}
	w.rules(with(toolrule.Allow, deny("all", "read:**")))
	assert.Equal(t, [2]string{"allow", ""}, check(`{"pattern":"x","path":"`+dir+`/.env"}`))
	assert.Equal(t, [2]string{"", GapFolder}, check(`{"pattern":"x"}`))
	w.rules(deny("env", "read:**/.env"))
	assert.Equal(t, [2]string{"deny", ""}, check(`{"pattern":"x","path":"`+dir+`/.env"}`))
	assert.Equal(t, [2]string{"", GapFolder}, check(`{"pattern":"x"}`))
	w.rules(closed(deny("env", "read:**/.env")))
	assert.Equal(t, [2]string{"deny", GapFolder}, check(`{"pattern":"x"}`))
	_, out, _ := w.answered(w.check(`{"hook_event_name":"PreToolUse","tool_name":"Grep","tool_input":{},"cwd":"` + dir + `"}`))
	assert.Contains(t, out, uncheckedFolder)
	assert.Equal(t, [2]string{"deny", ""}, check(`{"pattern":"x","path":"`+dir+`/.env"}`))
	w.rules()
	assert.Equal(t, [2]string{"", ""}, check(`{"pattern":"x"}`), "there is nothing to decide")
}
