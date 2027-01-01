package emittest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

// texts are policies with a text of the customer's in each place that takes one,
// which is TEXT.
var texts = []string{
	`"models":{"default":"TEXT"}`, `"models":{"allow":["TEXT"]}`, `"models":{"deny":["TEXT"]}`,
	`"hooks":{"commands":[{"event":"stop","command":"TEXT"}]}`,
	`"mcp":{"allow":[{"name":"TEXT"}]}`, `"mcp":{"deny":[{"command":["TEXT"]}]}`, `"mcp":{"required":[{"name":"a","command":["TEXT"]}]}`,
	`"mcp":{"required":[{"name":"TEXT","command":["a"]}]}`,
	`"permissions":{"deny":["shell:TEXT"]}`, `"permissions":{"deny":["read:TEXT"]}`, `"permissions":{"allow":["mcp:TEXT/*"]}`,
	`"tool_rules":{"rules":[{"id":"a","rule":"shell:TEXT","outcome":"deny","reason":"TEXT"}]}`,
	`"sandbox":{"mode":"workspace_write","network":{"allow":["TEXT"]}}`,
}

// EachServed calls check with the settings of every kind of policy that a
// customer can write, for in with Served delivery: the sections that Written has,
// next to each gateway, and texts that try to add settings of their own (escape).
func EachServed(t *testing.T, r *emit.Registry, in emit.Input, escape []string, check func(t *testing.T, policy string, res *emit.Result)) {
	t.Helper()
	for _, f := range emit.Fields() {
		require.Contains(t, sections, f.Section(), "policies to test")
	}
	in.Delivery = emit.Served
	checked := 0
	compile := func(doc string) {
		p, err := agentpolicy.Parse([]byte(doc))
		if err != nil {
			return
		}
		in.Policy = p
		if res, err := r.Compile(in); err == nil {
			checked++
			check(t, doc, res)
		}
	}
	for _, gateway := range gateways {
		for section, bodies := range sections {
			for _, body := range bodies {
				for _, enforcement := range []string{"default", "lock"} {
					doc := map[string]json.RawMessage{}
					require.NoError(t, json.Unmarshal([]byte(strings.TrimSuffix(`{"schema_version":1,`+gateway, ",")+`}`), &doc))
					doc[section] = json.RawMessage(strings.TrimSuffix(`{"enforcement":"`+enforcement+`",`+body, ",") + `}`)
					raw, err := json.Marshal(doc)
					require.NoError(t, err)
					compile(string(raw))
				}
			}
		}
	}
	require.Greater(t, checked, 500)
	for _, text := range escape {
		checked = 0
		quoted, err := json.Marshal(text)
		require.NoError(t, err)
		for _, doc := range texts {
			compile(`{"schema_version":1,` + strings.ReplaceAll(doc, "TEXT", string(quoted[1:len(quoted)-1])) + `}`)
		}
		require.NotZero(t, checked, "no policy takes %q", text)
	}
}
