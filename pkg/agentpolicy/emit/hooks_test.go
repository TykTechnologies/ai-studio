package emit_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// A command for an event without a name is reported, not written under "".
func TestHooks(t *testing.T) {
	policy := `{"schema_version":1,"hooks":{"commands":[{"event":"stop","command":"a"},{"event":"stop","command":"b","timeout_seconds":5},{"event":"session_end","command":"c"}]}}`
	e := newFake()
	e.caps["hooks.commands"] = emit.Capability{Support: emit.DefaultOnly}
	var events map[string]any
	e.emit = func(in emit.Input, out *emit.Output) error {
		events = emit.Hooks(out, in.Policy.Hooks, map[string]string{"stop": "Stop"})
		return nil
	}
	res, err := registry(t, e).Compile(input(t, policy, emit.Range{}))
	require.NoError(t, err)
	var hooks []emit.Warning
	for _, w := range res.Warnings {
		if w.Field == "hooks.commands" {
			hooks = append(hooks, w)
		}
	}
	require.Len(t, hooks, 1)
	assert.Equal(t, emit.WarnNotWritten, hooks[0].Code)
	assert.Contains(t, hooks[0].Message, "session_end")
	group := func(hook map[string]any) any { return map[string]any{"hooks": []any{hook}} }
	assert.Equal(t, map[string]any{"Stop": []any{
		group(map[string]any{"type": "command", "command": "a"}), group(map[string]any{"type": "command", "command": "b", "timeout": 5}),
	}}, events)
}
