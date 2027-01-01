package copilot

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// variable reports whether the client would replace a part of an address or an
// argument with a variable of the user's environment: it does so for $NAME and
// for ${NAME}, in its servers and in the lists of them, but not in names.
func variable(text string) bool { return strings.Contains(text, "$") }

// required writes the user's mcp-config.json.
func (c *compiler) required() {
	const field = "mcp.required"
	m := emit.EnforcedMCP(c.policy)
	if m == nil || m.Required == nil {
		return
	}
	denied, later := emit.MatchServers(m.Deny), emit.MatchServers(emit.RecordedDeny(c.policy))
	servers := settings{}
	for _, s := range m.Required {
		switch {
		case denied(s):
			c.out.Partial(field, fmt.Sprintf(emit.DeniedServer, s.Name))
		case variable(s.URL) || slices.ContainsFunc(s.Command, variable):
			c.out.Partial(field, fmt.Sprintf("%s is left out: Copilot would read the $ in it as a variable.", s.Name))
		case s.URL != "":
			servers[s.Name] = settings{"type": "http", "url": s.URL, "tools": []string{"*"}}
		default:
			servers[s.Name] = settings{"type": "local", "command": s.Command[0], "args": s.Command[1:], "tools": []string{"*"}}
		}
		if servers[s.Name] != nil && later(s) {
			c.out.Warn(emit.WarnRequires, field, fmt.Sprintf(emit.DeniedLater, s.Name))
		}
	}
	if len(servers) > 0 {
		c.servers["mcpServers"] = servers
		c.Wrote(field, m.Enforcement)
	}
}

const allowField, denyField emit.Field = "mcp.allow", "mcp.deny"

// mcp writes which servers the user can load. The setting
// allowManagedMcpServersOnly is left out: in our runs of the CLI it blocked
// the servers that the list allows, and without it the user could not add to
// the list either.
func (c *compiler) mcp() {
	m := emit.EnforcedMCP(c.policy)
	if m == nil {
		return
	}
	if c.Locks(m.Section) && m.Allow == nil && m.Deny == nil && m.Required == nil {
		c.NothingSet("mcp")
		return
	}
	left := c.out.Unenforced
	if m.Allow != nil {
		entries := c.matches(allowField, m.Allow, c.out.Partial)
		if len(entries) == 0 {
			left = c.out.Partial // no server is allowed
		}
		c.main["allowedMcpServers"] = entries
		c.Wrote(allowField, m.Enforcement)
		c.warnNames(m.Allow)
		c.out.Warn(emit.WarnNotEnforced, allowField, "Users who are signed in to GitHub can still use GitHub's own MCP server, which Copilot does not check against the list.")
	}
	if m.Deny != nil {
		if denied := c.matches(denyField, m.Deny, left); len(denied) > 0 {
			c.main["deniedMcpServers"] = denied
			c.Wrote(denyField, m.Enforcement)
		}
		if m.Allow == nil && slices.ContainsFunc(m.Deny, func(d agentpolicy.MCPMatch) bool { return d.Name != "" }) {
			c.out.Warn(emit.WarnNotEnforced, denyField, "The user can still add a server that is denied by its name under another name. To prevent that, deny its URL or command, or list the allowed servers.")
		}
	}
}

// matches never returns nil: an empty allowlist allows no server. left warns
// about an entry that is left out. An entry has exactly one key, or the client
// refuses to start.
func (c *compiler) matches(f emit.Field, in []agentpolicy.MCPMatch, left func(emit.Field, string)) []settings {
	out := []settings{}
	named := false
	for _, m := range in {
		if m.Name != "" && (m.URL != "" || m.Command != nil) {
			named, m.Name = true, ""
		}
		switch {
		case m.Name != "":
			out = append(out, settings{"serverName": m.Name})
		case variable(m.URL):
			left(f, fmt.Sprintf("%s is left out: Copilot would read the $ in it as a variable.", m.URL))
		case m.URL != "":
			patterns := []string{m.URL}
			if f == denyField {
				patterns = anyPath(m.URL)
			}
			for _, pattern := range patterns {
				out = append(out, settings{"serverUrl": pattern})
			}
		case slices.ContainsFunc(m.Command, variable):
			left(f, fmt.Sprintf("The command %s is left out: Copilot would read the $ in it as a variable.", strings.Join(m.Command, " ")))
		default:
			out = append(out, settings{"serverCommand": m.Command})
		}
	}
	if named {
		// The policy's schema has no such entry in deny.
		c.out.Warn(emit.WarnNotEnforced, allowField, "Copilot checks the URL or command of an allowed server, but not the name next to it, so the user can still add the server under another name.")
	}
	return out
}

