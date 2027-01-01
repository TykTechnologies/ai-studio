package emit

import (
	"fmt"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// MCPMode is the field that says whether the lists of MCP servers are enforced
// or only logged. A policy only has it if they are only logged: AI Studio's hook
// then compares the calls with them, and the agent does not get them.
const MCPMode Field = "mcp.mode"

func mcpLogOnly(p *agentpolicy.Policy) bool {
	return p.MCP != nil && p.MCP.Mode == agentpolicy.ModeLogOnly
}

// EnforcedMCP is the MCP section of p without lists that are only logged, nil if
// it has nothing else.
func EnforcedMCP(p *agentpolicy.Policy) *agentpolicy.MCP {
	if !mcpLogOnly(p) {
		return p.MCP
	}
	if p.MCP.Required == nil {
		return nil
	}
	return &agentpolicy.MCP{Section: p.MCP.Section, Required: p.MCP.Required}
}

// MCPModeHook is the capability of MCPMode for an agent that runs the hook.
func (d Delivery) MCPModeHook() Capability {
	if d == User {
		return NoMCPMode("Only an administrator can install the hook that records them.")
	}
	return d.OnMachine(Lockable)
}

// NoMCPMode is the capability of MCPMode where there is no hook, which why says.
func NoMCPMode(why string) Capability {
	return No("The lists of MCP servers have no effect here: they are neither enforced, nor are the calls outside them recorded. " + why)
}

// MCPLogOnly marks MCPMode as written if the policy only logs its lists of MCP
// servers, and says what the hook records.
func (m Marker) MCPLogOnly(p *agentpolicy.Policy) {
	if !m.managed || !mcpLogOnly(p) {
		return
	}
	m.Wrote(MCPMode, p.MCP.Enforcement)
	m.out.Warn(WarnRequires, MCPMode, "The lists of MCP servers block nothing. The hook records the calls of tools whose server they would not have allowed. It does not see a server that the agent starts and does not call. "+
		"Each developer has to sign in once with tyk-ai login. Until then, it goes by the lists of the installed machine pack, and AI Studio does not get the records.")
	var open []string
	for _, e := range slices.Concat(p.MCP.Allow, p.MCP.Deny) {
		if decidedByName(e, p.MCP.Required) {
			continue
		}
		address := e.URL
		if address == "" {
			address = strings.Join(e.Command, " ")
		}
		if !slices.Contains(open, address) {
			open = append(open, address)
		}
	}
	if len(open) == 0 {
		return
	}
	more := ""
	if len(open) > 5 {
		open, more = open[:5:5], fmt.Sprintf(" and %d more", len(open)-5)
	}
	m.out.Warn(WarnPartial, MCPMode, "The hook only sees the name of a server. If a decision depends on one of these URLs or commands, it records the call as not evaluable: "+strings.Join(open, ", ")+more+
		". To have the calls decided, list the servers by their names alone. You can also add the name to the URL or command of an allowed server: servers with other names are then recorded as not allowed, and the server itself is decided if the policy also sets it up for every user.")
}

// decidedByName reports whether the hook, which only has the name of a server,
// can always tell whether e is about it. It asks the hook's own rules about the
// server that e names, or else about one that the policy does not set up.
func decidedByName(e agentpolicy.MCPMatch, required []agentpolicy.MCPServer) bool {
	rules := toolrule.MCPRules{Deny: []toolrule.MCPMatch{toolrule.MCPMatch(e)}}
	for _, s := range required {
		rules.Required = append(rules.Required, toolrule.MCPServer(s))
	}
	return rules.Server(e.Name) != toolrule.MCPNotEvaluable
}

// DeniedServer is the warning for a server that mcp.required sets up and
// mcp.deny denies. Emitters leave it out.
const DeniedServer = "The server %s is left out, because the policy also denies it."

// RecordedDeny is the list of denied servers of p if it is only logged, else nil.
func RecordedDeny(p *agentpolicy.Policy) []agentpolicy.MCPMatch {
	if !mcpLogOnly(p) {
		return nil
	}
	return p.MCP.Deny
}

// DeniedLater is the note for a server that is set up although RecordedDeny has
// it.
const DeniedLater = "The server %s is set up, although the policy also denies it, because the lists of MCP servers block nothing. Once they are enforced, it is left out."

// MatchServers returns a function that reports whether an entry of list
// matches a server: by its name, by its URL or by its command, and by both if
// it has a name and one of the others. In a URL, * stands for any characters,
// and the host may be in any case. Both lists can be long, so the patterns are
// compiled once.
func MatchServers(list []agentpolicy.MCPMatch) func(agentpolicy.MCPServer) bool {
	names := map[string]bool{}
	type address struct {
		name    string // "" for any
		matches func(url string, command []string) bool
	}
	var addresses []address
	for _, m := range list {
		if m.URL != "" || m.Command != nil {
			addresses = append(addresses, address{m.Name, permission.ServerAddress(m.URL, m.Command)})
		} else if m.Name != "" {
			names[m.Name] = true
		}
	}
	return func(s agentpolicy.MCPServer) bool {
		return names[s.Name] || slices.ContainsFunc(addresses, func(a address) bool {
			return (a.name == "" || a.name == s.Name) && a.matches(s.URL, s.Command)
		})
	}
}

// URLsOverlap reports whether two URL patterns can match the same URL. It only
// compares what they start with, so it can say yes for two that cannot.
func URLsOverlap(a, b string) bool {
	a, _, starA := strings.Cut(permission.LowerHost(a), "*")
	b, _, starB := strings.Cut(permission.LowerHost(b), "*")
	switch {
	case !starA && !starB:
		return a == b
	case !starA:
		return strings.HasPrefix(a, b)
	case !starB:
		return strings.HasPrefix(b, a)
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
