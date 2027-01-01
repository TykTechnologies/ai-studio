package emit

import (
	"maps"
	"slices"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
)

// Marker marks the fields that an emitter writes. A field may only be marked
// where something is written for it, or a warning says what is not.
type Marker struct {
	out  *Output
	caps map[Field]Capability
	// managed: the result is managed settings, so it can lock.
	managed bool
}

// NewMarker returns the marker for one result of e.
func NewMarker(e Emitter, d Delivery, out *Output) Marker {
	return Marker{out: out, caps: e.Capabilities(d), managed: d != User}
}

// Managed reports whether the result is managed settings, not the user's own.
func (m Marker) Managed() bool { return m.managed }

// Locks reports whether the section is to be locked in this result.
func (m Marker) Locks(s agentpolicy.Section) bool {
	return m.managed && s.Enforcement == agentpolicy.Lock
}

// Wrote marks a field as written, the way the matrix says it can be, and
// reports whether that is locked.
func (m Marker) Wrote(f Field, want agentpolicy.Enforcement) (locked bool) {
	switch s := m.caps[f].Support; {
	case s == LockOnly, s == Lockable && want == agentpolicy.Lock:
		m.out.Lock(f)
		return true
	}
	m.out.Set(f)
	return false
}

// GatewayNotLocked warns about a locked gateway if the user can still choose
// another. This is so whichever addresses the policy has, also where the agent
// uses none of them.
func (m Marker) GatewayNotLocked(p *agentpolicy.Policy, message string) {
	if g := p.Gateway; g != nil && m.Locks(g.Section) && len(g.BaseURLs) > 0 {
		m.out.Warn(WarnExposes, Field("gateway.base_urls."+slices.Min(slices.Collect(maps.Keys(g.BaseURLs)))), message)
	}
}

// NothingSet warns about a locked section that sets no field, where nothing
// is written for the lock.
func (m Marker) NothingSet(section Field) {
	m.out.Partial(section, "The section is locked and sets nothing.")
}

// InManaged is the capability of a field that has this support in managed
// settings and is a plain default in the user's own.
func (d Delivery) InManaged(s Support) Capability {
	if d == User {
		s = DefaultOnly
	}
	return Capability{Support: s}
}

// OnMachine is InManaged for a field that has to be on the machine when the
// settings are served.
func (d Delivery) OnMachine(s Support) Capability {
	c := d.InManaged(s)
	c.MachineOnly = d == Served
	return c
}

// NoToolRules is the note of an agent without the hook for the rules.
const NoToolRules = "Tool rules are not in the settings yet."

// No is the capability of a field the agent has no setting for.
func No(note string) Capability { return Capability{Support: Unsupported, Note: note} }
