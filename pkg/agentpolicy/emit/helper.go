package emit

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
)

// Command is a program and its arguments.
type Command []string

// Shell is the command for agents that hand it to a shell. The arguments of
// TokenCommand have no character that is special inside double quotes, which
// both POSIX shells and cmd.exe know.
func (c Command) Shell() string {
	out := make([]string, len(c))
	for i, arg := range c {
		out[i] = arg
		if !plainArg.MatchString(arg) {
			out[i] = `"` + arg + `"`
		}
	}
	return strings.Join(out, " ")
}

var (
	plainArg  = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	agentSlug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	// studioURL allows no character that a shell gives a meaning in double
	// quotes: no quote, $, `, \, !, %, space or control character.
	studioURL = regexp.MustCompile(`^https?://[A-Za-z0-9.:\[\]-]+(/[A-Za-z0-9._~-]+)*$`)
)

// TokenCommand is the command that prints a gateway token for in.AgentType,
// for agents that get their credential from a helper. An administrator
// enters the URL and a shell may run the result, so both inputs are checked
// strictly.
func TokenCommand(in Input) (Command, error) {
	if !agentSlug.MatchString(in.AgentSlug) {
		return nil, fmt.Errorf("the token helper needs the agent type's slug, not %q", in.AgentSlug)
	}
	studio := strings.TrimSuffix(in.StudioURL, "/")
	u, err := url.Parse(studio)
	if err != nil || !studioURL.MatchString(studio) || u.Hostname() == "" {
		return nil, errors.New("the token helper needs Studio's base URL, such as https://studio.example.com or https://example.com/studio")
	}
	if u.Scheme != "https" && !Loopback(u.Hostname()) {
		return nil, errors.New("Studio's base URL must use https")
	}
	if strings.HasSuffix(u.Path, "/"+in.AgentSlug) {
		return nil, fmt.Errorf("Studio's base URL must not have the agent type's path (/%s)", in.AgentSlug)
	}
	return Command{"tyk-ai", "token", "--agent", in.AgentSlug, "--studio", studio}, nil
}

// Loopback reports whether host, without a port, is this machine.
func Loopback(host string) bool {
	a, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && a.IsLoopback()
}
