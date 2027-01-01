package opencode

import (
	"cmp"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// mcp writes the servers to set up and which others the user may add.
// OpenCode's policies know a server by its name only.
func (c *compiler) mcp() {
	const allowField, denyField, requiredField = "mcp.allow", "mcp.deny", "mcp.required"
	m := emit.EnforcedMCP(c.policy)
	if m == nil {
		return
	}
	if m.Allow == nil && m.Deny == nil && m.Required == nil {
		if m.Enforcement == agentpolicy.Lock {
			c.NothingSet("mcp")
		}
		return
	}

	var names []string // of the servers that are set up
	denied, later := emit.MatchServers(m.Deny), emit.MatchServers(emit.RecordedDeny(c.policy))
	for _, s := range m.Required {
		if denied(s) {
			c.out.Partial(requiredField, fmt.Sprintf(emit.DeniedServer, s.Name))
			continue
		}
		if later(s) {
			c.out.Warn(emit.WarnRequires, requiredField, fmt.Sprintf(emit.DeniedLater, s.Name))
		}
		server := settings{"type": "local", "command": s.Command}
		if s.URL != "" {
			server = settings{"type": "remote", "url": s.URL}
		}
		c.main.object("mcp").object("servers")[s.Name] = server
		names = append(names, s.Name)
	}
	if len(names) > 0 {
		c.wrote(requiredField, m.Enforcement)
	}

	// open: the user can set up a server of their own. Only on the machine
	// does the policy's definition of a name win over theirs.
	open := m.Allow == nil || len(names) > 0 && c.in.Delivery != emit.Machine
	if m.Allow != nil {
		c.main.rule("mcp.use", "*", "deny")
		for _, a := range m.Allow {
			switch {
			case a.Name != "":
				if !slices.Contains(names, a.Name) {
					c.main.rule("mcp.use", a.Name, "allow")
				}
				// On the machine, the policy's own definition wins.
				if c.in.Delivery != emit.Machine || !slices.Contains(names, a.Name) {
					open = true
					c.out.Warn(emit.WarnNotEnforced, allowField, fmt.Sprintf("The server %s is allowed with any URL or command: OpenCode only checks its name.", a.Name))
				}
			case !slices.ContainsFunc(m.Required, emit.MatchServers([]agentpolicy.MCPMatch{a})):
				c.out.Partial(allowField, fmt.Sprintf("%s is left out, so OpenCode blocks it: OpenCode allows a server only by its name, and this entry has none.", describe(a)))
			}
		}
		for _, name := range names {
			c.main.rule("mcp.use", name, "allow")
		}
		c.wrote(allowField, m.Enforcement)
	}
	byName := false
	for _, d := range m.Deny {
		if d.Name != "" {
			c.main.rule("mcp.use", d.Name, "deny")
			byName = true
			continue
		}
		if open {
			c.out.Warn(emit.WarnNotEnforced, denyField, fmt.Sprintf("%s is only denied for the servers the policy sets up: OpenCode denies a server by its name only, so the user can still add one that this entry forbids.", describe(d)))
			continue
		}
		c.out.Partial(denyField, fmt.Sprintf("%s is only denied for the servers the policy sets up. The user can add no others.", describe(d)))
	}
	if byName {
		c.wrote(denyField, m.Enforcement)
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

// permissions writes the rules. A locked denial is a tool.use policy, and a
// locked question takes away every way to skip it, the user's saved
// approvals included. The others are ordinary rules, which an agent's own
// rules can change.
func (c *compiler) permissions() error {
	const denyField = "permissions.deny"
	p := c.policy.Permissions
	if p == nil {
		return nil
	}
	locked := p.Enforcement == agentpolicy.Lock
	if locked && p.Allow == nil && p.Ask == nil && p.Deny == nil {
		c.NothingSet("permissions")
		return nil
	}
	parsed, err := parse(p.Allow, p.Ask, p.Deny)
	if err != nil {
		return err
	}
	allow, ask, deny := parsed[0], parsed[1], parsed[2]
	servers, partly := c.servers(allow, ask, deny)
	var rules []settings
	// In OpenCode the last rule that matches wins.
	for _, l := range []struct {
		field  emit.Field
		effect string
		policy string // the action that is denied to lock the rule
		rules  []permission.Rule
	}{
		{"permissions.allow", "allow", "", allow},
		{"permissions.ask", "ask", "experimental.tool.auto", ask},
		{denyField, "deny", "tool.use", deny},
	} {
		asPolicy := locked && l.policy != ""
		written, commands, files, anchored, tools := false, false, false, false, false
		for _, r := range l.rules {
			raw := r.String()
			t, problem := translate(r, asPolicy)
			if r.Kind == permission.MCP && r.Server != "*" {
				others := servers
				if l.effect == "allow" {
					others = partly
				}
				if other := others.collision(t.action, r.Server); other != "" {
					t.wider = strings.TrimSpace(t.wider + " It also matches tools of the server " + other + ".")
				}
			}
			if problem == "" && slices.ContainsFunc(t.resources, variable) {
				problem = "OpenCode would replace a part of it with another value."
			}
			if problem == "" && t.wider != "" && l.effect == "allow" {
				problem = "in OpenCode it would allow more. " + t.wider
			}
			if problem != "" {
				c.out.Unenforced(l.field, fmt.Sprintf("%s is left out: %s", raw, problem))
				continue
			}
			if t.wider != "" {
				c.out.Partial(l.field, fmt.Sprintf("%s applies to more than it says. %s", raw, t.wider))
			}
			for _, resource := range t.resources {
				if asPolicy {
					c.main.rule(l.policy, t.action+":"+resource, "deny")
				} else {
					rules = append(rules, settings{"action": t.action, "resource": resource, "effect": l.effect})
				}
			}
			written = true
			switch r.Kind {
			case permission.Shell:
				commands = true
			case permission.Read, permission.Write:
				files = true
				anchored = anchored || !strings.HasPrefix(r.Pattern, "**/")
			case permission.MCP:
				tools = tools || r.Server != "*"
			}
		}
		if written {
			c.wrote(l.field, p.Enforcement)
		}
		if commands && l.effect != "allow" {
			c.out.Warn(emit.WarnRequires, l.field, "OpenCode compares the text of a command. It does not see the commands that a script or another shell runs.")
		}
		if files && l.effect != "allow" {
			c.out.Warn(emit.WarnNotEnforced, l.field, "OpenCode applies file rules to its file tools only. With a search or a shell command it can still do the same.")
		}
		if tools {
			c.out.Partial(l.field, "OpenCode joins the names of an MCP server and its tool with a _. A rule for the server jira also matches a server whose name starts with jira_, if the rest fits.")
		}
		if anchored {
			c.out.Warn(emit.WarnRequires, l.field, "OpenCode compares a file in the folder it was started in by its path from there. A rule for another folder does not match if the user starts OpenCode below or inside that folder.")
		}
	}
	if len(rules) > 0 {
		c.main["permissions"] = rules
	}
	return nil
}

func parse(lists ...[]string) ([][]permission.Rule, error) {
	out := make([][]permission.Rule, len(lists))
	for i, list := range lists {
		for _, raw := range list {
			r, err := permission.Parse(raw)
			if err != nil {
				return nil, err
			}
			out[i] = append(out[i], r)
		}
	}
	return out, nil
}

// servers are the MCP servers in the policy, but for denied ones. partly are
// those without the ones that have every tool allowed: an allow rule that
// matches too much grants nothing more there.
func (c *compiler) servers(allow []permission.Rule, others ...[]permission.Rule) (all, partly servers) {
	names, whole := map[string]bool{}, map[string]bool{}
	if m := c.policy.MCP; m != nil {
		for _, a := range m.Allow {
			names[a.Name] = true
		}
		for _, s := range m.Required {
			names[s.Name] = true
		}
	}
	for _, r := range allow {
		names[r.Server] = true
		if r.Tool == "*" {
			whole[r.Server] = true
		}
	}
	for _, list := range others {
		for _, r := range list {
			names[r.Server] = true
		}
	}
	delete(names, "")
	delete(names, "*")
	for name := range names {
		all = append(all, server{mcpSeparator.ReplaceAllString(name, "_") + "_", name})
	}
	slices.SortFunc(all, func(a, b server) int {
		return cmp.Or(strings.Compare(a.start, b.start), strings.Compare(a.name, b.name))
	})
	for _, s := range all {
		if !whole[s.name] {
			partly = append(partly, s)
		}
	}
	return all, partly
}

// server is an MCP server, and how the joined names of its tools start.
type server struct{ start, name string }

// servers are sorted by start: a policy can have thousands.
type servers []server

// collision returns a server other than name with a tool that action could
// match, or "". OpenCode only sees the joined name.
func (s servers) collision(action, name string) string {
	head, _, open := strings.Cut(action, "*")
	other := func(from string, match func(start string) bool) string {
		i, _ := slices.BinarySearchFunc(s, from, func(e server, from string) int { return strings.Compare(e.start, from) })
		for ; i < len(s) && match(s[i].start); i++ {
			if s[i].name != name {
				return s[i].name
			}
		}
		return ""
	}
	for i := range head {
		start := head[:i+1]
		if head[i] != '_' || !open && start == head {
			continue
		}
		if n := other(start, func(s string) bool { return s == start }); n != "" {
			return n
		}
	}
	if !open {
		return ""
	}
	return other(head, func(s string) bool { return strings.HasPrefix(s, head) })
}

// translation is a rule in OpenCode's terms: an action, and patterns for
// what it acts on. In them * matches any characters, / included, and ? one.
type translation struct {
	action    string
	resources []string
	// wider says what else the patterns match, "" for nothing.
	wider string
}

// builtin are OpenCode's own actions that could pass for a server's tool.
var builtin = []string{"external_directory", "generate_image", "opencode_list_mcp_resources", "opencode_read_mcp_resource"}

// mcpSeparator is what OpenCode replaces in the names of servers and tools.
var mcpSeparator = regexp.MustCompile(`[^A-Za-z0-9_*-]`)

// translate returns why a rule has no equivalent as its second value. In a
// policy OpenCode does not know ~, which it does in a rule.
func translate(r permission.Rule, asPolicy bool) (translation, string) {
	switch r.Kind {
	case permission.Shell:
		if strings.ContainsAny(r.Pattern, ";|&") {
			return translation{}, "OpenCode checks each command of a line on its own, so a pattern with ;, | or & never matches."
		}
		t := translation{action: "shell", resources: []string{r.Pattern}}
		if strings.Contains(r.Pattern, "?") {
			t.wider = "The ? stands for any character there."
		}
		return t, ""
	case permission.MCP:
		action := mcpSeparator.ReplaceAllString(r.Server+"_"+r.Tool, "_")
		var own []string
		for _, name := range builtin {
			if match, _ := path.Match(action, name); match { // neither has a character that is special there, but for *
				own = append(own, name)
			}
		}
		if own != nil && r.Server == "*" {
			return translation{}, "OpenCode cannot tell the tools of all servers from its own by this pattern. To block every server, set an empty list of allowed servers."
		}
		t := translation{action: action, resources: []string{"*"}}
		if strings.Contains(r.Server+r.Tool, ".") {
			t.wider = "OpenCode reads the dot as _, so the names with a _ there match too."
		}
		// Only a * followed by plain text matches the same in a joined name.
		if end, ok := strings.CutPrefix(action, "*_*"); r.Server == "*" && (!ok || strings.ContainsAny(end, "_*")) {
			t.wider = strings.TrimSpace(t.wider + " OpenCode joins the names of a server and its tool with a _, so a rule for the tool foo also matches x_foo.")
		}
		if own != nil {
			t.wider = strings.TrimSpace(t.wider + " It also matches OpenCode's own " + strings.Join(own, " and ") + ".")
		}
		return t, ""
	}
	t := translation{action: "read"}
	if r.Kind == permission.Write {
		t.action = "edit"
	}
	file := r.Pattern
	starts := []string{""}
	if strings.HasPrefix(file, "/") {
		starts, file = []string{"/"}, file[1:]
	} else if rest, home := strings.CutPrefix(file, "~/"); home {
		starts, file = []string{"~/"}, rest
		if asPolicy {
			starts = []string{"", "*/"}
			t.wider = "Here OpenCode does not know the user's home directory, so the rule holds in every folder."
		}
	} else if file == "~" && asPolicy {
		return translation{}, "OpenCode does not know the user's home directory here."
	}
	var ok, wider bool
	if t.resources, wider, ok = paths(starts, file); !ok {
		return translation{}, "The path has more than three ** in it."
	}
	if t.wider != "" && slices.Contains(t.resources, "*") {
		return translation{}, "OpenCode does not know the user's home directory here, and without it the rule would match every file."
	}
	if wider {
		t.wider = strings.TrimSpace(t.wider + " The * also matches folders below.")
	}
	return t, ""
}

// paths translates a path that follows each of starts. ** can stand for no
// folder at all, which takes a pattern of its own. wider reports that the
// patterns also match deeper paths.
func paths(starts []string, path string) (patterns []string, wider, ok bool) {
	segments := collapse(strings.Split(path, "/"))
	if slices.Contains(starts, "") && slices.Equal(segments, []string{"*", "**"}) {
		segments = segments[1:] // every file, those in the top folder too
	}
	patterns = starts
	deep := 0
	for i, s := range segments {
		last := i == len(segments)-1
		var next []string
		for _, p := range patterns {
			switch {
			case s == "**" && last:
				next = append(next, p+"*")
				if folder := strings.TrimSuffix(p, "/"); folder != "" && folder != "*" {
					next = append(next, folder)
				}
			case s == "**":
				next = append(next, p, p+"*/")
			case last:
				next = append(next, p+s)
			default:
				next = append(next, p+s+"/")
			}
		}
		if s == "**" {
			if deep++; deep > 3 {
				return nil, false, false
			}
		} else if strings.Contains(s, "*") {
			// After **, a name that starts with its only * matches the same.
			same := i > 0 && segments[i-1] == "**" && last && strings.LastIndex(s, "*") == 0
			wider = wider || !same
		}
		patterns = next
	}
	var unique []string
	for _, p := range patterns {
		if !slices.Contains(unique, p) {
			unique = append(unique, p)
		}
	}
	return unique, wider, true
}

// collapse removes a ** that follows another one.
func collapse(segments []string) []string {
	var out []string
	for i, s := range segments {
		if s != "**" || i == 0 || segments[i-1] != "**" {
			out = append(out, s)
		}
	}
	return out
}
