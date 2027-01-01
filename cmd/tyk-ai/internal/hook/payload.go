package hook

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The agents that have a hook, as in their /x/{agent} paths.
const (
	ClaudeCode = "claude-code"
	Codex      = "codex"
	GrokBuild  = "grok-build"
)

// Agents are all of them.
var Agents = []string{ClaudeCode, Codex, GrokBuild}

// AgentType is the agent's id in the agent type catalog.
func AgentType(agent string) string { return strings.ReplaceAll(agent, "-", "_") }

// form is how a client talks to its hooks.
type form int

const (
	// terminal is that of Claude Code, Codex and the grok command.
	terminal form = iota
	// desktop is that of Grok Build's desktop app, with an event for each kind
	// of tool that can also ask.
	desktop
	// desktopTool is that of its events for any tool and for reading a file,
	// which cannot ask.
	desktopTool
)

// Event is what a client tells its hook.
type Event struct {
	// SessionStart: a session starts or goes on.
	SessionStart bool
	// unknown: the hook does not know this event, so it has checked nothing.
	unknown bool
	// Session and ToolUse are the client's ids, "" if it says none.
	Session, ToolUse string
	// Turn is the client's id of the turn, or of the prompt that started it, ""
	// if it says none.
	Turn string
	// Cwd is the folder that the session is in, "" if the client does not say.
	Cwd string
	// Kind is "" if no rule can be about the event.
	Kind permission.Kind
	// Calls are what the tool call does. All of them have to be allowed.
	Calls []toolrule.Call
	// Gap is why Calls may lack something, "" for no reason.
	Gap string

	form form
	// remote: the files are not on this machine. folder: see tool.
	remote, folder bool
	// decided is the one of Calls that the decision is about.
	decided int
}

// The reasons why the rules could not decide that are the hook's own. Those of
// package toolrule are the others.
const (
	GapTruncated  = "input_truncated"    // the client cut the tool's input
	GapUnresolved = "path_unresolved"    // where a path leads is not known
	GapFolder     = "folder_search"      // the call does not say which files it reads
	GapServer     = "mcp_server_unclear" // the tool's name can be one of several MCP servers
	GapDeadline   = "deadline"
	GapError      = "hook_error"
)

// tool is how a client's tool names what it works on.
type tool struct {
	kind  permission.Kind
	field string // of its input
	// folder: field can be a folder, or be left out for the current one, and
	// the tool shows the content of the files in it.
	folder bool
}

// tools are those that rules are about, of all clients: grok also runs hooks
// that are set up for Claude Code. The rest have no kind.
var tools = map[string]tool{
	// Claude Code. Codex calls its shell Bash too.
	"Bash": {kind: permission.Shell, field: "command"}, "PowerShell": {kind: permission.Shell, field: "command"},
	"Monitor": {kind: permission.Shell, field: "command"},
	"Read":    {kind: permission.Read, field: "file_path"},
	"Grep":    {kind: permission.Read, field: "path", folder: true},
	"Write":   {kind: permission.Write, field: "file_path"}, "Edit": {kind: permission.Write, field: "file_path"},
	"MultiEdit": {kind: permission.Write, field: "file_path"}, "NotebookEdit": {kind: permission.Write, field: "notebook_path"},
	// Codex.
	patchTool:    {kind: permission.Write, field: "command"},
	"view_image": {kind: permission.Read, field: "path"},
	// Grok Build, terminal.
	"run_terminal_command": {kind: permission.Shell, field: "command"}, "monitor": {kind: permission.Shell, field: "command"},
	"read_file": {kind: permission.Read, field: "target_file"},
	"grep":      {kind: permission.Read, field: "path", folder: true},
	"write":     {kind: permission.Write, field: "file_path"}, "search_replace": {kind: permission.Write, field: "file_path"},
	// Grok Build, desktop app.
	"Shell": {kind: permission.Shell, field: "command"}, "Delete": {kind: permission.Write, field: "file_path"},
}

const patchTool = "apply_patch"

// resourceTools are Claude Code's and Codex's tools for the resources of an MCP
// server, which their input names.
var resourceTools = []string{"ReadMcpResourceTool", "ListMcpResourcesTool", "read_mcp_resource", "list_mcp_resources", "list_mcp_resource_templates"}

// fields is a JSON object. Unlike a struct, it tells "command" from "Command".
type fields map[string]json.RawMessage

