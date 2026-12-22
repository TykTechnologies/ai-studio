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
	assert.False(t, emit.MatchServers(nil)(agentpolicy.MCPServer{Name: "s", URL: "https://a"}))
}
