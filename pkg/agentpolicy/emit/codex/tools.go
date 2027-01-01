package codex

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// mcp writes the servers to set up, and the list of allowed ones. Codex
// allows a server by its name together with its URL or command. The policy can
// name it by both, or by one of the three.
func (c *compiler) mcp() {
	m := emit.EnforcedMCP(c.policy)
	if m == nil {
		return
	}
	const allowField = "mcp.allow"
	denied, later := emit.MatchServers(m.Deny), emit.MatchServers(emit.RecordedDeny(c.policy))
	var required []agentpolicy.MCPServer // without the denied ones
	for _, s := range m.Required {
		if denied(s) {
			c.out.Partial("mcp.required", fmt.Sprintf(emit.DeniedServer, s.Name))
			continue
		}
		if later(s) {
			c.out.Warn(emit.WarnRequires, "mcp.required", fmt.Sprintf(emit.DeniedLater, s.Name))
		}
		required = append(required, s)
		server := settings{}
		if s.URL != "" {
			server["url"] = s.URL
		} else {
			server["command"] = s.Command[0]
			if len(s.Command) > 1 {
				server["args"] = s.Command[1:]
			}
		}
		c.main.config.table("mcp_servers")[s.Name] = server
	}
	if len(required) > 0 {
		c.Wrote("mcp.required", m.Enforcement)
	}
	if m.Allow == nil {
		if c.Locks(m.Section) && m.Required == nil && m.Deny == nil {
			c.NothingSet("mcp")
		}
		return
	}
	if !c.Managed() {
		return
	}

	setUp := map[string]bool{}
	for _, s := range m.Required {
		setUp[s.Name] = true
	}
	allowed := settings{}
	var byName []string // the names that are allowed at any URL
	pairs := map[string][]agentpolicy.MCPMatch{}
	for _, a := range m.Allow {
		switch {
		case a.Name != "" && (a.URL != "" || a.Command != nil):
			if !denied(agentpolicy.MCPServer(a)) {
				pairs[a.Name] = append(pairs[a.Name], a)
			}
		case a.Name == "":
			if !slices.ContainsFunc(m.Required, emit.MatchServers([]agentpolicy.MCPMatch{a})) {
				c.out.Partial(allowField, fmt.Sprintf("%s is left out, so Codex blocks it: Codex allows a server only by its name, and this entry has none.", describe(a)))
			}
		case !denied(agentpolicy.MCPServer{Name: a.Name}):
			allowed[a.Name] = settings{"identity": settings{"url": settings{"match": "regex", "expression": ".*"}}}
			if !setUp[a.Name] {
				byName = append(byName, a.Name)
				c.out.Warn(emit.WarnNotEnforced, allowField, fmt.Sprintf("The user can give any remote server the allowed name %s. To prevent that, add the server's URL to the entry. The name does not allow a local command.", a.Name))
			}
		}
	}
	slices.Sort(byName)
	byName = slices.Compact(byName)
	for _, name := range slices.Sorted(maps.Keys(pairs)) {
		var set []agentpolicy.MCPServer
		if i := slices.IndexFunc(required, func(s agentpolicy.MCPServer) bool { return s.Name == name }); i >= 0 {
			set = required[i : i+1]
		}
		_, anyURL := allowed[name]
		id, left := identityOf(pairs[name], anyURL, set)
		if !anyURL {
			allowed[name] = settings{"identity": id}
		}
		for _, a := range left {
			c.out.Partial(allowField, fmt.Sprintf("%s is left out for the name %s, so Codex blocks it: for each name, Codex allows either URLs or one command, and a server that the policy sets up only as it is set up.", describe(a), name))
		}
	}
	// A server the policy sets up is allowed as it is set up.
	for _, s := range m.Required {
		if denied(s) {
			delete(allowed, s.Name)
			continue
		}
		allowed[s.Name] = settings{"identity": identity(s)}
	}
	open := false
	for _, d := range m.Deny {
		if d.URL == "" {
			continue
		}
		names := slices.Clone(byName)
		for name, list := range pairs {
			if !setUp[name] && slices.ContainsFunc(list, func(a agentpolicy.MCPMatch) bool { return a.URL != "" && emit.URLsOverlap(a.URL, d.URL) }) {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			continue
		}
		open = true
		slices.Sort(names)
		names = slices.Compact(names)
		more := ""
		if len(names) > 5 { // the names are in one warning per entry
			names, more = names[:5], fmt.Sprintf(" and %d more", len(names)-5)
		}
		c.out.Warn(emit.WarnNotEnforced, "mcp.deny", fmt.Sprintf("The user can still add the URL %s, which this entry forbids, under a name the policy allows: %s.", d.URL, strings.Join(names, ", ")+more))
	}
	if m.Deny != nil && !open {
		c.out.Blocked("mcp.deny")
	}
	// Empty, it blocks every server.
	c.main.requirements["mcp_servers"] = allowed
	// Codex has a list of its own for the servers of each plugin.
	// https://learn.chatgpt.com/docs/config-file/config-reference#requirementstoml
	switch {
	case len(allowed) == 0:
	case c.Locks(m.Section):
		c.main.requirements.table("features")["plugins"] = false
		c.out.Warn(emit.WarnRequires, "", "A locked list of allowed MCP servers blocks every Codex plugin. To allow plugins, leave the MCP section on default.")
	default:
		c.out.Warn(emit.WarnRequires, "", "The user cannot change the list of allowed MCP servers, but can still install Codex plugins, and the list does not cover the MCP servers of a plugin. To block plugins, lock the MCP section.")
	}
	c.Wrote(allowField, m.Enforcement)
}

func describe(m agentpolicy.MCPMatch) string {
	if m.URL != "" {
		return "The URL " + m.URL
	}
	return "The command " + strings.Join(m.Command, " ")
}

// identityOf is what the entries of one name allow: any of their URLs, or else
// the first command. left are those that Codex blocks. anyURL means that another
// entry allows the name at every URL, and set is the server of that name that
// the policy sets up, if any.
func identityOf(list []agentpolicy.MCPMatch, anyURL bool, set []agentpolicy.MCPServer) (id settings, left []agentpolicy.MCPMatch) {
	var urls []string
	for _, a := range list {
		switch {
		case len(set) > 0:
			if !emit.MatchServers([]agentpolicy.MCPMatch{a})(set[0]) {
				left = append(left, a)
			}
		case a.URL != "":
			urls = append(urls, permission.LowerHost(a.URL)) // as users write it
		}
	}
	if len(set) > 0 {
		return identity(set[0]), left
	}
	for _, a := range list {
		switch {
		case a.Command == nil:
		case anyURL || len(urls) > 0:
			left = append(left, a)
		case id == nil:
			id = identity(agentpolicy.MCPServer(a))
		default:
			left = append(left, a)
		}
	}
	switch {
	case len(urls) == 1 && !strings.Contains(urls[0], "*"):
		id = settings{"url": urls[0]}
	case len(urls) > 0:
		for i, u := range urls {
			urls[i] = allowExpression(u)
		}
		id = settings{"url": settings{"match": "regex", "expression": strings.Join(urls, "|")}}
	}
	return id, left
}

// allowExpression is an allowed URL pattern as a regular expression. In the host,
// a * stands for characters of a host name or port. In the path it stands for
// anything but a % and two dots in a row, and for a query only at the end of
// the pattern.
func allowExpression(pattern string) string {
	path := len(pattern)
	if host := strings.Index(pattern, "://") + len("://"); strings.Contains(pattern[host:], "/") {
		path = host + strings.Index(pattern[host:], "/")
	}
	var b strings.Builder
	b.WriteString("^" + strings.ReplaceAll(regexp.QuoteMeta(pattern[:path]), `\*`, `[^/?#@\\]*`))
	parts := stars.Split(pattern[path:], -1)
	for i, text := range parts {
		b.WriteString(regexp.QuoteMeta(text))
		if i == len(parts)-1 {
			break
		}
		next := parts[i+1]
		char := `[^.%\\\x00-\x20?#]`
		if next == "" { // only after the last *
			char = `[^.%\\\x00-\x20]`
		}
		// No dot next to one of the pattern.
		switch before, after := strings.HasSuffix(text, "."), strings.HasPrefix(next, "."); {
		case before && after:
			b.WriteString(char + `(?:\.?` + char + `)*`)
		case before:
			b.WriteString(`(?:` + char + `(?:\.?` + char + `)*\.?)?`)
		case after:
			b.WriteString(`(?:\.?` + char + `)*`)
		default:
			b.WriteString(`(?:\.?` + char + `)*\.?`)
		}
	}
	return b.String() + "$"
}

var stars = regexp.MustCompile(`\*+`)

func identity(s agentpolicy.MCPServer) settings {
	if s.URL != "" {
		return settings{"url": s.URL}
	}
	args := []settings{}
	for _, a := range s.Command[1:] {
		args = append(args, settings{"match": "exact", "value": a})
	}
	return settings{"command": settings{"executable": s.Command[0], "args": args}}
}

// permissions writes the ask and deny rules. In requirements.toml Codex has
// rules for the start of a command line and for paths that may not be read.
func (c *compiler) permissions() {
	p := c.policy.Permissions
	if p == nil || !c.Managed() {
		return
	}
	if c.Locks(p.Section) && p.Allow == nil && p.Ask == nil && p.Deny == nil {
		c.NothingSet("permissions")
		return
	}
	var prefixes []settings
	glob := false
	for _, l := range []struct {
		field    emit.Field
		decision string
		rules    []string
	}{{"permissions.deny", "forbidden", p.Deny}, {"permissions.ask", "prompt", p.Ask}} {
		written := 0
		for _, raw := range l.rules {
			r, err := permission.Parse(raw)
			if err != nil {
				continue // a parsed policy has none
			}
			// Codex has no rules of this kind.
			none := func(what string) {
				can := "do what this rule forbids"
				if l.decision == "prompt" {
					can = "do this without asking"
				}
				c.out.Warn(emit.WarnNotEnforced, l.field, fmt.Sprintf("%s has no effect: Codex has no managed rules %s the agent can still %s.", raw, what, can))
			}
			skip := func(why string) { c.out.Unenforced(l.field, fmt.Sprintf("%s is left out: %s", raw, why)) }
			switch {
			case r.Kind == permission.Shell:
				words, exact, ok := prefix(r.Pattern)
				if !ok {
					skip("Codex compares whole words from the start of the command, so only a * at the end has an equivalent.")
					continue
				}
				if exact {
					c.out.Partial(l.field, fmt.Sprintf("%s also applies when more arguments follow.", raw))
				}
				var pattern []settings
				for _, w := range words {
					pattern = append(pattern, settings{"token": w})
				}
				prefixes = append(prefixes, settings{
					"pattern": pattern, "decision": l.decision, "justification": "Set by your organization's policy.",
				})
			case r.Kind == permission.Read && l.decision == "forbidden":
				path, inWorkspace, ok := unreadablePath(r.Pattern)
				if !ok {
					skip("Codex on Linux does not start with a pattern that searches the whole disk.")
					continue
				}
				glob = glob || strings.Contains(path, "*")
				if inWorkspace {
					c.workspaceDeny[path] = "deny"
				} else {
					c.unreadable = append(c.unreadable, path)
				}
			case r.Kind == permission.MCP:
				none("for the tools of MCP servers, so")
				continue
			case r.Kind == permission.Write:
				none("for writing files. Unless its sandbox prevents it,")
				continue
			default:
				none("that ask before it reads a file, so")
				continue
			}
			written++
		}
		if written > 0 || l.rules != nil && len(l.rules) == 0 {
			c.Wrote(l.field, p.Enforcement)
		}
	}
	if len(prefixes) > 0 {
		c.main.requirements["rules"] = settings{"prefix_rules": prefixes}
	}
	if len(c.unreadable) > 0 {
		c.main.requirements.table("permissions")["filesystem"] = settings{"deny_read": c.unreadable}
	}
	if glob {
		c.out.Warn(emit.WarnRequires, "permissions.deny", "Codex on Linux searches the folder before the * for files to block, and does not start if the user cannot read one of its subfolders.")
	}
	if s := c.policy.Sandbox; s != nil && s.Mode == agentpolicy.SandboxOff && len(c.unreadable)+len(c.workspaceDeny) > 0 {
		c.out.Warn(emit.WarnRequires, "permissions.deny", "Codex keeps its sandbox on to enforce the denied paths, although the policy turns it off.")
	}
}

// unreadablePath returns the path as Codex takes it, and whether it is in the
// workspace. Codex on Linux cannot search from the root of the disk.
func unreadablePath(pattern string) (path string, inWorkspace, ok bool) {
	path = pattern
	// A folder covers what is in it, also what is added later.
	if dir, found := strings.CutSuffix(path, "/**"); found && dir != "" && !strings.Contains(dir, "*") {
		path = dir
	}
	switch {
	case strings.HasPrefix(path, "/"):
		first, _, _ := strings.Cut(path[1:], "/")
		return path, false, !strings.Contains(first, "*")
	case path == "~", strings.HasPrefix(path, "~/"):
		return path, false, true
	}
	return path, true, true
}

// prefix splits a command pattern into its words. exact means that the
// pattern ends there, which Codex cannot say.
func prefix(pattern string) (words []string, exact, ok bool) {
	rest, open := strings.CutSuffix(pattern, " *")
	// Codex splits the command like a shell, so a word with one of these
	// would never match.
	if strings.ContainsAny(rest, "*\"'\\`$|&;<>()#{}[]~?\n") {
		return nil, false, false
	}
	return strings.Fields(rest), !open, true
}
