package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// Priorities of the rules: the highest one that matches decides. The client
// gives 950 a meaning of its own.
const (
	denyServer  = 990
	deny        = 900
	ask         = 800
	allow       = 700
	allowServer = 600
	otherServer = 500
)

const denied = "Your organization's policy does not allow this."

// rule adds a rule for tool, or for a tool of the MCP server mcp.
func (c *compiler) rule(priority int, mcp, tool string, more settings) {
	r := settings{"toolName": tool, "priority": priority}
	if mcp != "" {
		r["mcpName"] = mcp
	}
	switch priority {
	case denyServer, deny, otherServer:
		r["decision"], r["denyMessage"] = "deny", denied
	case ask, allowServer:
		r["decision"] = "ask_user"
	default:
		// Not in the plan mode, which allows no changes.
		r["decision"], r["modes"] = "allow", []string{"default", "autoEdit", "yolo"}
	}
	for k, v := range more {
		r[k] = v
	}
	c.rules = append(c.rules, r)
}

// plainServer reports whether a rule matches the tools of the server name. The
// client compares the names that it makes for the tools, in which it replaces
// characters, does not repeat mcp_, and shortens what is longer than 63
// characters after the first 30.
func plainServer(name string) bool {
	return serverName.MatchString(name) && !strings.HasPrefix(name, "mcp_") && len(name) <= 25
}

var serverName = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

const oddServer = "Gemini CLI changes this name in the names of the server's tools, so no rule matches them. Rules work for names of at most 25 letters, digits, dots, dashes and underscores that do not start with mcp_."

// mcp writes the servers to set up, and which others the user can use. The
// client's lists of servers keep it from starting one, but the user can get
// around them. The rules decide about the calls, and always hold.
func (c *compiler) mcp() {
	const allowField, denyField, requiredField emit.Field = "mcp.allow", "mcp.deny", "mcp.required"
	m := emit.EnforcedMCP(c.policy)
	if m == nil {
		return
	}
	if m.Allow == nil && m.Deny == nil && m.Required == nil {
		if c.Locks(m.Section) {
			c.NothingSet("mcp")
		}
		return
	}
	file := c.file(m.Section)

	var required []agentpolicy.MCPServer
	isDenied := emit.MatchServers(m.Deny)
	for _, s := range m.Required {
		if isDenied(s) {
			c.out.Partial(requiredField, fmt.Sprintf(emit.DeniedServer, s.Name))
			continue
		}
		if variable(s.URL) || slices.ContainsFunc(s.Command, variable) {
			c.out.Partial(requiredField, fmt.Sprintf("%s is left out: Gemini CLI would read the $ in it as a variable.", s.Name))
			continue
		}
		server := settings{"httpUrl": s.URL}
		if s.URL == "" {
			server = settings{"command": s.Command[0], "args": s.Command[1:]}
		}
		file.object("mcpServers")[s.Name] = server
		required = append(required, s)
	}
	if required != nil {
		c.Wrote(requiredField, m.Enforcement)
	}

	if m.Allow != nil {
		c.allowed = []string{}
		var odd []string
		add := func(name string) {
			if !plainServer(name) {
				if !slices.Contains(odd, name) {
					odd = append(odd, name)
					c.out.Partial(allowField, fmt.Sprintf("%s is left out, so Gemini CLI blocks it. %s", name, oddServer))
				}
			} else if !slices.Contains(c.allowed, name) {
				c.allowed = append(c.allowed, name)
			}
		}
		for _, a := range m.Allow {
			if a.Name != "" {
				add(a.Name)
				c.out.Warn(emit.WarnNotEnforced, allowField, fmt.Sprintf("The user can still add any server under the name %s: Gemini CLI only checks the name.", a.Name))
			} else if !slices.ContainsFunc(required, emit.MatchServers([]agentpolicy.MCPMatch{a})) {
				c.out.Partial(allowField, fmt.Sprintf("%s is left out, so Gemini CLI blocks it: its rules know a server only by its name, and this entry has none.", describe(a)))
			}
		}
		for _, s := range required {
			add(s.Name)
		}
		c.rule(otherServer, "*", "*", nil)
		for _, name := range c.allowed {
			c.rule(allowServer, name, "*", nil)
		}
		if len(c.allowed) > 0 { // to the client, an empty list is none
			file.object("mcp")["allowed"] = c.allowed
			c.out.Warn(emit.WarnMayFail, allowField, "Gemini CLI asks the user before every call of an allowed server's tool, also if they allowed it before, unless a permission rule allows the tool. Where nobody can answer, such as with gemini -p in CI, it refuses these calls.")
		}
		c.Wrote(allowField, m.Enforcement)
	}

	open := m.Allow == nil || len(c.allowed) > 0
	var names []string
	wrote := false
	for _, d := range m.Deny {
		switch {
		case d.Name == "" && open:
			c.out.Warn(emit.WarnNotEnforced, denyField, fmt.Sprintf("%s is only denied for the servers the policy sets up: the rules of Gemini CLI know a server only by its name, so the user can still add one that this entry forbids.", describe(d)))
		case d.Name == "":
			c.out.Partial(denyField, fmt.Sprintf("%s needs no rule: the policy allows no server.", describe(d)))
		default:
			names = append(names, d.Name)
			if plainServer(d.Name) {
				c.rule(denyServer, d.Name, "*", nil)
				wrote = true
			} else if m.Allow == nil {
				c.out.Unenforced(denyField, d.Name+": "+oddServer)
			} else {
				c.out.Partial(denyField, d.Name+" needs no rule: the policy does not allow it.")
			}
		}
	}
	if names != nil {
		file.object("mcp")["excluded"] = names
	}
	if wrote {
		c.Wrote(denyField, m.Enforcement)
		if m.Allow == nil {
			c.out.Warn(emit.WarnNotEnforced, denyField, "The user can still add a denied server under another name. To prevent that, list the allowed servers.")
		}
	}
}

