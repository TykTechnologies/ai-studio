// Package toolcall says what a tool call of a coding agent does, in the terms of
// package toolrule. The hook on the developer's machine and the replay in AI
// Studio both use it, so that they agree.
package toolcall

import (
	"encoding/json"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The agents that have a hook, as in their /x/{agent} paths.
const (
	ClaudeCode = "claude-code"
	Codex      = "codex"
	GrokBuild  = "grok-build"
)

// Call is a tool call as an agent names it.
type Call struct {
	// Agent is one of the agents above, and Name the tool.
	Agent, Name string
	Input       Fields
	// Server is the tool's MCP server, if the client says it.
	Server string
	// Grok: the names are those of Grok Build. It also runs hooks that are set up
	// for another agent.
	Grok bool
}

// Effect is what a tool call does.
type Effect struct {
	// Kind is "" if no rule can be about the call.
	Kind permission.Kind
	// Calls are what it does. All of them have to be allowed.
	Calls []toolrule.Call
	// Gap is why Calls may lack something, "" for no reason.
	Gap string
	// Folder: the tool shows the content of the files in a folder, if Calls name one.
	Folder bool
}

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

// ReadsResources reports whether a tool reads the resources of an MCP server.
func ReadsResources(name string) bool { return slices.Contains(resourceTools, name) }

// Fields is a JSON object. Unlike a struct, it tells "command" from "Command".
type Fields map[string]json.RawMessage

// Text is the first of the names that has a text, "" for none.
func (f Fields) Text(names ...string) string {
	for _, name := range names {
		var s string
		if json.Unmarshal(f[name], &s) == nil && s != "" {
			return s
		}
	}
	return ""
}

// Object is the first of the names that has an object, nil for none.
func (f Fields) Object(names ...string) Fields {
	for _, name := range names {
		var out Fields
		if json.Unmarshal(f[name], &out) == nil && out != nil {
			return out
		}
	}
	return nil
}

// Read says what c does. base has what is the same for all of Calls.
func (c Call) Read(base toolrule.Call) (e Effect) {
	if t, ok := tools[c.Name]; ok {
		if _, socket := c.Input["ws"]; c.Name == "Monitor" && socket && c.Input["command"] == nil {
			return e // it runs nothing
		}
		e.Kind = t.kind
		if t.kind == permission.Shell {
			base.Shell = shellOf(c.Agent, c.Name, base.OS, c.Grok)
		}
		e.known(t, c.Name, c.Input, base)
	} else if ReadsResources(c.Name) {
		if server := c.Input.Text("server"); server != "" { // else it lists those of all servers
			e.mcp(base, [][2]string{{server, c.Name}})
		}
	} else {
		e.mcp(base, mcpNames(c.Name, c.Server, c.Grok))
	}
	return e
}

// MCP is the effect of a call of an MCP server's tool.
func MCP(base toolrule.Call, server, tool string) (e Effect) {
	e.mcp(base, [][2]string{{server, tool}})
	return e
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

func (e *Effect) known(t tool, name string, input Fields, base toolrule.Call) {
	text := input.Text(t.field)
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
	e.Folder = t.folder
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

func (e *Effect) mcp(base toolrule.Call, names [][2]string) {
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
func mcpNames(name, server string, grok bool) (out [][2]string) {
	rest := name
	if !grok {
		var ok bool
		if rest, ok = strings.CutPrefix(name, "mcp__"); !ok {
			return nil
		}
	}
	if server != "" {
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
