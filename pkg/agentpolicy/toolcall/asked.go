package toolcall

import (
	"encoding/json"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// execCommand is the name that Codex gives its shell towards the model. Its hook
// gets it as Bash.
const execCommand = "exec_command"

// indirect are the tools of Codex whose input does not say, or not in a way that
// is known here, what they do, by the kinds that it can be.
var indirect = map[string][]permission.Kind{
	"exec":        {permission.Shell, permission.Read, permission.Write},
	"write_stdin": {permission.Shell}, "shell": {permission.Shell}, "shell_command": {permission.Shell}, "local_shell_call": {permission.Shell},
}

// About reports whether a rule about commands or files can be about a tool that a
// model asks agent for.
func About(agent, name string, kind permission.Kind) bool {
	if agent == Codex {
		if name == execCommand {
			return kind == permission.Shell
		}
		if kinds, ok := indirect[name]; ok {
			return slices.Contains(kinds, kind)
		}
	}
	return tools[name].kind == kind
}

// Asked is the call that a model asks agent for as the agent's hook gets it. ok is
// false if input, which is JSON, does not say it.
func Asked(agent, name string, input []byte) (c Call, ok bool) {
	c = Call{Agent: agent, Name: name, Grok: agent == GrokBuild}
	if agent == Codex {
		var patch string
		_, unknown := indirect[name]
		switch {
		case unknown:
			return c, false
		case name == patchTool && json.Unmarshal(input, &patch) == nil:
			raw, err := json.Marshal(patch)
			c.Input = Fields{"command": raw}
			return c, err == nil
		}
	}
	if json.Unmarshal(input, &c.Input) != nil || c.Input == nil {
		return c, false
	}
	if agent == Codex {
		switch name {
		case execCommand:
			c.Name, c.Input = "Bash", Fields{"command": c.Input["cmd"]}
		case patchTool:
			c.Input = Fields{"command": c.Input["input"]}
		}
	}
	return c, true
}
