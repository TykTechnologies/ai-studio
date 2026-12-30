package toolcall

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The clients' recorded calls (testdata/agent_hooks) say the same when they come
// from the model as when the hook gets them.
func TestAsked_Recorded(t *testing.T) {
	for agent, dir := range map[string]string{ClaudeCode: "claude-code-", Codex: "codex-cli-", GrokBuild: "grok-cli-"} {
		files, err := filepath.Glob("../../../testdata/agent_hooks/" + dir + "*/linux-x64/payloads.jsonl")
		require.NoError(t, err)
		require.Len(t, files, 1)
		raw, err := os.ReadFile(files[0])
		require.NoError(t, err)
		seen := map[permission.Kind]int{}
		lines := bufio.NewScanner(bytes.NewReader(raw))
		lines.Buffer(nil, 1<<24)
		for lines.Scan() {
			var line struct{ Payload Fields }
			require.NoError(t, json.Unmarshal(lines.Bytes(), &line))
			p := line.Payload
			name, input := p.Text("tool_name"), p.Object("tool_input")
			if p.Text("hook_event_name") != "PreToolUse" || tools[name].kind == "" {
				continue
			}
			base := toolrule.Call{Cwd: p.Text("cwd"), OS: "linux"}
			want := Call{Agent: agent, Name: name, Input: input, Grok: agent == GrokBuild}.Read(base)

			asked, sent := name, any(input)
			if agent == Codex && name == "Bash" {
				asked, sent = execCommand, map[string]any{"cmd": input["command"], "workdir": "/x", "yield_time_ms": 1000}
			} else if agent == Codex && name == patchTool {
				sent = input["command"]
			}
			body, err := json.Marshal(sent)
			require.NoError(t, err)
			c, ok := Asked(agent, asked, body)
			require.True(t, ok, "%s %s", agent, name)
			assert.Equal(t, want, c.Read(base), "%s %s", agent, name)
			assert.True(t, About(agent, asked, want.Kind))
			require.NotEmpty(t, want.Calls)
			seen[want.Kind]++
		}
		assert.Positive(t, seen[permission.Shell], agent)
		assert.Positive(t, seen[permission.Write], agent)
	}
}

func TestAsked_Unclear(t *testing.T) {
	for _, c := range []struct{ agent, name, input string }{
		{Codex, "exec", `{"command":"x"}`}, {Codex, "write_stdin", `{"chars":"ls\n"}`}, {Codex, "shell", `{"command":["ls"]}`},
		{ClaudeCode, "Bash", `"ls"`}, {ClaudeCode, "Bash", `null`}, {ClaudeCode, "Bash", ``}, {ClaudeCode, "Bash", `{"comm`},
	} {
		assert.True(t, About(c.agent, c.name, permission.Shell), c.name)
		_, ok := Asked(c.agent, c.name, []byte(c.input))
		assert.False(t, ok, "%s %s", c.name, c.input)
	}
	for _, input := range []string{`{}`, `{"cmd":["ls"]}`, `{"command":"ls"}`} {
		c, _ := Asked(Codex, execCommand, []byte(input))
		assert.Equal(t, toolrule.NotEvaluable, c.Read(toolrule.Call{}).Gap, input)
	}
	assert.True(t, About(Codex, "exec", permission.Read))
	assert.False(t, About(ClaudeCode, "exec", permission.Read))
	assert.False(t, About(ClaudeCode, "Bash", permission.Read))
	assert.False(t, About(ClaudeCode, "WebSearch", permission.Shell))
}
