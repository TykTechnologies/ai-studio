package emit

import (
	"encoding/json"
	"fmt"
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

// normalize checks p, which a caller may have built by hand, and returns it
// without what sets nothing: the lists that mean the same empty and missing,
// and a network section without rules. Emitters can then test for nil. An
// empty list that is left blocks everything. doc is its canonical form.
func normalize(p *agentpolicy.Policy) (out *agentpolicy.Policy, doc []byte, err error) {
	// The canonical form already leaves those lists out.
	if doc, _, err = p.Canonical(); err != nil {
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
