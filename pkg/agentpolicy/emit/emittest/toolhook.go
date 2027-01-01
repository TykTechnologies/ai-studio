package emittest

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// MachineFiles returns, by a name for the test's messages, the machine files that r
// emits for an agent type on every platform: with has the hook for tool rules,
// without has only a hook of the customer's. What finds the hook in installed
// settings is tested with them.
func MachineFiles(t *testing.T, r *emit.Registry, in emit.Input, machine ...string) (with, without map[string]string) {
	t.Helper()
	const hook = `"hooks":{"enforcement":"lock","commands":[{"event":"pre_tool_use","command":"audit hook"}]}`
	with, without = map[string]string{}, map[string]string{}
	for sections, out := range map[string]map[string]string{
		hook: without,
		`"tool_rules":{"enforcement":"lock","rules":[{"id":"a","rule":"shell:rm *","outcome":"deny","on_unavailable":"deny"}]}`: with,
		`"tool_rules":{"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]},` + hook:                                      with,
	} {
		p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
		require.NoError(t, err)
		in.Policy = p
		for _, in.Delivery = range []emit.Delivery{emit.Machine, emit.Served} {
			for _, in.Platform = range []string{"windows", "macos", "linux"} {
				res, err := r.Compile(in)
				require.NoError(t, err)
				found := 0
				for _, f := range res.Files {
					for _, name := range machine {
						if f.Name == name {
							out[fmt.Sprintf("%s %s %s locked=%t", f.Name, in.Platform, in.Delivery, p.ToolRules != nil && p.ToolRules.Enforcement == agentpolicy.Lock)] = f.Content
							found++
						}
					}
				}
				require.NotZero(t, found, "%s %s", in.Platform, in.Delivery)
			}
		}
	}
	return with, without
}
