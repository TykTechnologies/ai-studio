package emit

import (
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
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
	type url struct {
		name string // "" for any
		re   *regexp.Regexp
	}
	var urls []url
	var commands []agentpolicy.MCPMatch
	for _, m := range list {
		switch {
		case m.URL != "":
			urls = append(urls, url{m.Name, regexp.MustCompile(urlExpression(LowerHost(m.URL)))})
		case m.Command != nil:
			commands = append(commands, m)
		case m.Name != "":
			names[m.Name] = true
		}
	}
	return func(s agentpolicy.MCPServer) bool {
		named := func(name string) bool { return name == "" || name == s.Name }
		address := LowerHost(s.URL)
		return names[s.Name] ||
			address != "" && slices.ContainsFunc(urls, func(u url) bool { return named(u.name) && u.re.MatchString(address) }) ||
			slices.ContainsFunc(commands, func(m agentpolicy.MCPMatch) bool { return named(m.Name) && slices.Equal(m.Command, s.Command) })
	}
}

// urlExpression is a URL pattern of the policy as a regular expression.
func urlExpression(pattern string) string {
	return "^" + strings.ReplaceAll(regexp.QuoteMeta(pattern), `\*`, ".*") + "$"
}

// URLsOverlap reports whether two URL patterns can match the same URL. It only
// compares what they start with, so it can say yes for two that cannot.
func URLsOverlap(a, b string) bool {
	a, _, starA := strings.Cut(LowerHost(a), "*")
	b, _, starB := strings.Cut(LowerHost(b), "*")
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

// LowerHost writes the scheme and host of a URL or URL pattern in lower case.
func LowerHost(url string) string {
	end := len(url)
	if scheme := strings.Index(url, "://"); scheme >= 0 {
		if slash := strings.Index(url[scheme+3:], "/"); slash >= 0 {
			end = scheme + 3 + slash
		}
	}
	return strings.ToLower(url[:end]) + url[end:]
}
