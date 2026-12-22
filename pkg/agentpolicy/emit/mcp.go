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
// matches a server: by its name, by its URL or by its command. In a URL, *
// stands for any characters, and the host may be in any case. Both lists can
// be long, so the patterns are compiled once.
func MatchServers(list []agentpolicy.MCPMatch) func(agentpolicy.MCPServer) bool {
	names := map[string]bool{}
	var urls []*regexp.Regexp
	var commands [][]string
	for _, m := range list {
		switch {
		case m.Name != "":
			names[m.Name] = true
		case m.URL != "":
			urls = append(urls, regexp.MustCompile("^"+strings.ReplaceAll(regexp.QuoteMeta(lowerHost(m.URL)), `\*`, ".*")+"$"))
		case m.Command != nil:
			commands = append(commands, m.Command)
		}
	}
	return func(s agentpolicy.MCPServer) bool {
		url := lowerHost(s.URL)
		return names[s.Name] ||
			url != "" && slices.ContainsFunc(urls, func(re *regexp.Regexp) bool { return re.MatchString(url) }) ||
			slices.ContainsFunc(commands, func(c []string) bool { return slices.Equal(c, s.Command) })
	}
}

// lowerHost writes the scheme and host of a URL or URL pattern in lower case.
func lowerHost(url string) string {
	end := len(url)
	if scheme := strings.Index(url, "://"); scheme >= 0 {
		if slash := strings.Index(url[scheme+3:], "/"); slash >= 0 {
			end = scheme + 3 + slash
		}
	}
	return strings.ToLower(url[:end]) + url[end:]
}
