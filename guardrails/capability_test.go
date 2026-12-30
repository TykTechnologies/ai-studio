package guardrails

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCapability(t *testing.T) {
	for _, s := range []string{"", "read_only", "read_tools", "acting"} {
		c, err := ParseCapability(s)
		assert.NoError(t, err, s)
		assert.Equal(t, Capability(s), c)
	}
	_, err := ParseCapability("admin")
	assert.Error(t, err)

	assert.Equal(t, CapabilityActing, CapabilityUnattested.Effective(), "unattested is the strictest")
	assert.Equal(t, CapabilityActing, Capability("bogus").Effective())
	assert.Equal(t, CapabilityReadOnly, CapabilityReadOnly.Effective())
	assert.Equal(t, CapabilityReadTools, CapabilityReadTools.Effective())
}

func TestStricter(t *testing.T) {
	for _, tc := range []struct{ a, b, want Capability }{
		{CapabilityReadOnly, CapabilityReadOnly, CapabilityReadOnly},
		{CapabilityReadOnly, CapabilityReadTools, CapabilityReadTools},
		{CapabilityReadTools, CapabilityReadTools, CapabilityReadTools},
		{CapabilityReadOnly, CapabilityActing, CapabilityActing},
		{CapabilityReadTools, CapabilityActing, CapabilityActing},
		{CapabilityActing, CapabilityActing, CapabilityActing},
		{CapabilityReadOnly, CapabilityUnattested, CapabilityActing},
		{CapabilityUnattested, CapabilityUnattested, CapabilityActing},
		{CapabilityReadTools, "bogus", CapabilityActing},
	} {
		assert.Equal(t, tc.want, Stricter(tc.a, tc.b), "%q, %q", tc.a, tc.b)
		assert.Equal(t, tc.want, Stricter(tc.b, tc.a), "%q, %q", tc.b, tc.a)
	}
	// Stricter is what the floors make it: it never allows what either refuses.
	all := []Capability{CapabilityReadOnly, CapabilityReadTools, CapabilityActing}
	for _, a := range all {
		for _, b := range all {
			for _, ch := range Channels {
				for _, action := range ExceptionActions(ch) {
					assert.Equal(t, Allowed(a, ch, action) && Allowed(b, ch, action), Allowed(Stricter(a, b), ch, action), "%s, %s: %s on %s", a, b, action, ch)
				}
			}
		}
	}
}