func describe(m agentpolicy.MCPMatch) string {
	if m.URL != "" {
		return "The URL " + m.URL
	}
	return "The command " + strings.Join(m.Command, " ")
}

// permissions writes the rules. For what no rule matches, the client asks as it
// would without them.
func (c *compiler) permissions() error {
	p := c.policy.Permissions
	if p == nil {
		return nil
	}
	if c.Locks(p.Section) {
		security := c.main.object("security")
		security["disableYoloMode"], security["disableAlwaysAllow"] = true, true
		if p.Allow == nil && p.Ask == nil && p.Deny == nil {
			c.out.Partial("permissions", "The section sets no rule. The settings only turn off the ways to skip all questions, which the user can turn on again with an environment variable.")
			return nil
		}
	}
	for _, l := range []struct {
		field    emit.Field
		priority int
		rules    []string
	}{{"permissions.allow", allow, p.Allow}, {"permissions.ask", ask, p.Ask}, {"permissions.deny", deny, p.Deny}} {
		written, commands, files := false, false, false
		for _, raw := range l.rules {
			r, err := permission.Parse(raw)
			if err != nil {
				return err
			}
			problem, wrote := "", false
			switch r.Kind {
			case permission.MCP:
				problem, wrote = c.toolRule(l.priority, r)
			case permission.Shell:
				pattern := shellPattern(r.Pattern)
				if problem = tooLong(`\x00"command":"(?:` + pattern + ")"); problem == "" {
					c.rule(l.priority, "", "run_shell_command", settings{"commandRegex": pattern})
					commands, wrote = true, true
				}
			default:
				var pattern string
				if pattern, problem = filePattern(r.Pattern, l.priority == allow); problem == "" {
					problem = tooLong(pattern)
				}
				if problem == "" {
					var tools any = "read_file"
					if r.Kind == permission.Write {
						tools = []string{"write_file", "replace"}
					}
					c.rule(l.priority, "", "", settings{"toolName": tools, "argsPattern": pattern})
					files, wrote = true, true
				}
			}
			if problem != "" && wrote {
				c.out.Partial(l.field, raw+": "+problem)
			} else if problem != "" {
				c.out.Unenforced(l.field, raw+" is left out: "+problem)
			}
			written = written || wrote
		}
		if !written {
			continue
		}
		c.Wrote(l.field, p.Enforcement)
		if l.priority == allow {
			if files {
				c.out.Partial(l.field, "A file rule only matches the path as the model writes it, so Gemini CLI can still ask about an allowed file. Its file tools do not leave the project, whatever a rule allows.")
			}
			if commands {
				c.out.Partial(l.field, "Gemini CLI still asks before a command that writes to a file with > or contains another command, such as $(...).")
			}
			continue
		}
		if files {
			c.out.Warn(emit.WarnNotEnforced, l.field, "File rules only apply to the tools that read or write one file. Shell commands and the search in files can still do what the policy forbids here.")
			c.out.Partial(l.field, "File rules match more than they say: upper and lower case are the same, and a path also matches inside any other folder.")
		}
		if commands {
			c.out.Warn(emit.WarnRequires, l.field, "Gemini CLI compares the text of each command. The same command written in another way does not match.")
		}
		if l.priority == ask {
			c.out.Warn(emit.WarnMayFail, l.field, "Where nobody can answer, such as with gemini -p in CI, Gemini CLI refuses what it would ask about.")
		}
	}
	return nil
}

