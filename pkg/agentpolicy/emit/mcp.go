package emit

import (
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// DeniedServer is the warning for a server that mcp.required sets up and
// mcp.deny denies. Emitters leave it out.
const DeniedServer = "The server %s is left out, because the policy also denies it."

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
