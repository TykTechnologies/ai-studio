package emit_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

func TestMatchServers(t *testing.T) {
	match := emit.MatchServers([]agentpolicy.MCPMatch{{Name: "bad"}, {URL: "https://a.corp/*"}, {URL: "https://b.corp/mcp"}, {Command: []string{"npx", "x"}}})
	for want, servers := range map[bool][]agentpolicy.MCPServer{
		true: {
			{Name: "bad", URL: "https://ok"}, {Name: "s", URL: "https://a.corp/any/mcp"}, {Name: "s", URL: "https://b.corp/mcp"},
			{Name: "s", URL: "HTTPS://B.Corp/mcp"},
			{Name: "s", Command: []string{"npx", "x"}},
		},
		false: {
			{Name: "Bad", URL: "https://ok"}, {Name: "s", URL: "https://b.corp/MCP"}, {Name: "s", URL: "https://b.corp/mcp/2"}, {Name: "s", URL: "https://bxcorp/mcp"},
			{Name: "s", Command: []string{"npx"}}, {Name: "s", Command: []string{"npx", "x", "y"}}, {Name: "s"},
		},
	} {
		for _, s := range servers {
			assert.Equal(t, want, match(s), "%+v", s)
		}
	}

	pair := emit.MatchServers([]agentpolicy.MCPMatch{{Name: "a", URL: "https://a.corp/*"}, {Name: "b", Command: []string{"x"}}})
	assert.True(t, pair(agentpolicy.MCPServer{Name: "a", URL: "https://a.corp/mcp"}))
	assert.True(t, pair(agentpolicy.MCPServer{Name: "b", Command: []string{"x"}}))
	for _, s := range []agentpolicy.MCPServer{{Name: "a", URL: "https://b.corp/mcp"}, {Name: "b", URL: "https://a.corp/mcp"}, {Name: "a", Command: []string{"x"}}, {Name: "b", Command: []string{"y"}}} {
		assert.False(t, pair(s), "%+v", s)
	}
	assert.False(t, emit.MatchServers(nil)(agentpolicy.MCPServer{Name: "s", URL: "https://a"}))
}

func TestURLsOverlap(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"https://a/x", "https://A/x", true},
		{"https://a/x", "https://a/xy", false},
		{"https://a/*", "https://a/x", true},
		{"https://a/x*", "https://a/*", true},
		{"https://a/x*", "https://a/y*", false},
		{"https://a*", "https://b/x", false},
		{"https://*.corp/a", "https://x.corp/b", true}, // it only compares the start
	} {
		assert.Equal(t, tc.want, emit.URLsOverlap(tc.a, tc.b), "%s %s", tc.a, tc.b)
		assert.Equal(t, tc.want, emit.URLsOverlap(tc.b, tc.a), "%s %s", tc.b, tc.a)
	}
}
