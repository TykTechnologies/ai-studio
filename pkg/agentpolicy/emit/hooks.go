package emit

import (
	"fmt"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
)

// Hooks returns the commands of h by the agent's name of their event, in the
// form that Claude Code and Codex share. names has the agent's names. A
// command for an event it does not have is left out with a warning.
func Hooks(out *Output, h *agentpolicy.Hooks, names map[string]string) map[string]any {
	events := map[string]any{}
	for _, cmd := range h.Commands {
		name := names[cmd.Event]
		if name == "" {
			out.Partial("hooks.commands", fmt.Sprintf("The command for the event %s is left out: the agent has no such event.", cmd.Event))
			continue
		}
		hook := map[string]any{"type": "command", "command": cmd.Command}
		if cmd.TimeoutSeconds > 0 {
			hook["timeout"] = cmd.TimeoutSeconds
		}
		groups, _ := events[name].([]any)
		events[name] = append(groups, map[string]any{"hooks": []any{hook}})
	}
	return events
}
