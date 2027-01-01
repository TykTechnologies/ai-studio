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
	denyServerPriority  = 990
	denyPriority        = 900
	askPriority         = 800
	allowPriority       = 700
	allowServerPriority = 600
	otherServerPriority = 500
	anyCommandPriority  = 400
)

// A decision is what the client does with a call that a rule matches.
type decision string

const (
	allow decision = "allow"
	ask   decision = "ask_user"
	deny  decision = "deny"
)

const denied = "Your organization's policy does not allow this."

// A policyRule is for the calls of tools. server, if it is set, is the MCP server that
// has them. Without modes, the rule holds in all of them.
type policyRule struct {
	priority int
	decision decision
	modes    []string
	message  string // what the user sees where the rule denies
	server   string
	tools    []string
	// command matches a shell command, and args all arguments of a call.
	command, args string
}

func (c *compiler) rule(r policyRule) {
	s := settings{"priority": r.priority, "decision": string(r.decision)}
	if len(r.tools) == 1 {
		s["toolName"] = r.tools[0]
	} else {
		s["toolName"] = r.tools
	}
	if r.modes != nil {
		s["modes"] = r.modes
	}
	for key, value := range map[string]string{"denyMessage": r.message, "mcpName": r.server, "commandRegex": r.command, "argsPattern": r.args} {
		if value != "" {
			s[key] = value
		}
	}
	c.rules = append(c.rules, s)
}