// anyPath returns the URL patterns that match what pattern does. In Copilot a
// * in the host does not match a /, so where text follows the *, a second
// pattern has that text in the path. An allowed URL does without: it is the
// host that such a pattern means.
func anyPath(pattern string) []string {
	out := []string{pattern}
	host := strings.Index(pattern, "://") + len("://")
	for i := host; i < len(pattern) && pattern[i] != '/'; i++ {
		if rest := pattern[i+1:]; pattern[i] == '*' && rest != "" && !strings.HasPrefix(rest, "/*") {
			out = append(out, pattern[:i+1]+"/*"+rest)
		}
	}
	return out
}

// warnNames warns about names in the allowlist, which are weaker than they
// look: the user picks a server's name.
func (c *compiler) warnNames(allow []agentpolicy.MCPMatch) {
	var name, url, command bool
	for _, m := range allow {
		name = name || m.URL == "" && m.Command == nil
		url = url || m.URL != ""
		command = command || m.Command != nil
	}
	if !name {
		return
	}
	code, msg := emit.WarnNotEnforced, "The user can still add any server under an allowed name. Allow servers by URL or command instead."
	switch {
	case url && command:
		code, msg = emit.WarnPartial, "Copilot ignores the names, because the list also has URLs and commands."
	case url:
		msg = "Copilot ignores the names for remote servers, because the list also has URLs, and the user can still add any local server under an allowed name."
	case command:
		msg = "Copilot ignores the names for local servers, because the list also has commands, and the user can still add any remote server under an allowed name."
	}
	c.out.Warn(code, allowField, msg)
}

