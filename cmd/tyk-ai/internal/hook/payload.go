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
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolcall"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The agents that have a hook, as in their /x/{agent} paths.
const (
	ClaudeCode = toolcall.ClaudeCode
	Codex      = toolcall.Codex
	GrokBuild  = toolcall.GrokBuild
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
	// remote: the files are not on this machine. folder: see toolcall.Effect.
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
	var in toolcall.Fields
	if json.Unmarshal(raw, &in) != nil || in == nil {
		return nil, errPayload
	}
	e := &Event{Session: in.Text("session_id", "sessionId", "conversation_id"), ToolUse: in.Text("tool_use_id", "toolUseId"),
		Turn: in.Text("prompt_id", "turn_id")} // of Claude Code, of Codex
	cwd := in.Text("cwd")
	if cwd == "" {
		var roots []string
		if json.Unmarshal(in["workspace_roots"], &roots) == nil && len(roots) == 1 {
			cwd = roots[0]
		}
	}
	e.Cwd = cwd
	base := toolrule.Call{Cwd: cwd, Home: m.home, OS: m.os}
	name, input := in.Text("tool_name", "toolName"), in.Object("tool_input", "toolInput")
	switch in.Text("hook_event_name") {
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
		e.does(toolcall.MCP(base, in.Text("mcp_server_name"), name))
		if in.Text("mcp_server_name") == "" {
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
	e.does(toolcall.Call{Agent: agent, Name: name, Input: input, Server: in.Object("mcp_server").Text("name"), Grok: grok}.Read(base))
	e.remote = string(in["tool_target_is_remote"]) == "true" // Codex
	if string(in["toolInputTruncated"]) == "true" && e.Kind != "" {
		e.Gap = GapTruncated
	}
	return e, nil
}

func (e *Event) does(what toolcall.Effect) {
	e.Kind, e.Calls, e.Gap, e.folder = what.Kind, what.Calls, what.Gap, what.Folder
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