// permissionRules has what the rules of each list of permissions have in common.
var permissionRules = map[decision]policyRule{
	// Not in the plan mode, which allows no changes.
	allow: {priority: allowPriority, decision: allow, modes: []string{"default", "autoEdit", "yolo"}},
	ask:   {priority: askPriority, decision: ask},
	deny:  {priority: denyPriority, decision: deny, message: denied},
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

// The rules hold on Windows, and the client's lists do not.
const startsOnWindows = "On Windows, Gemini CLI can still start a server that the policy blocks. Its tools cannot be called."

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
	isDenied, later := emit.MatchServers(m.Deny), emit.MatchServers(emit.RecordedDeny(c.policy))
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
		if later(s) {
			c.out.Warn(emit.WarnRequires, requiredField, fmt.Sprintf(emit.DeniedLater, s.Name))
		}
		file.object("mcpServers")[s.Name] = server
		required = append(required, s)
	}
	if required != nil {
		c.setting(requiredField, m.Enforcement)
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
		c.rule(policyRule{priority: otherServerPriority, decision: deny, message: denied, server: "*", tools: []string{"*"}})
		for _, name := range c.allowed {
			c.rule(policyRule{priority: allowServerPriority, decision: ask, server: name, tools: []string{"*"}})
		}
		if len(c.allowed) > 0 { // to the client, an empty list is none
			file.object("mcp")["allowed"] = c.allowed
			c.notOnWindows(allowField, agentpolicy.Default, startsOnWindows)
			c.out.Warn(emit.WarnMayFail, allowField, "Gemini CLI asks the user before every call of an allowed server's tool, also if they allowed it before, unless a permission rule allows the tool. Where nobody can answer, such as with gemini -p in CI, it refuses these calls.")
		}
		c.Wrote(allowField, m.Enforcement)
	}

	open := m.Allow == nil || len(c.allowed) > 0
	var names, blocked []string // blocked are those whose tools cannot be called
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
				c.rule(policyRule{priority: denyServerPriority, decision: deny, message: denied, server: d.Name, tools: []string{"*"}})
				blocked = append(blocked, d.Name)
				wrote = true
			} else if m.Allow == nil {
				c.out.Unenforced(denyField, d.Name+": "+oddServer)
			} else {
				blocked = append(blocked, d.Name)
				c.out.Partial(denyField, d.Name+" needs no rule: the policy does not allow it.")
			}
		}
	}
	if names != nil {
		file.object("mcp")["excluded"] = names
		switch {
		case len(blocked) == len(m.Deny) || !open:
			c.notOnWindows(denyField, agentpolicy.Default, startsOnWindows)
		case len(blocked) > 0:
			c.notOnWindows(denyField, agentpolicy.Default, "On Windows, Gemini CLI can still start the servers that the policy denies. Only the tools of these cannot be called: "+strings.Join(blocked, ", ")+".")
		}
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

// fileRule adds r for the tools of a kind. In its auto-edit mode the client
// changes a file without a question, whatever a rule says, so there a rule that
// asks forbids.
func (c *compiler) fileRule(r policyRule, kind permission.Kind, pattern string) {
	r.args = pattern
	if kind != permission.Write {
		r.tools = []string{"read_file"}
		c.rule(r)
		return
	}
	r.tools = []string{"write_file", "replace"}
	if r.decision == ask {
		r.modes = []string{"default", "plan", "yolo"}
		c.rule(r)
		r.modes, r.decision = []string{"autoEdit"}, deny
		r.message = "Your organization's policy asks before this change, which Gemini CLI cannot do in its auto-edit mode. Switch to the default mode first."
	}
	c.rule(r)
}

// permissions writes the rules. For what no rule matches, the client asks as it
// would without them.
func (c *compiler) permissions() error {
	p := c.policy.Permissions
	if p == nil {
		return nil
	}
	locked, asks := c.Locks(p.Section), false
	if locked {
		security := c.main.object("security")
		security["disableYoloMode"], security["disableAlwaysAllow"] = true, true
		// A warning can only be about a field that the policy sets.
		field := emit.Field("permissions")
		switch {
		case p.Deny != nil:
			field = "permissions.deny"
		case p.Ask != nil:
			field = "permissions.ask"
		case p.Allow != nil:
			field = "permissions.allow"
		}
		c.notOnWindows(field, agentpolicy.Lock, "On Windows, users can turn on the yolo mode and the answers that always allow something.")
		if p.Allow == nil && p.Ask == nil && p.Deny == nil {
			c.out.Partial("permissions", "The section sets no rule. The settings only turn off the ways to skip all questions, which the user can turn on again with an environment variable.")
			return nil
		}
	}
	for _, l := range []struct {
		field    emit.Field
		decision decision
		rules    []string
	}{{"permissions.allow", allow, p.Allow}, {"permissions.ask", ask, p.Ask}, {"permissions.deny", deny, p.Deny}} {
		base := permissionRules[l.decision]
		written, commands, files, edits := false, false, false, false
		var strict []permission.Kind
		for _, raw := range l.rules {
			r, err := permission.Parse(raw)
			if err != nil {
				return err
			}
			problem, wrote := "", false
			switch r.Kind {
			case permission.MCP:
				problem, wrote = c.toolRule(l.field, base, r)
			case permission.Shell:
				pattern := shellPattern(r.Pattern)
				if problem = tooLong(`\x00"command":"(?:` + pattern + ")"); problem == "" {
					shell := base
					shell.tools, shell.command = []string{"run_shell_command"}, pattern
					c.rule(shell)
					commands, wrote = true, true
				}
			default:
				var pattern string
				if pattern, problem = filePattern(r.Pattern, l.decision == allow); problem == "" {
					problem = tooLong(pattern)
				}
				if problem == "" {
					c.fileRule(base, r.Kind, pattern)
					files, wrote = true, true
					edits = edits || r.Kind == permission.Write
					if l.decision != allow && !slices.Contains(strict, r.Kind) {
						c.fileRule(base, r.Kind, oddPath)
						strict = append(strict, r.Kind)
					}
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
		if l.decision == allow {
			if files {
				c.out.Partial(l.field, "A file rule only matches the path as the model writes it, so Gemini CLI can still ask about an allowed file. Gemini CLI can also find another file than the one that is written. Its file tools do not leave the project, whatever a rule allows.")
			}
			if commands {
				c.out.Partial(l.field, "Gemini CLI still asks before a command that writes to a file with > or contains another command, such as $(...).")
			}
			continue
		}
		if files {
			c.out.Warn(emit.WarnNotEnforced, l.field, "File rules only apply to the tools that read or write one file, and compare the path as the model writes it, while Gemini CLI can find the same file in another way. Shell commands and the search in files can still do what the policy forbids here.")
			c.out.Partial(l.field, "File rules match more than they say: upper and lower case are the same, a path also matches inside any other folder, and so does every path that is written in an unusual way.")
		}
		if commands && locked && !asks {
			// The lock turns the yolo mode off, but in another settings file the
			// user can turn it on. Then the client asks, as in the default mode.
			c.rule(policyRule{priority: anyCommandPriority, decision: ask, modes: []string{"yolo"}, tools: []string{"run_shell_command"}, args: `\x00"command":"`})
			asks = true
		} else if commands && !locked {
			c.out.Warn(emit.WarnNotEnforced, l.field, "The permissions are not locked, so rules for commands are a help against mistakes, not protection: Gemini CLI can still do what the policy forbids here.")
		}
		if commands {
			c.out.Warn(emit.WarnRequires, l.field, "Gemini CLI compares the text of each command. The same command written in another way does not match.")
		}
		if edits && l.decision == ask {
			c.out.Warn(emit.WarnMayFail, l.field, "In its auto-edit mode, Gemini CLI cannot ask before it changes a file, so it refuses what these rules ask about.")
		}
		if l.decision == ask {
			c.out.Warn(emit.WarnMayFail, l.field, "Where nobody can answer, such as with gemini -p in CI, Gemini CLI refuses what it would ask about.")
		}
	}
	return nil
}

// toolRule adds base for the tools of MCP servers that r is for. With a list of allowed
// servers, it is only for those: at its priority, a rule for all of them would
// also let the others in.
func (c *compiler) toolRule(field emit.Field, base policyRule, r permission.Rule) (problem string, written bool) {
	if strings.Contains(r.Tool, "*") && r.Tool != "*" {
		return "in Gemini CLI, a rule is for one tool or for all tools of a server.", false
	}
	if r.Server == "*" && r.Tool != "*" {
		return "in Gemini CLI, a rule for one tool needs the name of its server.", false
	}
	servers := []string{r.Server}
	if c.allowed != nil && base.decision != deny {
		if r.Server == "*" {
			servers = c.allowed
		} else if !slices.Contains(c.allowed, r.Server) {
			servers = nil
		}
		if len(servers) == 0 {
			// Not lost: nothing of it gets through.
			c.out.Partial(field, r.String()+" needs no rule: the policy blocks the server.")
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
	base.tools = []string{r.Tool}
	for _, server := range servers {
		base.server = server
		c.rule(base)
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

// oddPath matches a path that is not written in the usual way. A rule that
// forbids or asks comes with another one for all of these.
const oddPath = `(?i)\x00"file_path":"` + anything + `(?:` +
	`%[0-9a-f][0-9a-f]|\\u0000|::|~[0-9]|` +
	name + `\.*[/\\][/\\.]*\.\.(?:[/\\]|"\x00)|\.\.\.+[/\\]|` +
	name + `[ .]+(?:[/\\]|"\x00)|` +
	`[/\\]\.?"\x00)`

// name is the last character of a name other than a dot, as JSON.
const name = `(?:[^/\\".\x00]|\\")`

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
// in every folder, and oddPath goes with it. One that allows matches only what is
// certain to be the path, and is left out if there is no such pattern.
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
		if strings.HasPrefix(rest, "@") || strings.Contains(rest, "%") {
			return "", "Gemini CLI could read this path as another one, and the rule would allow that too."
		}
		// In a name, * is never all of . or .., and matches nothing unusual.
		const some, first = `[^/\\%\x00]*`, `[^./\\%@\x00]`
		segments := strings.Split(rest, "/")
		for i, s := range segments {
			parts := strings.Split(stars.ReplaceAllString(s, "*"), "*")
			dots := strings.Trim(parts[0], ".") == ""
			for j, part := range parts {
				parts[j] = literal(part)
			}
			if dots && len(parts) > 1 {
				parts[1] = first + some + parts[1]
				segments[i] = parts[0] + strings.Join(parts[1:], some)
			} else {
				segments[i] = strings.Join(parts, some)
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
		if atStart {
			b.WriteString(`(?:|@|` + anything + `[/\\])`)
			atStart = false
		} else if segments[i-1] == "**" {
			b.WriteString(`(?:|` + anything + `[/\\])`)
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
