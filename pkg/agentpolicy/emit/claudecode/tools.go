package claudecode

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// serverName is what Claude Code allows in the name of an MCP server.
var serverName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func (c *compiler) mcp() {
	m := emit.EnforcedMCP(c.policy)
	if m == nil {
		return
	}
	if c.Locks(m.Section) && m.Allow == nil && m.Deny == nil && m.Required == nil {
		c.NothingSet("mcp")
	} else if c.Locks(m.Section) {
		c.guarded = true
	}
	left := c.out.Unenforced
	if m.Allow != nil {
		entries := c.matches("mcp.allow", m.Allow, c.out.Partial)
		if len(entries) == 0 {
			left = c.out.Partial // no server is allowed
		}
		c.main["allowedMcpServers"] = entries
		if c.Locks(m.Section) {
			c.main["allowManagedMcpServersOnly"] = true
		}
		c.Wrote("mcp.allow", m.Enforcement)
		c.warnNames(m.Allow)
	}
	if m.Deny != nil {
		denied := c.matches("mcp.deny", m.Deny, left)
		c.main["deniedMcpServers"] = denied
		c.listed = c.listed || c.Managed() && len(denied) > 0
		if len(denied) > 0 || len(m.Deny) == 0 {
			c.Wrote("mcp.deny", m.Enforcement)
		}
		if m.Allow == nil && slices.ContainsFunc(m.Deny, func(d agentpolicy.MCPMatch) bool { return d.Name != "" }) {
			c.out.Warn(emit.WarnNotEnforced, "mcp.deny", "The user can still add a server that is denied by its name under another name. To prevent that, deny its URL or command, or list the allowed servers.")
		}
	}
	if m.Required != nil && c.Managed() {
		servers := settings{}
		denied, later := emit.MatchServers(anyPath(m.Deny)), emit.MatchServers(anyPath(emit.RecordedDeny(c.policy)))
		for _, s := range m.Required {
			switch {
			case denied(s):
				c.out.Partial("mcp.required", fmt.Sprintf(emit.DeniedServer, s.Name))
			case !serverName.MatchString(s.Name):
				c.out.Partial("mcp.required", fmt.Sprintf("%s is left out: Claude Code allows no dot in a server's name.", s.Name))
			case !strings.HasPrefix(s.URL, "https://") || strings.Contains(s.URL, "${"):
				c.out.Partial("mcp.required", fmt.Sprintf("%s is left out: managed settings can only provide servers with an https URL.", s.Name))
			default:
				servers[s.Name] = settings{"type": "http", "url": s.URL}
				if later(s) {
					c.out.Warn(emit.WarnRequires, "mcp.required", fmt.Sprintf(emit.DeniedLater, s.Name))
				}
			}
		}
		if len(servers) > 0 {
			c.main["managedMcpServers"] = servers
		}
		if len(servers) > 0 || len(m.Required) == 0 {
			c.Wrote("mcp.required", m.Enforcement)
		}
	}
}

// anyPath adds what a URL without a path also matches in Claude Code: every
// path (https://code.claude.com/docs/en/managed-mcp#how-serverurl-entries-match).
func anyPath(list []agentpolicy.MCPMatch) []agentpolicy.MCPMatch {
	out := slices.Clone(list)
	for _, m := range list {
		if _, rest, _ := strings.Cut(m.URL, "://"); m.URL != "" && !strings.Contains(rest, "/") {
			out = append(out, agentpolicy.MCPMatch{URL: m.URL + "/*"})
		}
	}
	return out
}