// toolRule writes a rule for tools of MCP servers. With a list of allowed
// servers, it is only for those: at its priority, a rule for all of them would
// also let the others in.
func (c *compiler) toolRule(priority int, r permission.Rule) (problem string, written bool) {
	if strings.Contains(r.Tool, "*") && r.Tool != "*" {
		return "in Gemini CLI, a rule is for one tool or for all tools of a server.", false
	}
	if r.Server == "*" && r.Tool != "*" {
		return "in Gemini CLI, a rule for one tool needs the name of its server.", false
	}
	servers := []string{r.Server}
	if c.allowed != nil && priority != deny {
		if r.Server == "*" {
			servers = c.allowed
		} else if !slices.Contains(c.allowed, r.Server) {
			servers = nil
		}
		if len(servers) == 0 {
			// Not lost: nothing of it gets through.
			c.out.Partial(emit.Field("permissions."+map[int]string{allow: "allow", ask: "ask"}[priority]), r.String()+" needs no rule: the policy blocks the server.")
			return "", false
		}
	}
	for _, server := range servers {
		if server != "*" && !plainServer(server) {
			return oddServer, false
		}
		if len("mcp_"+server+"_"+r.Tool) > 63 {
			return "Gemini CLI shortens the name of this tool, so no rule matches it.", false
		}
	}
	for _, server := range servers {
		c.rule(priority, server, r.Tool, nil)
	}
	return "", true
}

// A pattern is compared with the call's arguments as JSON, in which \x00 stands
// before and after each argument. The client refuses a pattern in which a group
// with a quantifier has one itself, so these patterns quantify no group.

// tooLong says why the client would refuse a pattern: it takes 2048 characters
// and 2000 instructions. Ours compile to fewer instructions than they have
// characters, as they only repeat single characters.
func tooLong(pattern string) string {
	if len(pattern) > maxPattern {
		return "it is too long for Gemini CLI."
	}
	return ""
}

const maxPattern = 1500

// literal is text in the client's JSON, as a pattern.
func literal(text string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(text) // a string never fails
	quoted := strings.TrimSpace(b.String())
	return regexp.QuoteMeta(quoted[1 : len(quoted)-1])
}

const anything = `[^\x00]*`

var stars = regexp.MustCompile(`\*+`)

// shellPattern matches a whole command. The client puts what is before the
// command around it.
func shellPattern(pattern string) string {
	parts := strings.Split(stars.ReplaceAllString(pattern, "*"), "*")
	for i, part := range parts {
		parts[i] = literal(part)
	}
	return strings.Join(parts, anything) + `"\x00`
}

// filePattern matches the path of a file. The model writes it: from the project's
// folder or the root, and with either slash. A rule that forbids or asks matches
// wherever its path can be. One that allows matches only what is certain to be the
// path, and is left out if there is no such pattern.
func filePattern(path string, allows bool) (pattern, problem string) {
	const start, end = `\x00"file_path":"`, `"\x00`
	if allows {
		if path == "**" || path == "/**" {
			return start + anything + end, ""
		}
		rest, anywhere := strings.CutPrefix(path, "**/")
		if rest == "" || strings.Contains(rest, "**") || strings.HasPrefix(rest, "~") {
			return "", "the model could write a path that leaves the folder with .., or starts elsewhere, and the rule would allow that too."
		}
		segments := strings.Split(rest, "/")
		for i, s := range segments {
			parts := strings.Split(s, "*")
			for j, part := range parts {
				parts[j] = literal(part)
			}
			segments[i] = strings.Join(parts, `[^/\\\x00]*`)
			if strings.HasPrefix(s, "*") { // not ..
				segments[i] = `[^./\\\x00]` + segments[i]
			}
		}
		body := strings.Join(segments, "/")
		if anywhere {
			body = `(?:|` + anything + `/)` + body
		}
		return start + body + end, ""
	}

	const slash = `[/\\][/\\.]*`
	path = strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/")
	var b strings.Builder
	b.WriteString(`(?i)` + start)
	atStart := true
	segments := strings.Split(path, "/")
	for i, s := range segments {
		last := i == len(segments)-1
		if s == "**" || s == "" {
			if last {
				b.WriteString(anything)
			}
			continue
		}
		if atStart || segments[i-1] == "**" {
			b.WriteString(`(?:|` + anything + `[/\\])`)
			atStart = false
		}
		for j, part := range strings.Split(s, "*") {
			if j > 0 {
				b.WriteString(`[^/\\\x00]*`)
			}
			b.WriteString(literal(part))
		}
		if !last {
			b.WriteString(slash)
		}
	}
	b.WriteString(end)
	return b.String(), ""
}