func (f fields) text(names ...string) string {
	for _, name := range names {
		var s string
		if json.Unmarshal(f[name], &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

func (f fields) object(names ...string) fields {
	for _, name := range names {
		var out fields
		if json.Unmarshal(f[name], &out) == nil && out != nil {
			return out
		}
	}
	return nil
}

// machine is what an event does not say.
type machine struct {
	os, home string
	// resolve is the path without links, "" if it cannot be told.
	resolve func(path string) string
}

func thisMachine() machine {
	home, _ := os.UserHomeDir()
	return machine{os: runtime.GOOS, home: home, resolve: resolve}
}

var errPayload = errors.New("the agent's message to the hook cannot be read")

// ReadEvent reads an event of agent, for a hook that decides nothing. It returns
// by the deadline.
func ReadEvent(agent string, in io.Reader, deadline time.Time) (*Event, error) {
	type read struct {
		e   *Event
		err error
	}
	done := make(chan read, 1)
	go func() {
		e, err := readEvent(agent, in, thisMachine())
		done <- read{e, err}
	}()
	late := time.NewTimer(time.Until(deadline))
	defer late.Stop()
	select {
	case r := <-done:
		return r.e, r.err
	case <-late.C:
		return nil, errPayload
	}
}

func readEvent(agent string, in io.Reader, m machine) (*Event, error) {
	raw, err := io.ReadAll(io.LimitReader(in, maxPayload+1))
	if err != nil || len(raw) > maxPayload {
		return nil, errPayload
	}
	return parse(agent, raw, m)
}

// parse reads an event of agent. It does not look at any file: where the paths
// lead is for follow.
func parse(agent string, raw []byte, m machine) (*Event, error) {
	var in fields
	if json.Unmarshal(raw, &in) != nil || in == nil {
		return nil, errPayload
	}
	e := &Event{Session: in.text("session_id", "sessionId", "conversation_id"), ToolUse: in.text("tool_use_id", "toolUseId"),
		Turn: in.text("prompt_id", "turn_id")} // of Claude Code, of Codex
	cwd := in.text("cwd")
	if cwd == "" {
		var roots []string
		if json.Unmarshal(in["workspace_roots"], &roots) == nil && len(roots) == 1 {
			cwd = roots[0]
		}
	}
	e.Cwd = cwd
	base := toolrule.Call{Cwd: cwd, Home: m.home, OS: m.os}
	name, input := in.text("tool_name", "toolName"), in.object("tool_input", "toolInput")
	switch in.text("hook_event_name") {
	case "":
		return nil, errPayload
	case "SessionStart":
		e.SessionStart = true
		return e, nil
	case "sessionStart":
		e.SessionStart, e.form = true, desktop
		return e, nil
	case "PreToolUse":
	case "preToolUse":
		e.form = desktopTool
	case "beforeShellExecution":
		e.form, name, input = desktop, "Shell", in
	case "beforeReadFile":
		// Its answer can only be allow or deny.
		e.form, name, input = desktopTool, "Read", in
	case "beforeMCPExecution":
		e.form = desktop
		e.mcp(base, [][2]string{{in.text("mcp_server_name"), name}})
		if in.text("mcp_server_name") == "" {
			e.Gap = toolrule.NotEvaluable // a rule may be about this server
		}
		return e, nil
	default:
		e.unknown = true
		return e, nil
	}
	if name == "" {
		return nil, errPayload
	}
	_, grok := in["hookEventName"]
	if t, ok := tools[name]; ok {
		if _, socket := input["ws"]; name == "Monitor" && socket && input["command"] == nil {
			return e, nil // it runs nothing
		}
		e.Kind = t.kind
		if t.kind == permission.Shell {
			base.Shell = shellOf(agent, name, m.os, grok)
		}
		e.remote = string(in["tool_target_is_remote"]) == "true" // Codex
		e.known(t, name, input, base)
	} else if slices.Contains(resourceTools, name) {
		if server := input.text("server"); server != "" { // else it lists those of all servers
			e.mcp(base, [][2]string{{server, name}})
		}
	} else {
		e.mcp(base, mcpNames(name, in, grok))
	}
	if string(in["toolInputTruncated"]) == "true" && e.Kind != "" {
		e.Gap = GapTruncated
	}
	return e, nil
}

// shellOf is the shell of a tool, where that is certain. Codex and grok do not
// say it: Codex calls its tool Bash also when it is PowerShell.
func shellOf(agent, name, os string, grok bool) toolrule.Shell {
	switch {
	case agent != ClaudeCode || grok:
		return ""
	case name == "PowerShell":
		return toolrule.PowerShell
	case name == "Bash", name == "Monitor" && os != "windows":
		return toolrule.POSIX
	}
	return ""
}

func (e *Event) known(t tool, name string, input fields, base toolrule.Call) {
	text := input.text(t.field)
	if text == "" && t.folder && input[t.field] == nil {
		text = "."
	}
	if text == "" {
		e.Gap = toolrule.NotEvaluable
		return
	}
	if t.kind == permission.Shell {
		base.Kind, base.Command = t.kind, text
		e.Calls = []toolrule.Call{base}
		return
	}
	paths := []string{text}
	if name == patchTool {
		if paths = patchPaths(text); len(paths) == 0 {
			e.Gap = toolrule.NotEvaluable
			return
		}
	}
	for _, p := range paths {
		c := base
		c.Kind, c.Path = t.kind, p
		e.Calls = append(e.Calls, c)
	}
	e.folder = t.folder
}

// follow looks up where the paths of e lead.
func (e *Event) follow(m machine) {
	var cwd, home string // the same for all calls
	for i := range e.Calls {
		c := &e.Calls[i]
		if c.Path == "" {
			continue
		}
		if !e.remote {
			if i == 0 {
				cwd, home = m.directory(c.Cwd), m.directory(c.Home)
			}
			c.ResolvedPath, c.ResolvedCwd, c.ResolvedHome = m.target(*c), cwd, home
		}
		switch {
		case e.Gap != "":
		case e.folder && !isFile(c.ResolvedPath):
			e.Gap = GapFolder
		case c.ResolvedPath == "":
			e.Gap = GapUnresolved
		}
	}
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return path != "" && err == nil && info.Mode().IsRegular()
}

// patchPaths are the files that a patch of Codex changes. It may name more: a
// line that Codex does not take for a file.
func patchPaths(patch string) []string {
	var out []string
	for line := range strings.Lines(patch) {
		line = strings.TrimSpace(line)
		for _, start := range []string{"*** Add File:", "*** Update File:", "*** Delete File:", "*** Move to:"} {
			if p, ok := strings.CutPrefix(line, start); ok && strings.TrimSpace(p) != "" && !slices.Contains(out, strings.TrimSpace(p)) {
				out = append(out, strings.TrimSpace(p))
			}
		}
	}
	return out
}

func (e *Event) mcp(base toolrule.Call, names [][2]string) {
	for _, n := range names {
		c := base
		c.Kind, c.Server, c.Tool = permission.MCP, n[0], n[1]
		e.Kind = permission.MCP
		e.Calls = append(e.Calls, c)
	}
}

// mcpNames are the server and the tool in a tool's name, none if it is not one
// of an MCP server. Two underscores can also be part of a name, so there can
// be several. The names of grok start with the server's, which can be mcp.
func mcpNames(name string, in fields, grok bool) (out [][2]string) {
	rest := name
	if !grok {
		var ok bool
		if rest, ok = strings.CutPrefix(name, "mcp__"); !ok {
			return nil
		}
	}
	if server := in.object("mcp_server").text("name"); server != "" {
		// The tool's name has the server's in the spelling of the agent, which
		// has as many characters.
		r := []rune(rest)
		if n := len([]rune(server)); len(r) > n+2 && string(r[n:n+2]) == "__" {
			return [][2]string{{server, string(r[n+2:])}}
		}
	}
	for i := 1; i+2 < len(rest); i++ {
		if rest[i:i+2] == "__" {
			out = append(out, [2]string{rest[:i], rest[i+2:]})
		}
	}
	return out
}

// target is the file that c.Path leads to, "" if that is not known.
func (m machine) target(c toolrule.Call) string {
	p := c.Path
	if strings.HasPrefix(p, "~") {
		return "" // not every tool takes it for the home directory
	}
	if m.os == "windows" {
		// Where a path leads may only be looked up if its text says that it is on a
		// drive: with any other, looking can sign in to a server.
		place := toolrule.PlaceOnWindows(p)
		if place == toolrule.Relative {
			place = toolrule.PlaceOnWindows(c.Cwd)
		}
		if place != toolrule.OnDrive {
			return ""
		}
	}
	if !filepath.IsAbs(p) {
		if !filepath.IsAbs(c.Cwd) || filepath.VolumeName(p) != "" || os.IsPathSeparator(p[0]) {
			return "" // on Windows also one that says only the drive, or only not which
		}
		// Not with Join, which takes away "link/..".
		p = c.Cwd + string(filepath.Separator) + p
	}
	target := m.resolve(filepath.Clean(p))
	if slices.Contains(strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == filepath.Separator }), "..") && m.resolve(p) != target {
		return "" // it depends on whether the tool looks at the links first
	}
	return target
}

// directory is where dir leads, for the rules that start from it.
func (m machine) directory(dir string) string {
	if !filepath.IsAbs(dir) {
		return "" // the evaluator does not know it either
	}
	return cmp.Or(m.target(toolrule.Call{Path: dir}), toolrule.Unresolved)
}

// resolve follows the links in path, also if the file or some of its folders
// do not exist yet.
func resolve(path string) string {
	if runtime.GOOS == "windows" && toolrule.PlaceOnWindows(path) != toolrule.OnDrive {
		return "" // see target
	}
	rest := ""
	for {
		if target, err := follow(path); err == nil {
			return filepath.Join(target, rest)
		} else if !errors.Is(err, os.ErrNotExist) {
			return ""
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return "" // a link to a file that does not exist yet
		}
		// Not with Dir, which takes away "link/..".
		path = strings.TrimRight(path, "/"+string(filepath.Separator))
		i := strings.LastIndexAny(path, "/"+string(filepath.Separator))
		if i < 0 || path[i+1:] == ".." {
			return ""
		}
		rest = filepath.Join(path[i+1:], rest)
		if path = path[:i]; path == filepath.VolumeName(path) {
			path += string(filepath.Separator)
		}
		if len(path) <= len(filepath.VolumeName(path))+1 {
			if _, err := os.Lstat(path); err != nil {
				return ""
			}
		}
	}
}
