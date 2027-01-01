package emit

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
)

// Field is a setting of the canonical policy, as its path in the document:
// "models.allow", "gateway.base_urls.anthropic". Enforcement is not a field;
// it applies to the fields of its section. A section name alone ("mcp")
// stands for a locked section that sets no field.
type Field string

// Section is the policy section the field is in.
func (f Field) Section() string {
	s, _, _ := strings.Cut(string(f), ".")
	return s
}

// fields is every field of the policy, sorted. It comes from the policy's
// JSON Schema, so a field added there is missing from every capability
// matrix until someone decides what each agent does with it.
var fields = func() []Field {
	var root map[string]any
	if err := json.Unmarshal(agentpolicy.SchemaV1, &root); err != nil {
		panic(fmt.Sprintf("emit: %v", err))
	}
	var out []Field
	var walk func(path string, node map[string]any)
	walk = func(path string, node map[string]any) {
		props, ok := node["properties"].(map[string]any)
		if !ok {
			out = append(out, Field(path))
			return
		}
		for name, sub := range props {
			if name == "enforcement" || path == "" && name == "schema_version" {
				continue
			}
			child, _ := sub.(map[string]any)
			walk(strings.TrimPrefix(path+"."+name, "."), child)
		}
	}
	walk("", root)
	slices.Sort(out)
	return out
}()

// Fields lists every field of the canonical policy.
func Fields() []Field { return slices.Clone(fields) }

// restriction is what it means for a policy if an agent does not enforce a
// field.
type restriction int

const (
	// unrestricted: the field keeps the agent from nothing.
	unrestricted restriction = iota
	// forbids: it keeps the agent from something, which a warning has to say
	// where the agent does not enforce it.
	forbids
	// mustEnforce: also, a locked policy may not lose an entry of it, or
	// something it forbids gets through (refused).
	mustEnforce
)

// restrictions has every field: TestRestrictions fails until someone decides
// about a new one.
var restrictions = map[Field]restriction{
	"client_version.max": unrestricted,
	"client_version.min": unrestricted,
	// Locked, it forbids any other credential.
	"credential.mode":                    forbids,
	"gateway.base_urls.anthropic":        unrestricted,
	"gateway.base_urls.google_ai":        unrestricted,
	"gateway.base_urls.openai":           unrestricted,
	"gateway.base_urls.openai_responses": unrestricted,
	"gateway.internal_networks":          unrestricted,
	"headers.agent_type":                 unrestricted,
	"headers.hints":                      unrestricted,
	"headers.project":                    unrestricted,
	// Commands that the agent has to run. They keep it from nothing that the
	// policy names, whatever they do themselves.
	"hooks.commands": unrestricted,
	// Without an entry of it, the agent blocks more.
	"mcp.allow":    forbids,
	"mcp.deny":     mustEnforce,
	"mcp.mode":     unrestricted,
	"mcp.required": unrestricted,
	// Without its entries, any model may be allowed.
	"models.allow":      mustEnforce,
	"models.default":    unrestricted,
	"models.deny":       mustEnforce,
	"permissions.allow": unrestricted,
	"permissions.ask":   mustEnforce,
	"permissions.deny":  mustEnforce,
	// Unless it is off.
	"sandbox.mode": forbids,
	// Hosts. An agent with network rules takes every host, so no entry can be
	// lost. Where the rules do not apply, that is for the whole list, and a
	// warning.
	"sandbox.network.allow": forbids,
	"sandbox.network.deny":  forbids,
	"telemetry.enabled":     unrestricted,
	"telemetry.endpoint":    unrestricted,
	"telemetry.log_prompts": unrestricted,
	"tool_rules.rules":      forbids,
}

// normalize checks p, which a caller may have built by hand, and returns it
// without what sets nothing: the lists that mean the same empty and missing,
// and a network section without rules. Emitters can then test for nil. An
// empty list that is left blocks everything. doc is its canonical form.
func normalize(p *agentpolicy.Policy) (out *agentpolicy.Policy, doc []byte, err error) {
	// The canonical form already leaves those lists out.
	if doc, _, err = p.Canonical(); err != nil {
		return nil, nil, err
	}
	if err = checkEmptyLists(p, doc); err != nil {
		return nil, nil, err
	}
	if out, err = agentpolicy.Parse(doc); err != nil {
		return nil, nil, err
	}
	if s := out.Sandbox; s != nil && s.Network != nil && s.Network.Allow == nil && s.Network.Deny == nil {
		s.Network = nil
	}
	return out, doc, nil
}

// checkEmptyLists checks the empty lists of p that doc, its canonical form,
// leaves out. The policy's schema refuses an empty list where it would not
// mean the same as a missing one: without this, an empty models.allow would
// become "every model".
func checkEmptyLists(p *agentpolicy.Policy, doc []byte) error {
	var m map[string]any
	if err := json.Unmarshal(doc, &m); err != nil {
		return err
	}
	if !restoreEmptyLists(reflect.ValueOf(*p), m) {
		return nil
	}
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = agentpolicy.Parse(raw)
	return err
}

// restoreEmptyLists adds the lists of v that are empty, not nil, to node,
// v's decoded JSON, where they are missing. It reports whether there were any.
func restoreEmptyLists(v reflect.Value, node any) bool {
	restored := false
	switch v.Kind() {
	case reflect.Pointer:
		return !v.IsNil() && restoreEmptyLists(v.Elem(), node)
	case reflect.Slice:
		list, _ := node.([]any)
		for i := range min(v.Len(), len(list)) {
			restored = restoreEmptyLists(v.Index(i), list[i]) || restored
		}
	case reflect.Struct:
		m, ok := node.(map[string]any)
		if !ok {
			return false
		}
		for i := range v.NumField() {
			f := v.Field(i)
			if v.Type().Field(i).Anonymous {
				restored = restoreEmptyLists(f, node) || restored
				continue
			}
			key, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			child, there := m[key]
			if !there && f.Kind() == reflect.Slice && !f.IsNil() {
				m[key] = []any{}
				restored = true
				continue
			}
			restored = restoreEmptyLists(f, child) || restored
		}
	}
	return restored
}

// setFields lists the fields p sets, and the locked sections that set none,
// sorted, with the enforcement of each. raw is p's canonical form.
func setFields(p *agentpolicy.Policy, raw []byte) ([]Field, map[Field]agentpolicy.Enforcement, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}
	enforcement := map[Field]agentpolicy.Enforcement{}
	sectionSet := map[string]bool{}
	for _, f := range fields {
		var node any = doc
		for _, key := range strings.Split(string(f), ".") {
			m, _ := node.(map[string]any)
			node = m[key]
		}
		if node == nil {
			continue
		}
		section, _ := doc[f.Section()].(map[string]any)
		value, _ := section["enforcement"].(string)
		enforcement[f] = agentpolicy.Enforcement(value)
		sectionSet[f.Section()] = true
	}
	if mcpLogOnly(p) { // MCPMode stands for them
		delete(enforcement, "mcp.allow")
		delete(enforcement, "mcp.deny")
	}
	for _, name := range p.Locked() {
		if !sectionSet[name] {
			enforcement[Field(name)] = agentpolicy.Lock
		}
	}
	out := make([]Field, 0, len(enforcement))
	for f := range enforcement {
		out = append(out, f)
	}
	slices.Sort(out)
	return out, enforcement, nil
}
