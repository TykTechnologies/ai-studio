// Package permission parses the neutral permission rules of coding-agent
// policies, which emitters translate into each agent's own syntax:
//
//	shell:git push *     a shell command line
//	read:**/.env         a file the agent reads
//	write:~/.ssh/**      a file the agent writes or edits
//	mcp:jira/delete_*    a tool of an MCP server
//
// "*" is the only wildcard and nothing escapes it. In a shell or MCP
// pattern it matches any run of characters. In a path it stays within one
// segment, and "**" as a whole segment matches any number of segments. A
// pattern matches the whole value, case-sensitively.
//
// Which rule wins is up to the policy that lists them. This package only
// depends on the standard library, so that a command line client can embed
// it.
package permission

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kind is what a rule applies to.
type Kind string

const (
	Shell Kind = "shell"
	Read  Kind = "read"
	Write Kind = "write"
	MCP   Kind = "mcp"
)

// MaxLength is the longest rule accepted, in bytes.
const MaxLength = 1024

// Rule is a parsed permission rule.
type Rule struct {
	Kind Kind
	// Pattern is the command or path pattern; for an MCP rule it is
	// Server + "/" + Tool.
	Pattern string
	// Server and Tool are set for MCP rules only.
	Server, Tool string
}

// String is the rule as written.
func (r Rule) String() string { return string(r.Kind) + ":" + r.Pattern }

// Parse parses one rule.
func Parse(s string) (Rule, error) {
	if len(s) > MaxLength {
		return Rule{}, fmt.Errorf("permission rule is longer than %d bytes", MaxLength)
	}
	if !utf8.ValidString(s) || strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return Rule{}, fmt.Errorf("permission rule %q contains characters that are not printable", s)
	}
	kind, pattern, ok := strings.Cut(s, ":")
	if !ok {
		return Rule{}, fmt.Errorf("permission rule %q has no kind: write it as shell:, read:, write: or mcp:", s)
	}
	if pattern == "" || strings.TrimSpace(pattern) != pattern {
		return Rule{}, fmt.Errorf("permission rule %q: the pattern must not be empty or start or end with a space", s)
	}
	r := Rule{Kind: Kind(kind), Pattern: pattern}
	var err error
	switch r.Kind {
	case Shell:
	case Read, Write:
		err = checkPath(pattern)
	case MCP:
		r.Server, r.Tool, err = splitMCP(pattern)
	default:
		err = fmt.Errorf("unknown kind %q: use shell, read, write or mcp", kind)
	}
	if err != nil {
		return Rule{}, fmt.Errorf("permission rule %q: %w", s, err)
	}
	return r, nil
}

// checkPath refuses paths that agents would read differently: another
// wildcard syntax, or a pattern that no cleaned path can match.
func checkPath(p string) error {
	if i := strings.IndexAny(p, `?[]{}!\`); i >= 0 {
		return fmt.Errorf("%q is not allowed in a path: * and ** are the only wildcards, and / separates segments", p[i:i+1])
	}
	segments := strings.Split(strings.TrimPrefix(p, "/"), "/")
	for i, seg := range segments {
		switch {
		case seg == "":
			return fmt.Errorf("the path has an empty segment; end it with /** to match a directory's contents")
		case seg == "." || seg == "..":
			return fmt.Errorf("the path must not contain %q segments", seg)
		case seg != "**" && strings.Contains(seg, "**"):
			return fmt.Errorf("** must be a whole path segment")
		case strings.HasPrefix(seg, "~") && (i > 0 || seg != "~" || strings.HasPrefix(p, "/")):
			return fmt.Errorf("~ is only allowed as the first segment, for the user's home directory")
		}
	}
	return nil
}

func splitMCP(p string) (server, tool string, err error) {
	server, tool, ok := strings.Cut(p, "/")
	if !ok || !mcpName(tool) {
		return "", "", fmt.Errorf("write an MCP rule as mcp:<server>/<tool>, with letters, digits, '_', '-', '.' and * in the names")
	}
	// Agents match the server by name before looking at its tools, so a
	// partial wildcard would have no translation.
	if server != "*" && (!mcpName(server) || strings.Contains(server, "*")) {
		return "", "", fmt.Errorf("the MCP server must be a plain name or *")
	}
	return server, tool, nil
}

func mcpName(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-.*", r))
	})
}
