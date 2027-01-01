package api

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// navSetups are the editions and modes the place of the agent pages depends on.
func navSetups() map[string]navInputs {
	with := func(change func(map[string]bool)) func(string) bool {
		on := allFeatures()
		change(on)
		return features(on)
	}
	noTracing := func(on map[string]bool) { delete(on, "feature_agent_tracing") }
	gatewayOnly := func(on map[string]bool) {
		delete(on, "feature_portal")
		delete(on, "feature_chat")
	}
	return map[string]navInputs{
		"enterprise, tracing on":  {features: features(allFeatures()), enterprise: true, readsUsers: true, readsAnalytics: true},
		"enterprise, tracing off": {features: with(noTracing), enterprise: true, readsUsers: true, readsAnalytics: true},
		"community":               {features: with(noTracing)},
		"portal off, chat on":     {features: with(func(on map[string]bool) { delete(on, "feature_portal") }), enterprise: true, readsUsers: true, readsAnalytics: true},
		"gateway only":            {features: with(gatewayOnly), enterprise: true, readsUsers: true, readsAnalytics: true},
		"community, gateway only": {features: with(func(on map[string]bool) { noTracing(on); gatewayOnly(on) })},
	}
}

// The pages each setup offers, wherever they are in the menu: moving a page to
// another group must not add, drop or re-permission it. UPDATE_NAV_GOLDEN=1
// rewrites the file after a page is added or removed on purpose.
func TestAdminNavPathsAndPermissions(t *testing.T) {
	pages := map[string][]string{}
	for name, in := range navSetups() {
		var walk func([]NavItem)
		walk = func(items []NavItem) {
			for _, it := range items {
				if it.Path != "" {
					pages[name] = append(pages[name], it.Path+" "+it.Permission)
				}
				walk(it.Items)
			}
		}
		walk(filterNav(adminNav(in), allowAll))
		slices.Sort(pages[name])
	}
	got, err := json.MarshalIndent(pages, "", "  ")
	require.NoError(t, err)
	got = append(got, '\n')
	path := filepath.Join("testdata", "nav_pages.golden.json")
	if os.Getenv("UPDATE_NAV_GOLDEN") != "" {
		require.NoError(t, os.WriteFile(path, got, 0o644))
	}
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(got), "the pages changed; rerun with UPDATE_NAV_GOLDEN=1 and review the diff")
}

// Everything about agents is in one group, and nowhere else.
func TestAdminNavAgentsGroup(t *testing.T) {
	coding := []string{"Coding sessions", "Agent types", "Agent policies"}
	enterprise := []string{"Policy status", "Tool decisions", "Integrity alerts", "Context cost", "What-if", "Developer costs", "Vendor usage", "Bypass findings"}
	want := map[string][]string{
		"enterprise, tracing on":  slices.Concat([]string{"Agent identities", "Agent traces"}, coding, enterprise),
		"enterprise, tracing off": slices.Concat([]string{"Agent identities"}, coding, enterprise),
		"community":               slices.Concat([]string{"Agent identities"}, coding),
		"portal off, chat on":     slices.Concat([]string{"Agent traces"}, coding, enterprise),
		"gateway only":            slices.Concat([]string{"Agent identities", "Agent traces"}, coding, enterprise),
		"community, gateway only": slices.Concat([]string{"Agent identities"}, coding),
	}
	for name, in := range navSetups() {
		t.Run(name, func(t *testing.T) {
			nav := filterNav(adminNav(in), allowAll)
			agents := find(nav, "coding-agents")
			require.NotNil(t, agents)
			assert.Equal(t, "Agents", agents.Text)
			assert.Equal(t, want[name], labels(agents.Items))
			for _, g := range nav {
				if g.ID != "coding-agents" {
					assert.Nil(t, find([]NavItem{g}, "agent-identities"), g.Text)
					assert.Nil(t, find([]NavItem{g}, "agent-sessions"), g.Text)
				}
			}
		})
	}
}
