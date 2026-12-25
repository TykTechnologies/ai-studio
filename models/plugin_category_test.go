package models

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The admin console recognises an agent plugin by these four categories
// (AGENT_PLUGIN_TYPES in ui/admin-frontend/src/admin/constants/agentTypes.js):
// change both together.
func TestGetCapabilityCategory_Agent(t *testing.T) {
	for want, hooks := range map[string][]string{
		"Agent Plugin":      {HookTypeAgent},
		"Agent + UI":        {HookTypeStudioUI, HookTypeAgent},
		"Gateway + Agent":   {HookTypePostAuth, HookTypeAgent},
		"Full-Stack Plugin": {HookTypePostAuth, HookTypeStudioUI, HookTypeAgent},
	} {
		p := &Plugin{HookType: hooks[0], HookTypes: hooks}
		assert.Equal(t, want, p.GetCapabilityCategory())
	}
	for _, hooks := range [][]string{{HookTypePostAuth}, {HookTypeStudioUI}, {HookTypePostAuth, HookTypeStudioUI}} {
		p := &Plugin{HookType: hooks[0], HookTypes: hooks}
		assert.NotContains(t, []string{"Agent Plugin", "Agent + UI", "Gateway + Agent", "Full-Stack Plugin"}, p.GetCapabilityCategory())
	}
}