// permissions writes the rules. With any of them, the client asks before
// everything that no rule matches, also where the user allows everything.
func (c *compiler) permissions() error {
	p := c.policy.Permissions
	if p == nil {
		return nil
	}
	perms := settings{}
	var first, last emit.Field
	for _, l := range []struct {
		name  string
		rules []string
	}{{"allow", p.Allow}, {"ask", p.Ask}, {"deny", p.Deny}} {
		field := emit.Field("permissions." + l.name)
		allow := l.name == "allow"
		var rules []string
		commands, files, anchored, tools := false, false, false, false
		for _, raw := range l.rules {
			r, err := permission.Parse(raw)
			if err != nil {
				return err
			}
			if r.Kind == permission.MCP {
				tools = true
				continue
			}
			translated, problem := translate(r, allow)
			switch message := raw + ": " + problem; {
			case problem == "":
			case translated == nil:
				c.out.Unenforced(field, message)
			default:
				c.out.Partial(field, message)
			}
			for _, t := range translated {
				if !slices.Contains(rules, t) {
					rules = append(rules, t)
				}
			}
			if translated != nil {
				commands = commands || r.Kind == permission.Shell
				files = files || r.Kind != permission.Shell
				anchored = anchored || r.Kind != permission.Shell && relative(r.Pattern)
			}
		}
		if tools && allow {
			c.out.Partial(field, "Rules for the tools of MCP servers are left out: GitHub documents no such rules for Copilot.")
		} else if tools {
			c.out.Warn(emit.WarnNotEnforced, field, "The agent can still do what the policy forbids here with the tools of MCP servers, because GitHub documents no rules for them. List the allowed MCP servers instead.")
		}
		if rules == nil {
			continue
		}
		perms[l.name] = rules
		c.Wrote(field, p.Enforcement)
		if first == "" {
			first = field
		}
		last = field
		if allow && (slices.Contains(p.Allow, "read:**") || slices.Contains(p.Allow, "write:**")) {
			c.out.Partial(field, "** is only the project here, so Copilot still asks about files outside it.")
		}
		if commands && l.name == "deny" {
			c.out.Warn(emit.WarnRequires, field, "Copilot compares the text of a command. Where the same command is written in another way, such as with bash -c, it asks the user.")
		}
		if files && l.name == "deny" {
			c.out.Warn(emit.WarnRequires, field, "Copilot applies file rules to its file tools, and to shell commands whose files it recognizes, such as cat or >. Before other commands it asks the user.")
		}
		if anchored {
			c.out.Warn(emit.WarnRequires, field, "Copilot compares paths of the project from the folder that it was started in. If the user starts it in a folder below, it asks them instead.")
		}
	}
	if first != "" {
		c.out.Warn(emit.WarnMayFail, first, "With any permission rule, Copilot asks the user before every command, file access and call of an MCP server's tool that no rule allows, whatever they allowed before. For MCP servers there is no such rule, so it always asks. Where nobody can answer, such as with copilot -p in CI, it refuses these.")
		// The rules do not cover what an extension's own code does.
		c.main["strictPluginOnlyCustomization"] = []string{"extensions"}
		c.out.Warn(emit.WarnMayFail, last, "With any permission rule, Copilot only runs extensions that come from plugins, because the rules do not cover the code of extensions. Developers can no longer use extensions of their own or of a repository, nor dynamic workflows that Copilot writes. Extensions from the VS Code Marketplace are something else and stay. The code of extensions from plugins is still not covered.")
	}
	if c.Locks(p.Section) {
		// Without rules, these keep the client's own questions.
		perms["disableBypassPermissionsMode"], perms["disableAssistedPermissionsMode"] = "disable", true
		if p.Allow == nil && p.Ask == nil && p.Deny == nil {
			c.out.Lock("permissions")
		}
	}
	if len(perms) > 0 {
		c.main["permissions"] = perms
	}
	return nil
}

// relative reports whether a path pattern is for a place in the project.
func relative(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return first != "" && first != "~" && first != "**"
}

// parentheses is what becomes a wildcard. The client refuses to start if a
// rule has one inside.
var parentheses = regexp.MustCompile(`[()*]*[()][()*]*`)

// translate gives a rule in Copilot's syntax. The problem is why there is
// none, or how the result differs. An allow rule that would grant more than
// the policy does is left out.
func translate(r permission.Rule, allow bool) (rules []string, problem string) {
	pattern := r.Pattern
	if strings.ContainsAny(pattern, "()") {
		if allow {
			return nil, "left out, because Copilot's rules cannot contain parentheses."
		}
		if pattern = parentheses.ReplaceAllString(pattern, "*"); strings.Trim(pattern, "*/~ ") == "" {
			return nil, "left out, because Copilot's rules cannot contain parentheses, and without them the rule would match everything."
		}
		problem = "applies to more than it says: Copilot's rules cannot contain parentheses, so any text matches there."
	}
	if r.Kind == permission.Shell {
		if strings.HasSuffix(pattern, ":*") {
			// ":*" at the end means " *" to the client.
			pattern += "*"
		}
		rules = []string{"Shell(" + pattern + ")"}
		if !allow {
			// Its commands are in any case.
			rules = append(rules, "PowerShell("+pattern+")")
		}
		return rules, problem
	}
	tool := "Read"
	if r.Kind == permission.Write {
		tool = "Edit"
	}
	first, _, _ := strings.Cut(pattern, "/")
	switch {
	case first == "~", first == "**" && !allow: // ** is any folder, also outside the project
	default:
		// One slash is the project, and two the root. Without one, the
		// pattern matches in every folder.
		pattern = "/" + pattern
	}
	return []string{tool + "(" + pattern + ")"}, problem
}
