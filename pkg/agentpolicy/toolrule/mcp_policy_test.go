package toolrule_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// The lists mean the same here as in the settings that package emit writes for
// the agents.
func TestMCPRules_AsEmit(t *testing.T) {
	servers := []toolrule.MCPServer{
		{Name: "wiki", URL: "https://mcp.example.com/wiki"},
		{Name: "Wiki", URL: "https://mcp.example.com/WIKI"},
		{Name: "wiki", URL: "HTTPS://MCP.Example.com/wiki"},
		{Name: "port", URL: "https://mcp.example.com:443/wiki"},
		{Name: "port", URL: "https://mcp.example.com:8443/wiki"},
		{Name: "dot", URL: "https://mcp.example.com./wiki"},
		{Name: "bare", URL: "https://mcp.example.com"},
		{Name: "query", URL: "https://mcp.example.com/wiki?a=B"},
		{Name: "local", Command: []string{"npx", "tool"}},
		{Name: "local", Command: []string{"npx", "Tool"}},
		{Name: "local", Command: []string{"npx", "tool", "x"}},
		{Name: "neither"},
		{Name: "a.b", URL: "https://a.b/c"},
		{Name: "a_b"},
		{Name: "claude.ai Slack"},
	}
	entries := []toolrule.MCPMatch{
		{}, {Name: "wiki"}, {Name: "WIKI"}, {Name: "a.b"}, {Name: "a_b"}, {Name: "claude.ai Slack"}, {Name: "claude_ai_Slack"}, {Name: "*"}, {Name: "wi*"},
		{URL: "https://mcp.example.com/wiki"}, {URL: "https://MCP.example.com/wiki"}, {URL: "https://mcp.example.com/*"}, {URL: "https://mcp.example.com*"},
		{URL: "https://mcp.example.com:443/*"}, {URL: "https://mcp.example.com:*/wiki"}, {URL: "https://*.example.com/w*i"}, {URL: "https://mcp.example.com"}, {URL: "*"}, {URL: "https://a.b/C"},
		{Command: []string{"npx", "tool"}}, {Command: []string{"npx"}}, {Command: []string{"npx", "*"}}, {Command: []string{}},
		{Name: "wiki", URL: "https://mcp.example.com/*"}, {Name: "local", URL: "https://mcp.example.com/*"}, {Name: "local", Command: []string{"npx", "tool"}},
	}
	// These differ on purpose. The hook only sees the name as Claude Code
	// spells it, so here two names are the same if they are spelled the same.
	// An agent's settings have the name itself.
	spelling := map[[2]string]bool{{"a.b", "a_b"}: true, {"a_b", "a.b"}: true, {"claude_ai_Slack", "claude.ai Slack"}: true}
	for _, s := range servers {
		for _, e := range entries {
			want := emit.MatchServers([]agentpolicy.MCPMatch{{Name: e.Name, URL: e.URL, Command: e.Command}})(agentpolicy.MCPServer{Name: s.Name, URL: s.URL, Command: s.Command}) ||
				spelling[[2]string{e.Name, s.Name}]
			required := []toolrule.MCPServer{s}
			denied := (&toolrule.MCPRules{Deny: []toolrule.MCPMatch{e}, Required: required}).Server(s.Name) == toolrule.MCPDenied
			allowed := (&toolrule.MCPRules{Allow: []toolrule.MCPMatch{e}, Required: required}).Server(s.Name) == toolrule.MCPAllowed
			assert.Equal(t, [2]bool{want, want}, [2]bool{denied, allowed}, "%+v on %+v", e, s)
		}
	}
	// A policy without the section says nothing.
	assert.Empty(t, (*toolrule.MCPRules)(nil).Server("wiki"))
	// Two servers with one spelling: which one it is cannot be told.
	two := toolrule.MCPRules{Deny: []toolrule.MCPMatch{{URL: "https://b"}}, Required: []toolrule.MCPServer{{Name: "a.b", URL: "https://a"}, {Name: "a_b", URL: "https://b"}}}
	assert.Equal(t, toolrule.MCPNotEvaluable, two.Server("a_b"))
}
