package toolcall

import (
	"encoding/json"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// execCommand is the name that Codex gives its shell towards the model. Its hook
// gets it as Bash.
const execCommand = "exec_command"

// RunsTools reports whether a tool that a model asks agent for runs code that calls
// other tools, of any kind. The hook gets those one by one, and not the tool itself.
func RunsTools(agent, name string) bool { return agent == Codex && name == "exec" }

// CallsMCP reports whether a tool that a model asks agent for calls the tool of an
// MCP server that its input names. The hook gets it as that tool.
func CallsMCP(agent, name string) bool { return agent == GrokBuild && name == "use_tool" }

// About reports whether a rule about commands or files can be about a tool that a
// model asks agent for.
func About(agent, name string, kind permission.Kind) bool {
	if agent == Codex && name == execCommand {
		return kind == permission.Shell
	}
	return tools[name].kind == kind
}

// Asked is the call that a model asks agent for as the agent's hook gets it. ok is
// false if input, which is JSON, does not say it.
func Asked(agent, name string, input []byte) (c Call, ok bool) {
	c = Call{Agent: agent, Name: name, Grok: agent == GrokBuild}
	var patch string
	if agent == Codex && name == patchTool && json.Unmarshal(input, &patch) == nil {
		raw, err := json.Marshal(patch)
		c.Input = Fields{"command": raw}
		return c, err == nil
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
