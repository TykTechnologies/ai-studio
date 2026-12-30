package toolrule

import (
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// mcpCall is a call of an MCP tool.
type mcpCall struct {
	server, tool string
	// agentServer and agentTool are the same as an agent spells them.
	agentServer, agentTool string
	left                   *work
}

func newMCPCall(c Call, left *work) subject {
	return mcpCall{c.Server, c.Tool, agentName(c.Server), agentName(c.Tool), left}
}

func (c mcpCall) restricted(r *rule) (match bool, why gap) {
	if r.server != "*" && r.agentServer != c.agentServer {
		return false, 0
	}
	match, ok := c.left.match(r.agentTool, c.agentTool)
	if !ok {
		why = workLimit
	}
	return match, why
}

func (c mcpCall) parts() int { return 1 }

func (c mcpCall) allowed(_ int, r *rule) (match bool, why gap) {
	if r.server != "*" && r.server != c.server {
		return false, 0
	}
	match, _ = c.left.match(r.tool, c.tool)
	return match, 0
}

// agentName is how Claude Code spells a server or tool in a tool's name,
// which is all that a hook sees.
func agentName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-*", r) {
			return r
		}
		return '_'
	}, s)
}

// MCPRules are the lists of MCP servers of a policy. Their fields have the same
// names and meaning in JSON as those of agentpolicy.MCP, which this package does
// not import, since it also runs on developers' machines. The policy's
// enforcement is left out on purpose: it says whether the user may change the
// section in an agent's settings, and nobody can change the lists here.
type MCPRules struct {
	Mode Mode `json:"mode,omitempty"`
	// Allow nil allows any server, and empty none.
	Allow    []MCPMatch  `json:"allow,omitzero"`
	Deny     []MCPMatch  `json:"deny,omitempty"`
	Required []MCPServer `json:"required,omitempty"`
}

// MCPMatch names a server by one of its fields, or by its name together with
// one of the others.
type MCPMatch struct {
	Name    string   `json:"name,omitempty"`
	URL     string   `json:"url,omitempty"`
	Command []string `json:"command,omitempty"`
}

// MCPServer is a server that the policy sets up.
type MCPServer struct {
	Name    string   `json:"name"`
	URL     string   `json:"url,omitempty"`
	Command []string `json:"command,omitempty"`
}

// MCPResult is what MCPRules say about a server.
type MCPResult string

const (
	MCPAllowed MCPResult = "allowed"
	MCPDenied  MCPResult = "denied"
	// MCPNotEvaluable: it depends on the server's URL or command, which only
	// Required could tell.
	MCPNotEvaluable MCPResult = NotEvaluable
)

// Server says whether the agent may use the server with this name. The name is
// all that a hook sees. The result is "" if the policy has no such lists (nil).
func (m *MCPRules) Server(name string) MCPResult {
	if m == nil {
		return ""
	}
	name = agentName(name)
	var server *MCPServer
	for i := range m.Required {
		if agentName(m.Required[i].Name) != name {
			continue
		}
		if server != nil {
			server = nil // it can be either
			break
		}
		server = &m.Required[i]
	}
	in := func(list []MCPMatch) (match, unknown bool) {
		for _, e := range list {
			switch {
			case e.Name == "" && e.URL == "" && e.Command == nil: // of no server
			case e.Name != "" && agentName(e.Name) != name:
			case e.URL == "" && e.Command == nil:
				return true, false
			case server == nil:
				unknown = true
			case permission.ServerAddress(e.URL, e.Command)(server.URL, server.Command):
				return true, false
			}
		}
		return false, unknown
	}
	denied, maybeDenied := in(m.Deny)
	allowed, maybeAllowed := in(m.Allow)
	switch {
	case denied, m.Allow != nil && !allowed && !maybeAllowed:
		return MCPDenied
	case maybeDenied, m.Allow != nil && !allowed:
		return MCPNotEvaluable
	}
	return MCPAllowed
}