// matches never returns nil: an empty allowlist allows no server. left warns
// about an entry that is left out.
func (c *compiler) matches(f emit.Field, in []agentpolicy.MCPMatch, left func(emit.Field, string)) []settings {
	out := []settings{}
	named := false
	for _, m := range in {
		if m.Name != "" && (m.URL != "" || m.Command != nil) {
			named, m.Name = true, "" // an entry has one key
		}
		switch {
		case m.Name != "" && f == "mcp.allow" && !serverName.MatchString(m.Name):
			// Denied names may have any character.
			left(f, fmt.Sprintf("The name %s is left out: Claude Code allows no dot in a server's name.", m.Name))
		case m.Name != "":
			out = append(out, settings{"serverName": m.Name})
		case strings.Contains(m.URL, "${"):
			left(f, fmt.Sprintf("%s is left out: Claude Code would expand the ${...} in it.", m.URL))
		case m.URL != "":
			out = append(out, settings{"serverUrl": m.URL})
		case slices.ContainsFunc(m.Command, func(arg string) bool { return strings.Contains(arg, "${") }):
			left(f, fmt.Sprintf("The command %s is left out: Claude Code would expand the ${...} in it.", strings.Join(m.Command, " ")))
		default:
			out = append(out, settings{"serverCommand": m.Command})
		}
	}
	if named {
		c.out.Warn(emit.WarnNotEnforced, f, "Claude Code checks the URL or command of an allowed server, but not the name next to it. The user can add the server under another name, and rules for its tools by name do not apply then.")
	}
	return out
}

// warnNames warns about names in the allowlist, which are weaker than they
// look: the user picks a server's name.
func (c *compiler) warnNames(allow []agentpolicy.MCPMatch) {
	var name, url, command bool
	for _, m := range allow {
		name = name || m.URL == "" && m.Command == nil && serverName.MatchString(m.Name)
		url = url || m.URL != ""
		command = command || m.Command != nil
	}
	if !name {
		return
	}
	code, msg := emit.WarnNotEnforced, "The user can give any server an allowed name. Allow servers by URL or command instead."
	switch {
	case url && command:
		code, msg = emit.WarnPartial, "Claude Code ignores the names, because the list also has URLs and commands."
	case url:
		msg = "Claude Code ignores the names for remote servers, because the list also has URLs, and the user can give any local server an allowed name."
	case command:
		msg = "Claude Code ignores the names for local servers, because the list also has commands, and the user can give any remote server an allowed name."
	}
	c.out.Warn(code, "mcp.allow", msg)
}

func (c *compiler) permissions() {
	p := c.policy.Permissions
	if p == nil {
		return
	}
	perms := settings{}
	set := false
	for _, l := range []struct {
		name  string
		rules []string
	}{{"allow", p.Allow}, {"ask", p.Ask}, {"deny", p.Deny}} {
		if l.rules == nil {
			continue
		}
		set = true
		field := emit.Field("permissions." + l.name)
		var rules []string
		seen := map[string]bool{}
		for _, raw := range l.rules {
			// agentpolicy.Parse has checked the rule.
			r, err := permission.Parse(raw)
			if err != nil {
				c.out.Partial(field, err.Error())
				continue
			}
			translated, problem := translate(r, l.name == "allow")
			switch message := raw + ": " + problem; {
			case problem == "":
			case translated == nil:
				c.out.Unenforced(field, message)
			default:
				c.out.Partial(field, message)
			}
			for _, t := range translated {
				if !seen[t] {
					seen[t] = true
					rules = append(rules, t)
				}
			}
		}
		if rules != nil {
			perms[l.name] = rules
		}
		if rules != nil || len(l.rules) == 0 {
			c.Wrote(field, p.Enforcement)
		}
		if c.Managed() && !c.Locks(p.Section) && l.name != "allow" && rules != nil {
			c.out.Warn(emit.WarnAlwaysLocked, field, "The policy lets the user change this, but no rule of the user's can lift these.")
			c.listed = true
		}
	}
	if c.Locks(p.Section) {
		c.main["allowManagedPermissionRulesOnly"] = true
		c.guarded = true
		// That mode skips the ask rules.
		perms["disableBypassPermissionsMode"] = "disable"
		if !set {
			c.out.Lock("permissions")
		}
	}
	if len(perms) > 0 {
		c.main["permissions"] = perms
	}
}

// parameterRule is how "Bash(name:value)" starts, which matches a parameter
// of the tool and not its command.
var parameterRule = regexp.MustCompile(`^\w+\s*:`)

// parentheses is what becomes a wildcard in a command.
var parentheses = regexp.MustCompile(`[)*]*\)[)*]*`)

