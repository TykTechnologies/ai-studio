package emittest

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// emptyLists are the lists of the policy that mean the same empty and
// missing, by section.
var emptyLists = map[string][]string{
	"gateway":     {"internal_networks"},
	"mcp":         {"deny", "required"},
	"permissions": {"allow", "ask", "deny"},
	"network":     {"deny"},
}

// EmptyLists compiles policies with each of these lists empty, alone and all
// together, and requires the result of the same policy without them. The
// inputs, one per delivery to test, have everything but the policy.
func EmptyLists(t *testing.T, r *emit.Registry, inputs ...emit.Input) {
	t.Helper()
	require.NotEmpty(t, inputs)
	compile := func(t *testing.T, in emit.Input, doc map[string]any) (*emit.Result, string) {
		t.Helper()
		raw, err := json.Marshal(doc)
		require.NoError(t, err)
		in.Policy, err = agentpolicy.Parse(raw)
		require.NoError(t, err, "%s", raw)
		res, err := r.Compile(in)
		require.NoError(t, err, "%s", raw)
		return res, string(raw)
	}
	for i, in := range inputs {
		for _, enforcement := range []string{"default", "lock"} {
			for _, mode := range []string{"read_only", "workspace_write", "off"} {
				t.Run(fmt.Sprintf("%d/%s/%s", i, enforcement, mode), func(t *testing.T) {
					section := func(extra map[string]any) map[string]any {
						s := map[string]any{"enforcement": enforcement}
						maps.Copy(s, extra)
						return s
					}
					// policy returns a policy with these lists empty, and with
					// a network section if one of them is in it.
					policy := func(lists map[string][]string) map[string]any {
						doc := map[string]any{
							"schema_version": 1,
							"gateway":        section(map[string]any{"base_urls": map[string]any{"anthropic": "https://gw.example.com/a", "openai_responses": "https://gw.example.com/v1"}}),
							"mcp":            section(nil),
							"permissions":    section(nil),
							"sandbox":        section(map[string]any{"mode": mode}),
						}
						for name, keys := range lists {
							target, ok := doc[name].(map[string]any)
							if !ok {
								target = map[string]any{}
								doc["sandbox"].(map[string]any)[name] = target
							}
							for _, key := range keys {
								target[key] = []any{}
							}
						}
						return doc
					}
					want, _ := compile(t, in, policy(nil))
					cases := []map[string][]string{emptyLists, {"network": {}}}
					for _, name := range slices.Sorted(maps.Keys(emptyLists)) {
						for _, key := range emptyLists[name] {
							cases = append(cases, map[string][]string{name: {key}})
						}
					}
					for _, c := range cases {
						got, doc := compile(t, in, policy(c))
						assert.Equal(t, want, got, "%s", doc)
					}
				})
			}
		}
	}
}
