package emit

import (
	"fmt"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// ToolRules is the field of the rules that AI Studio's own hook evaluates.
const ToolRules Field = "tool_rules.rules"

// NoToolHook is the note of ToolRules in the user's own settings.
const NoToolHook = "A hook applies the rules. Only an administrator can install it, because the user could remove it from their own settings."

// ToolRulesNotLocked is the message for rules in a section that is not locked.
const ToolRulesNotLocked = "The policy lets the user change this, but the user cannot turn the hook for these rules off. They can add hooks of their own, which can change a call. To prevent that, lock the section."

// NewPackForHook is the message for a policy that needs the hook: it is only in
// the machine's files, so served settings cannot add it.
const NewPackForHook = "The hook is only in the machine's files, not in the settings that AI Studio serves after sign-in. If this is the first tool rule of a policy in use, or the first time it logs MCP servers, make a new machine pack and install it on every machine. Until then, this does not apply there, or not fully."

// FailsClosedLater is the message for a rule that denies while the rules are
// unavailable: the hook gets a new rule from Studio, but what a failure of the
// hook does is in the installed settings.
const FailsClosedLater = "The machine's files say that a call is blocked if the hook fails. If you add the first rule that denies while the rules are unavailable to a policy in use, install its new machine pack too. Until then, calls still run when the hook fails."

// ToolHookTimeout is far more than the hook takes, in seconds.
const ToolHookTimeout = 10

// ToolHook is how an agent runs AI Studio's own hook.
type ToolHook struct {
	// Command has the program and its arguments for an operating system, in the
	// fields that the agent has for them.
	Command func(program string, windows bool) map[string]any
	// Continue is the onFailure of a hook that must not stop a call when it
	// fails, "" to leave it out.
	Continue string
}

// Add adds the hook of p to events, as Hooks returns them, for one operating
// system: before every tool call, and at the start of a session. There is no
// matcher, so that no tool is left out, also not one that a later version of the
// agent brings.
func (h ToolHook) Add(events map[string]any, p *agentpolicy.Policy, windows bool) {
	goos := "linux" // macOS has the same path
	if windows {
		goos = "windows"
	}
	entry := func(onFailure string) map[string]any {
		hook := h.Command(toolrule.ProgramPath(goos), windows)
		hook["type"], hook["timeout"] = "command", ToolHookTimeout
		if onFailure != "" {
			hook["onFailure"] = onFailure
		}
		return map[string]any{"hooks": []any{hook}}
	}
	onFailure := h.Continue
	if FailsClosed(p) {
		onFailure = "block"
	}
	for event, group := range map[string]any{"PreToolUse": entry(onFailure), "SessionStart": entry("")} {
		groups, _ := events[event].([]any)
		events[event] = append(slices.Clip(groups), group)
	}
}

// FailsClosed reports whether a rule of p denies its calls also while the
// machine has no valid rules.
func FailsClosed(p *agentpolicy.Policy) bool {
	return p.ToolRules != nil && slices.ContainsFunc(p.ToolRules.Rules, func(r agentpolicy.ToolRule) bool { return r.OnUnavailable == agentpolicy.UnavailableDeny })
}

// ToolHookWarnings says what the hook of in.Policy needs on the machine.
// without says what happens without tyk-ai or the rules, "" for the usual.
// failsClosedLater is FailsClosedLater, or what the agent has in its place.
func ToolHookWarnings(in Input, out *Output, without, failsClosedLater string) {
	field := ToolRules
	if in.Policy.ToolRules == nil {
		field = "mcp.mode"
	}
	text := "The hook runs tyk-ai by its full path and reads the rules that the machine pack installs. Install tyk-ai first, then run the pack's install script, then apply these settings. "
	const old = "With a tyk-ai that does not have the hook command, the agent blocks every tool call. "
	switch {
	case without != "":
		text += without
	case FailsClosed(in.Policy):
		text += old + "Without tyk-ai or the installed rules, it blocks every tool call too, because the policy has a rule that denies while the rules are unavailable."
	default:
		text += old + "Without tyk-ai or the installed rules, tool calls run unchecked."
	}
	if in.Policy.ToolRules != nil {
		text += " Each developer has to sign in once with tyk-ai login. Until then, the rules of the installed machine pack apply, without later changes, and AI Studio does not get the decisions."
	}
	out.Warn(WarnRequires, field, text)
	out.Warn(WarnRequires, field, NewPackForHook)
	if FailsClosed(in.Policy) {
		out.Warn(WarnRequires, field, failsClosedLater)
	}
	if in.Platform == "" {
		out.WarnWindows(WarnRequires, field, "These files have the path of tyk-ai on macOS and Linux. For Windows, use the machine pack for Windows.")
	}
}

// AskIDs are the ids of the enforced rules of p that ask, in quotes, without
// those of the kinds in except.
func AskIDs(p *agentpolicy.Policy, except ...permission.Kind) string {
	var ids []string
	if p.ToolRules != nil {
		for _, r := range p.ToolRules.Rules {
			kind, _, _ := strings.Cut(r.Rule, ":")
			if r.Outcome == agentpolicy.RuleAsk && r.Mode == agentpolicy.ModeEnforce && !slices.Contains(except, permission.Kind(kind)) {
				ids = append(ids, fmt.Sprintf("%q", r.ID))
			}
		}
	}
	return strings.Join(ids, ", ")
}
