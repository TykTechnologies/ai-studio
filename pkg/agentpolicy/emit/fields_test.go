package emit

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
)

// What an empty list in a policy built by hand becomes. A new list of the
// policy must be added here.
func TestNormalize_EmptyLists(t *testing.T) {
	const (
		missing = "missing" // it means the same
		empty   = "empty"   // it blocks everything, or there is nothing to run
		refused = "refused"
	)
	want := map[string]string{
		"gateway.internal_networks": missing,
		"models.allow":              refused,
		"models.deny":               refused,
		"mcp.allow":                 empty,
		"mcp.allow.0.command":       refused,
		"mcp.deny":                  missing,
		"mcp.deny.0.command":        refused,
		"mcp.required":              missing,
		"mcp.required.0.command":    refused,
		"permissions.allow":         missing,
		"permissions.ask":           missing,
		"permissions.deny":          missing,
		"tool_rules.rules":          empty,
		"hooks.commands":            empty,
		"sandbox.network.allow":     empty,
		"sandbox.network.deny":      missing,
	}
	// Every list has an entry. The MCP servers are named by command, or the
	// lists of their commands could not be emptied one at a time.
	policy := func() *agentpolicy.Policy {
		p, err := agentpolicy.Parse([]byte(`{"schema_version":1,
			"gateway":{"base_urls":{"openai":"https://gw/o"},"internal_networks":["100.64.0.0/10"]},
			"models":{"allow":["opus"],"deny":["haiku"]},
			"mcp":{"allow":[{"command":["a"]}],"deny":[{"command":["b"]}],"required":[{"name":"c","command":["c"]}]},
			"permissions":{"allow":["shell:ls"],"ask":["shell:git push *"],"deny":["read:x"]},
			"tool_rules":{"rules":[{"id":"a","rule":"shell:ls","outcome":"deny"}]},
			"hooks":{"commands":[{"event":"stop","command":"true"}]},
			"sandbox":{"mode":"workspace_write","network":{"allow":["a.example.com"],"deny":["b.example.com"]}}}`))
		require.NoError(t, err)
		return p
	}
	lists := func(p *agentpolicy.Policy) map[string]reflect.Value {
		out := map[string]reflect.Value{}
		listsOf(reflect.ValueOf(p), "", out)
		return out
	}

	got := map[string]string{}
	for path, list := range lists(policy()) {
		require.NotZero(t, list.Len(), "%s: the test's policy needs an entry", path)
		p := policy()
		list = lists(p)[path]
		list.Set(reflect.MakeSlice(list.Type(), 0, 0))
		out, _, err := normalize(p)
		if err != nil {
			var invalid *agentpolicy.ValidationError
			require.ErrorAs(t, err, &invalid, path)
			got[path] = refused
			continue
		}
		got[path] = empty
		if lists(out)[path].IsNil() {
			got[path] = missing
		}
	}
	assert.Equal(t, want, got)
	assert.Len(t, got, countLists(reflect.TypeFor[agentpolicy.Policy]()), "the test's policy lacks a list")
}

// listsOf collects the lists in v by path. They can be set.
func listsOf(v reflect.Value, path string, out map[string]reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			listsOf(v.Elem(), path, out)
		}
	case reflect.Slice:
		out[path] = v
		for i := range v.Len() {
			listsOf(v.Index(i), fmt.Sprintf("%s.%d", path, i), out)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			listsOf(v.Field(i), strings.TrimPrefix(path+"."+key, "."), out)
		}
	}
}

// countLists is the number of lists that a value of type t can have.
func countLists(t reflect.Type) (n int) {
	switch t.Kind() {
	case reflect.Pointer:
		return countLists(t.Elem())
	case reflect.Slice:
		return 1 + countLists(t.Elem())
	case reflect.Struct:
		for i := range t.NumField() {
			n += countLists(t.Field(i).Type)
		}
	}
	return n
}

// Someone has to decide about every field, and no other name is in the list.
func TestRestrictions(t *testing.T) {
	for _, f := range fields {
		assert.Contains(t, restrictions, f)
	}
	assert.Len(t, restrictions, len(fields))
}
