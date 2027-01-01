// Package grokbuild compiles a policy into the settings of Grok Build: the
// hook for tool rules and for lists of MCP servers that are only logged, and
// nothing else.
//
// Grok Build is a desktop app, which was Cursor, and a terminal command, grok.
// Each has its own file and its own events for hooks, and does not run the
// hooks of the other's machine-wide file. What they do with a hook comes from
// the vendor's documentation and from runs of the real clients: the desktop app
// 3.36.19 on macOS, and grok 1.0.122 on Linux and macOS.
package grokbuild

import (
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// AgentType is Grok Build's id in the agent type catalog.
const AgentType = "grok_build"

// Names of the files.
const (
	// HooksFile is the desktop app's. It goes to /etc/cursor on Linux,
	// "/Library/Application Support/Cursor" on macOS and %ProgramData%\Cursor on
	// Windows.
	HooksFile = "hooks.json"
	// RequirementsFile is the terminal's. It goes to /etc/grok on Linux and
	// macOS. grok has no such place on Windows. It does not start with an empty
	// one.
	RequirementsFile = "requirements.toml"
)

// Emitter covers all versions: the desktop app and the terminal have version
// numbers of their own, so that no range fits both.
type Emitter struct{}

var _ emit.Emitter = Emitter{}

func (Emitter) Name() string         { return "grok-build" }
func (Emitter) AgentType() string    { return AgentType }
func (Emitter) Versions() emit.Range { return emit.Range{} }

func (Emitter) Capabilities(d emit.Delivery) map[emit.Field]emit.Capability {
	if d != emit.Machine && d != emit.Served && d != emit.User {
		return nil
	}
	const only = "For Grok Build, AI Studio only installs the hook, for tool rules and for lists of MCP servers that only record."
	caps := map[emit.Field]emit.Capability{}
	for _, f := range emit.Fields() {
		caps[f] = emit.No(only)
	}
	for _, f := range []emit.Field{"permissions.ask", "permissions.deny"} {
		caps[f] = emit.No(only + " Write a tool rule instead.")
	}
	caps["mcp.deny"] = emit.No(only + " Write a tool rule for the server's tools instead.")
	caps[emit.MCPMode] = d.MCPModeHook()
	for _, f := range []emit.Field{"models.allow", "models.deny"} {
		caps[f] = emit.No("The gateway enforces its own model list.")
	}
	caps[emit.ToolRules] = d.OnMachine(emit.Lockable)
	if d == emit.User {
		caps[emit.ToolRules] = emit.No(emit.NoToolHook)
	}
	return caps
}

type settings = map[string]any

// lists: every hook of an event runs.
var lists = map[string]emit.ListMerge{"hooks.*": emit.Union}

// Emit writes one file for the desktop app and, except on Windows, one for the
// terminal, if the policy needs the hook. Studio does not serve Grok Build any
// settings, so that Served delivery is the same as Machine.
func (e Emitter) Emit(in emit.Input, out *emit.Output) error {
	mark := emit.NewMarker(e, in.Delivery, out)
	mark.GatewayNotLocked(in.Policy, "The policy locks the gateway, but AI Studio does not set it for Grok Build: users can send their prompts to another address. Limit the hosts that developer machines can reach.")
	if !mark.Managed() || !in.Policy.NeedsHook() {
		return nil
	}
	windows := in.Platform == "windows"
	closed := emit.FailsClosed(in.Policy)
	out.Add(emit.Document{Name: HooksFile, Settings: desktop(windows, closed), Lists: lists,
		NoSchema: "Grok Build publishes no schema for hooks.json."})
	t := in.Policy.ToolRules
	if !windows {
		s := terminal(closed)
		if t != nil && mark.Locks(t.Section) {
			s["allow_managed_hooks_only"] = true
		}
		out.Add(emit.Document{Name: RequirementsFile, Format: emit.TOML, Settings: s, Lists: lists,
			NoSchema: "Grok Build publishes no schema for requirements.toml."})
	}
	emit.ToolHookWarnings(in, out, without(emit.FailsClosed(in.Policy)), failsClosedLater)
	mark.MCPLogOnly(in.Policy)
	if t != nil {
		mark.Wrote(emit.ToolRules, t.Enforcement)
		warnings(in.Policy, mark.Locks(t.Section), out)
	}
	if m := in.Policy.MCP; m != nil && m.Mode == agentpolicy.ModeLogOnly {
		out.WarnWindows(emit.WarnRequires, emit.MCPMode, "On Windows, the hook records only the calls in the desktop app, which we have not tested there. Calls in the terminal command grok are not recorded.")
	}
	return nil
}

// otherTools are the tools that have no event of their own in the desktop app.
// A call must not reach the hook twice, so it has no others.
const otherTools = "^(Write|Delete|Grep)$"

// desktop is hooks.json. It has the hook at each event at which the app can
// stop a call. The app's setting failClosed is left out: how the app treats the
// calls that the hook has no opinion about is not measured with it.
func desktop(windows, closed bool) settings {
	program := toolrule.ProgramPath("linux") // macOS has the same path
	if windows {
		program = toolrule.ProgramPath("windows")
	}
	entry := func(closed bool, more settings) []any {
		h := settings{"command": DesktopCommand(program, windows, closed), "timeout": emit.ToolHookTimeout}
		for k, v := range more {
			h[k] = v
		}
		return []any{h}
	}
	call := func(matcher string) []any {
		more := settings{}
		if matcher != "" {
			more["matcher"] = matcher
		}
		return entry(closed, more)
	}
	return settings{"version": 1, "hooks": settings{
		"sessionStart":         entry(false, nil),
		"beforeShellExecution": call(""),
		"beforeMCPExecution":   call(""),
		"beforeReadFile":       call(""),
		"preToolUse":           call(otherTools),
	}}
}

// DesktopCommand is the command of the hook in the desktop app, which hands it
// to a shell, on Windows to PowerShell. There it pipes the call into the
// command, so nothing may come before the program. closed tells the hook to deny
// a call that it cannot read or check at all.
func DesktopCommand(program string, windows, closed bool) string {
	if windows {
		program = "& '" + program + "'"
	}
	if closed {
		return program + " hook --fail-closed grok-build"
	}
	return program + " hook grok-build"
}

// terminal is requirements.toml. With args, grok starts the program without a
// shell. There is no matcher, so that no tool is left out.
func terminal(closed bool) settings {
	entry := func(closed bool) []any {
		h := settings{"type": "command", "command": toolrule.ProgramPath("linux"), "args": []string{"hook", "grok-build"}, "timeout": emit.ToolHookTimeout}
		if closed {
			h["failClosed"] = true
		}
		return []any{settings{"hooks": []any{h}}}
	}
	return settings{"hooks": settings{"PreToolUse": entry(closed), "SessionStart": entry(false)}}
}

// failsClosedLater is emit.FailsClosedLater for Grok Build.
const failsClosedLater = "The machine's files say that a call is blocked if the hook cannot read it, and in the terminal also if the hook fails. If you add the first rule that denies while the rules are unavailable to a policy in use, such calls still run until the new machine pack is installed. The other rules apply without it."

// without says what happens without tyk-ai or the rules, in place of the text of
// emit.ToolHookWarnings.
func without(closed bool) string {
	const old = "With a tyk-ai that does not have the hook command, the terminal command grok blocks every tool call, and calls in the desktop app may run unchecked. "
	if !closed {
		return old + "Without tyk-ai or the installed rules, tool calls run unchecked."
	}
	return old + "The policy has a rule that denies while the rules are unavailable. Without tyk-ai or the installed rules, the terminal command grok therefore blocks every tool call. " +
		"In the desktop app, the hook itself denies the calls: every call if the installed rules are missing or cannot be read, and otherwise a call that it cannot check and that such a rule could be about. " +
		"If tyk-ai is missing, is stopped or does not answer in time, calls in the desktop app run unchecked."
}

// warnings are about how far the tool rules of p reach.
func warnings(p *agentpolicy.Policy, locked bool, out *emit.Output) {
	if !locked {
		out.Warn(emit.WarnAlwaysLocked, emit.ToolRules, "The policy lets the user change this, but the user cannot turn the hook for these rules off. In the terminal, they can add hooks of their own, which can change a call. To prevent that, lock the section.")
	}
	out.Warn(emit.WarnRequires, emit.ToolRules, "In the desktop app, hooks of the user and of a repository run too, also if the section is locked, and they can change a call. In our tests with shell commands and MCP calls, they could not allow what the rules deny.")
	out.Warn(emit.WarnRequires, emit.ToolRules, "The rules apply on the machine that has these files, not to cloud agents. We tested the desktop app 3.36.19 on macOS, with shell commands and MCP calls only, and the terminal command grok 1.0.122 on Linux and macOS.")
	if ids := fileRules(p); ids != "" {
		out.Warn(emit.WarnRequires, emit.ToolRules, "We have not tested rules for reading, changing and searching files in the desktop app. There, these rules rely on what its documentation says: "+ids+". Try them before you rely on them.")
	}
	out.WarnWindows(emit.WarnNotEnforced, emit.ToolRules, "Tool rules do not apply to the terminal command grok on Windows, for which we found no place for hooks that the user cannot change. They only apply to the desktop app there, which we have not tested on Windows.")
	if ids := emit.AskIDs(p, permission.Shell); ids != "" {
		out.Warn(emit.WarnMayFail, emit.ToolRules, "The desktop app can only ask the user about shell commands. It denies the calls for which these rules ask: "+ids+".")
	}
	if slices.ContainsFunc(p.ToolRules.Rules, func(r agentpolicy.ToolRule) bool {
		return r.Mode == agentpolicy.ModeEnforce && r.Outcome != agentpolicy.RuleAllow && strings.HasPrefix(r.Rule, string(permission.Read)+":")
	}) {
		out.Warn(emit.WarnNotEnforced, emit.ToolRules, "Rules for reading files do not apply to the desktop app's inline completions (Tab), which can still read these files.")
	}
}

// fileRules are the ids of the rules of p about files, in quotes.
func fileRules(p *agentpolicy.Policy) string {
	var ids []string
	for _, r := range p.ToolRules.Rules {
		if kind, _, _ := strings.Cut(r.Rule, ":"); kind == string(permission.Read) || kind == string(permission.Write) {
			ids = append(ids, strconv.Quote(r.ID))
		}
	}
	return strings.Join(ids, ", ")
}
