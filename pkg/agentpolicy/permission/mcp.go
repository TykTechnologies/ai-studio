package permission

import (
	"regexp"
	"slices"
	"strings"
)

// ServerAddress returns a function that reports whether the URL pattern or,
// without one, the command of a policy's MCP entry is that of a server. In the
// pattern, * stands for any characters, and the host may be in any case. It is
// compiled once. Names are up to the caller: agents do not all spell them alike.
func ServerAddress(pattern string, command []string) func(url string, command []string) bool {
	if pattern == "" {
		return func(_ string, c []string) bool { return slices.Equal(command, c) }
	}
	re := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(LowerHost(pattern)), `\*`, ".*") + "$")
	return func(url string, _ []string) bool { return url != "" && re.MatchString(LowerHost(url)) }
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