// translate gives a rule in Claude Code's syntax. The problem is why there is
// none, or how the result differs. Claude Code's path rules are gitignore
// patterns, which can match more than ours. That is harmless in a deny or ask
// rule; an allow rule that would grant more than the policy does is left out.
func translate(r permission.Rule, allow bool) (rules []string, problem string) {
	switch r.Kind {
	case permission.Shell:
		if r.Pattern == "*" {
			return []string{"Bash", "PowerShell"}, ""
		}
		if parameterRule.MatchString(r.Pattern) {
			return nil, "left out, because Claude Code reads a word and a colon at the start as the name of a tool parameter."
		}
		pattern := r.Pattern
		if strings.Contains(pattern, ")") {
			if allow {
				return nil, `left out, because Claude Code's rules cannot contain ")".`
			}
			if pattern = parentheses.ReplaceAllString(pattern, "*"); strings.Trim(pattern, "* ") == "" {
				return nil, `left out, because Claude Code's rules cannot contain ")", and without it the rule would match every command.`
			}
			problem = `applies to more than it says: Claude Code's rules cannot contain ")", so any text matches there.`
		}
		pattern = escapeBackslash(pattern)
		if strings.HasSuffix(pattern, ":*") {
			// ":*" at the end means " *" to the client. ":**" matches what we
			// mean, though the client prints a notice about it at startup.
			pattern += "*"
		}
		// PowerShell is the shell tool on Windows.
		return []string{"Bash(" + pattern + ")", "PowerShell(" + pattern + ")"}, problem

	case permission.Read, permission.Write:
		tool := "Read"
		if r.Kind == permission.Write {
			tool = "Edit"
		}
		path := r.Pattern
		switch {
		case strings.HasPrefix(path, "/"):
			// One slash is relative to the settings file.
			path = "/" + path
		case allow && !strings.Contains(path, "/") && path != "**":
			// A name without a slash matches at any depth, and "./" in front
			// does not change that.
			return nil, fmt.Sprintf("left out, because Claude Code would allow it in every directory. If that is meant, write **/%s.", path)
		}
		if strings.Contains(path, ")") {
			if allow {
				return nil, `left out, because Claude Code's rules cannot contain ")".`
			}
			path = strings.ReplaceAll(path, ")", "?")
			problem = `applies to more than it says: Claude Code's rules cannot contain ")", so any character matches there.`
		}
		if last := path[strings.LastIndex(path, "/")+1:]; allow && last != "**" && strings.HasSuffix(last, "*") {
			// The pattern matches directories too, and then all in them.
			return nil, "left out, because Claude Code would also allow the files in subdirectories. If that is meant, end it with /**."
		}
		return []string{tool + "(" + path + ")"}, problem

	default: // permission.MCP
		if r.Server == "*" && allow {
			return nil, "left out, because Claude Code only allows tools of a named server."
		}
		server, tool := toolName(r.Server), toolName(r.Tool)
		if server != r.Server || tool != r.Tool {
			// https://code.claude.com/docs/en/permissions#mcp
			if allow {
				return nil, fmt.Sprintf("left out, because Claude Code reads the dot as _ and would also allow mcp:%s/%s. If that is meant, write it so.", server, tool)
			}
			problem = fmt.Sprintf("applies to more than it says: Claude Code reads the dot as _, so mcp:%s/%s matches too.", server, tool)
		}
		if server == "*" && tool == "*" {
			return []string{"mcp__*"}, problem
		}
		return []string{"mcp__" + server + "__" + tool}, problem
	}
}

// escapeBackslash writes a command pattern so that Claude Code takes a
// backslash literally. It removes one level of escaping when it reads a
// rule. If the pattern has a wildcard, it then reads "\*" as a star, so that
// takes a second level.
func escapeBackslash(pattern string) string {
	if strings.Contains(pattern, "*") {
		return strings.ReplaceAll(pattern, `\`, `\\\\`)
	}
	return strings.ReplaceAll(pattern, `\`, `\\`)
}

// toolName is how Claude Code spells a server or tool in a tool's name.
func toolName(s string) string { return strings.ReplaceAll(s, ".", "_") }
