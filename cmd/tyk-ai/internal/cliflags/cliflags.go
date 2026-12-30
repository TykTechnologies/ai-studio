// Package cliflags is the --agent and --studio flags every tyk-ai command
// takes, and the one way their values are checked and normalized.
package cliflags

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"net/url"
	"path"
	"slices"
	"strings"
)

// Agents are the agent types Studio has a sign-in client for, as they appear
// in its /x/{agent}/ paths (models.AgentTypeSlug).
var Agents = []string{"claude-code", "codex", "opencode", "grok-build", "copilot", "gemini-cli", "generic"}

// DefaultAgent is the agent when --agent is not given.
const DefaultAgent = "generic"

// Target is what a command is about: one agent at one Studio.
type Target struct {
	Agent string
	// Studio is the normalized base URL, "" when --studio was not given.
	Studio string
}

// Flags are the flags of a command, before Target checks them.
type Flags struct{ agent, studio string }

// Register adds --agent and --studio to fs.
func Register(fs *flag.FlagSet) *Flags {
	f := &Flags{}
	fs.StringVar(&f.agent, "agent", DefaultAgent, "the coding agent: "+strings.Join(Agents, ", "))
	fs.StringVar(&f.studio, "studio", "", "the base URL of AI Studio, such as https://studio.example.com")
	return f
}

// Target checks and normalizes the flags once they are parsed.
func (f *Flags) Target() (Target, error) {
	if !slices.Contains(Agents, f.agent) {
		return Target{}, fmt.Errorf("unknown --agent %q; use one of %s", f.agent, strings.Join(Agents, ", "))
	}
	t := Target{Agent: f.agent}
	if f.studio == "" {
		return t, nil
	}
	var err error
	t.Studio, err = NormalizeStudio(f.studio)
	return t, err
}

// NormalizeStudio returns the one spelling of a Studio base URL: lower-case
// scheme and host, no default port, no trailing slash. It accepts https, and
// http for a loopback address only.
func NormalizeStudio(raw string) (string, error) { return StudioFrom("--studio", raw) }

// StudioFrom is NormalizeStudio for a value that errors call name.
func StudioFrom(name, raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", errors.New(name + " is not a URL")
	}
	scheme, host, port := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	switch {
	case host == "" || u.Opaque != "" || (scheme != "https" && scheme != "http"):
		return "", errors.New(name + " must be a full URL, such as https://studio.example.com")
	case u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "":
		return "", errors.New(name + " must be a base URL only: no user, query or fragment")
	case scheme == "http" && !IsLoopback(host):
		return "", errors.New(name + " must use https; http is accepted for a loopback address only")
	}
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		port = ""
	}
	base := strings.TrimRight(path.Clean("/"+u.EscapedPath()), "/")
	if base == "/x" || strings.HasPrefix(base, "/x/") || strings.Contains(base, "/x/") {
		return "", errors.New(name + " is the base URL of AI Studio, without /x/{agent}")
	}
	if port != "" {
		host = net.JoinHostPort(host, port)
	} else if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host + base, nil
}

// IsLoopback reports whether host is this machine.
func IsLoopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || (ip != nil && ip.IsLoopback())
}

// Command is the tyk-ai command line for t, for messages.
func (t Target) Command(name string) string {
	s := "tyk-ai " + name + " --agent " + t.Agent
	if t.Studio == "" {
		return s + " --studio <url>"
	}
	return s + ` --studio "` + t.Studio + `"`
}
