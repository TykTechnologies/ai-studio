// Package toolrule decides what a policy's tool_rules say about one tool call
// of a coding agent. The hook on the developer's machine and the replay in AI
// Studio both use it, so that they agree. Rules reach the machine in a Bundle
// that AI Studio signs.
//
// It reads commands and paths as text: a rule is about what the agent's call
// says, and about what that runs through the usual wrappers (see wrappers). An
// allow rule counts only for a command line that consists of a short list of
// plain parts (see plainPart), and a deny or ask rule that cannot be decided is
// reported as a Gap. A read or write rule is about the agent's file tools.
//
// It only depends on the standard library and package permission, and does no
// I/O, so that a command line client can embed it.
package toolrule

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// Outcome is what a rule does with a call that it matches.
type Outcome string

const (
	Allow Outcome = "allow"
	Deny  Outcome = "deny"
	Ask   Outcome = "ask"
)

// Mode says whether rules are applied.
type Mode string

const (
	Enforce Mode = "enforce"
	// LogOnly rules only say what they would have done.
	LogOnly Mode = "log_only"
)

// Rule is a rule of the policy (agentpolicy.ToolRule), in the same JSON.
type Rule struct {
	ID string `json:"id"`
	// Rule is in the grammar of package permission.
	Rule    string  `json:"rule"`
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason,omitempty"`
	// Mode empty is Enforce.
	Mode Mode `json:"mode,omitempty"`
	// OnUnavailable is Deny or Allow, for when the machine has no valid
	// bundle. Evaluate does not look at it.
	OnUnavailable Outcome `json:"on_unavailable,omitempty"`
}

// Call is one tool call. Kind says which of the other fields it has.
type Call struct {
	Kind permission.Kind
	// Command is the shell's command line.
	Command string
	// Path is the file as the agent names it, and ResolvedPath the same
	// without symbolic links, if the caller can look.
	Path, ResolvedPath string
	// Server and Tool are the names of an MCP server and its tool.
	Server, Tool string
	// Cwd and Home are absolute directories, "" if not known. ResolvedCwd and
	// ResolvedHome are the same without links, "" if the caller cannot look, and
	// Unresolved if it did and could not tell.
	Cwd, Home, ResolvedCwd, ResolvedHome string
	// OS is a GOOS.
	OS string
	// Shell is the shell that Command is for. Set it only where that is certain:
	// with any other value, the line is read as every shell that the system can
	// have, and only what they all agree on counts.
	Shell Shell
}

// Unresolved is a directory of which it is not known where it leads. A deny or
// ask rule that starts from it does not match for sure or not at all: a gap.
const Unresolved = "?"

// Shell says how a command line is read.
type Shell string

const (
	// POSIX is sh, bash, dash or zsh, also on Windows. The line is read as all of
	// them. It also says that the shell is not PowerShell.
	POSIX Shell = "posix"
	// PowerShell is Windows PowerShell or PowerShell 7.
	PowerShell Shell = "powershell"
)

// These are the values of Gap. If there are several reasons, it is the first
// one here, so that RunsCode means that all the rest was understood.
const (
	// WorkLimit: the call is too long, too deep, or took too much work.
	WorkLimit = "work_limit"
	// NotEvaluable: the call lacks what a rule needs to decide, such as the
	// working directory for a relative path.
	NotEvaluable = "not_evaluable"
	// NotUnderstood: a part of the command line is not known, such as an option
	// that can start a program, or a word that only the shell can fill in.
	NotUnderstood = "not_understood"
	// RunsCode: an interpreter gets code from the line or from its input, which
	// is not looked at.
	RunsCode = "runs_code"
)

// gap is a set of these reasons, 0 for none.
type gap uint8

const (
	workLimit gap = 1 << iota
	notEvaluable
	notUnderstood
	runsCode
)

func (g gap) code() string {
	switch {
	case g&workLimit != 0:
		return WorkLimit
	case g&notEvaluable != 0:
		return NotEvaluable
	case g&notUnderstood != 0:
		return NotUnderstood
	case g&runsCode != 0:
		return RunsCode
	}
	return ""
}

// Decision is what the rules say about a call. Without an Outcome they say
// nothing, and the agent's own permissions decide.
type Decision struct {
	Outcome Outcome
	// RuleID and Reason are those of the rule that decided.
	RuleID, Reason string
	// WouldBe is what the log-only rules alone say, nil for nothing and next to a deny. Its Gap
	// is never in the Gap below, and it can be all that it has.
	WouldBe *Decision
	// Gap is why the decision may be incomplete, "" for no reason: WorkLimit,
	// NotEvaluable, NotUnderstood or RunsCode.
	Gap string
}

// Set is a list of rules, ready to evaluate. It can be used concurrently.
type Set struct{ enforced, logged []rule }

type rule struct {
	Rule
	kind permission.Kind
	// text is the pattern of a shell rule, and server and tool of an MCP one.
	text glob
	// texts are text and, if the program's name in it has quotes, text without them.
	// named are text where the case of the name doesn't matter. See anyCase. short are
	// those without an ending that a shell can leave out: any of endings, or .ps1. folded
	// is for texts that went through foldPath, and lower for those in lower case, nil for
	// none.
	texts, named []glob
	short        [2][]glob
	folded       glob
	lower        glob
	// pathed: the pattern has a path for the program.
	pathed bool
	// marked is text with marks, for commands where a backslash separates names or not. See up.
	marked map[bool]glob
	// inner are the marks of commands that it doesn't match. See inner.
	inner []string

	server string
	tool   glob
	// agentServer and agentTool are the same as an agent spells them.
	agentServer string
	agentTool   glob
	path        pathPattern
}

// NewSet prepares rules. It fails if one of them is not valid.
func NewSet(rules []Rule) (*Set, error) {
	s := &Set{}
	for _, r := range rules {
		p, err := permission.Parse(r.Rule)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", r.ID, err)
		}
		out := rule{Rule: r, kind: p.Kind}
		switch p.Kind {
		case permission.Shell:
			out.text = newGlob(p.Pattern)
			out.marked = map[bool]glob{false: markPattern(p.Pattern, false), true: markPattern(p.Pattern, true)}
			out.inner = inner(p.Pattern)
			out.texts, out.named = []glob{out.text}, nil
			var unclear bool
			if out.named, out.short, unclear = anyCase(p.Pattern); unclear {
				out.folded, out.lower = newGlob(foldPath(p.Pattern)), newGlob(strings.ToLower(p.Pattern))
			}
			out.pathed = unclear || executable.MatchString(p.Pattern)
			if name, rest, quoted := splitName(p.Pattern); quoted {
				out.texts = append(out.texts, newGlob(name+rest))
				out.pathed = strings.ContainsAny(name, `/\`)
			}
		case permission.MCP:
			out.server, out.tool = p.Server, newGlob(p.Tool)
			out.agentServer, out.agentTool = agentName(p.Server), newGlob(agentName(p.Tool))
		default:
			out.path = newPathPattern(p.Pattern)
		}
		switch r.Outcome {
		case Allow, Deny, Ask:
		default:
			return nil, fmt.Errorf("rule %q: unknown outcome %q", r.ID, r.Outcome)
		}
		switch r.Mode {
		case "", Enforce:
			s.enforced = append(s.enforced, out)
		case LogOnly:
			s.logged = append(s.logged, out)
		default:
			return nil, fmt.Errorf("rule %q: unknown mode %q", r.ID, r.Mode)
		}
	}
	return s, nil
}

// endings are those that a program can have on Windows without it being typed: the
// usual PATHEXT, with what PowerShell adds to it, and .ps1.
const endings = ".com .exe .bat .cmd .vbs .vbe .js .jse .wsf .wsh .msc .cpl .ps1"

// ending is one of them, as a regular expression.
var ending = `(?:` + strings.NewReplacer(".", `\.`, " ", "|").Replace(endings) + `)`

// shortened returns a name in lower case without its ending. PowerShell on another
// system than Windows adds only .ps1.
func shortened(name string, windows bool) string {
	i := strings.LastIndexByte(name, '.')
	if i < 1 || name[i-1] == '/' || !has(endings, name[i:]) || !windows && name[i:] != ".ps1" {
		return name
	}
	return name[:i]
}

// executable is a path of a program with its ending, which can have blanks in it.
var executable = regexp.MustCompile(`(?i)^((?:[^"']*?[/\\][^"']*?|[a-z]:[^"']*?|(?:[a-z]\*|\*)(?:[^"' ]| +[^-/"' ])*?)` + ending + `)(?:[ *]|$)`)

// hidden is a path that has a wildcard in place of its first separators.
var hidden = regexp.MustCompile(`(?i)^(?:[a-z]:|(?:\*[^ ]|[a-z]\*)[^ /\\]*(?: +[^-/\\ ][^ /\\]*)*[/\\])`)

// splitName splits a pattern after the name of its program. The name is without its
// quotes, and quoted if it has any: the line can have others, or none. One that
// starts anywhere or can be any program stays as it is.
func splitName(pattern string) (name, rest string, quoted bool) {
	quote := rune(-1)
	skip := false
	for i, b := range pattern {
		switch {
		case skip:
			name, skip = name+string(b), false
		case b == quote:
			quote = -1
		case quote != -1:
			name += string(b)
		case b == '"' || b == '\'':
			if strings.HasPrefix(name, "*") {
				return "", pattern, false
			}
			quote, quoted = b, true
		case (b == '\\' || b == '`') && strings.HasPrefix(pattern[i+1:], " "):
			quoted, skip = true, true
		case b == ' ':
			return name, pattern[i:], quoted && strings.Trim(name, "*") != ""
		default:
			name += string(b)
		}
	}
	return name, "", quoted && quote == -1 && strings.Trim(name, "*") != ""
}

// anyCase are the patterns for a system or shell that ignores the case of a
// program's name: they have that name as line.names does, in lower case, and a path
// with slashes. The end of a path with blanks but without quotes can be in several
// places. short are the same without the name's ending, as in rule; for .exe, out has
// them too. A name with a wildcard before its ending has none: without the ending it
// could be other names, and arguments. A path without quotes and ending can go on after
// a blank, so where its name ends is unclear.
func anyCase(pattern string) (out []glob, short [2][]glob, unclear bool) {
	put := func(to *[]glob, text string) {
		if g := newGlob(text); text != pattern && !slices.ContainsFunc(*to, func(o glob) bool { return slices.Equal(o, g) }) {
			*to = append(*to, g)
		}
	}
	lower := func(name string) string {
		if strings.ContainsAny(name, `/\`) {
			name = strings.ReplaceAll(name, `\`, "/")
		}
		return strings.ToLower(name)
	}
	add := func(name, rest string) {
		put(&out, lower(name)+rest)
		for i := range len(name) {
			if name[i] == '*' { // the name can end there, and an argument follow
				put(&out, lower(name[:i])+name[i:]+rest)
			}
		}
		name, after := name, ""
		if i := strings.IndexByte(name, '*'); i >= 0 {
			name, after = name[:i], name[i:]
		}
		name = lower(name)
		all := shortened(name, true)
		if all == name {
			return
		}
		to := []*[]glob{&short[0]}
		switch name[len(all):] {
		case ".exe":
			to = append(to, &out) // only Windows has these
		case ".ps1":
			to = append(to, &short[1])
		}
		for _, to := range to {
			if strings.Trim(after, "*") == "" {
				put(to, all+rest)
			}
			if after != "" {
				put(to, all+" "+after+rest) // not another name that starts the same
			}
		}
	}
	if name, rest, quoted := splitName(pattern); quoted {
		add(name, rest)
		return out, short, false
	}
	name, _, _ := strings.Cut(pattern, " ")
	add(name, pattern[len(name):])
	if !strings.ContainsAny(name, `/\`) && !hidden.MatchString(pattern) && !executable.MatchString(pattern) {
		return out, short, false
	}
	if at := executable.FindStringSubmatchIndex(pattern); at != nil {
		word, _, _ := strings.Cut(pattern[at[3]:], " ")
		add(pattern[:at[3]+len(word)], pattern[at[3]+len(word):])
	} else {
		unclear = true
	}
	for { // the words after it that have a separator
		rest := strings.TrimLeft(pattern[len(name):], " ")
		next, _, _ := strings.Cut(rest, " ")
		if !strings.ContainsAny(next, `/\`) {
			break
		}
		name = pattern[:len(pattern)-len(rest)+len(next)]
	}
	add(name, pattern[len(name):])
	return out, short, unclear
}

// foldPath returns s without the differences in case and between the separators of paths.
func foldPath(s string) string { return strings.ToLower(strings.ReplaceAll(s, `\`, "/")) }

// Evaluate decides about one call. Deny beats ask, and ask beats allow; of
// several such rules, the first one counts.
//
// A deny or ask rule counts if it matches any part of the call: one command of
// a line, or the path with or without its links. An allow rule skips the
// agent's own question, so every part needs one, and the line has to be
// understood in full.
func (s *Set) Evaluate(c Call) Decision {
	left := work(maxWork)
	var v subject
	switch c.Kind {
	case permission.Shell:
		v = newLine(c, &left)
	case permission.Read, permission.Write:
		v = newFile(c, &left)
	case permission.MCP:
		v = newMCPCall(c, &left)
	default:
		return Decision{}
	}
	d := decide(s.enforced, c.Kind, v, &left)
	if d.Outcome == Deny {
		return d // now, since the time for a decision is short
	}
	if would := decide(s.logged, c.Kind, v, &left); would != (Decision{}) {
		d.WouldBe = &would
	}
	return d
}

// maxWork is how much work one call may take, in comparisons that fail at once:
// everything that grows with the call, or with the call and the rules, counts.
// A script of 90 KB and 500 rules need about a third of it.
const maxWork = 40_000_000

// work is how much of it is left.
type work int

// match compares s with a pattern. ok is false if there is not enough work
// left: then the comparison is not made and its result is not known.
func (w *work) match(g glob, s string) (match, ok bool) {
	if !g.ends(s) {
		return false, w.take(1) // as most do
	}
	return w.take(2+len(s)/8+len(g)/4) && g.match(s), *w >= 0
}

func (w *work) take(n int) bool {
	*w = max(*w-work(n), -1)
	return *w >= 0
}

// subject is a call as rules of its kind see it.
type subject interface {
	// restricted reports whether a deny or ask rule matches, and if not, why that
	// may be wrong.
	restricted(r *rule) (match bool, why gap)
	// parts is how many parts need an allow rule, 0 if none can allow it.
	parts() int
	// allowed reports whether an allow rule matches a part. With a reason why,
	// what the part runs cannot be told, so that it does not count.
	allowed(part int, r *rule) (match bool, why gap)
}

func decide(rules []rule, kind permission.Kind, v subject, left *work) Decision {
	var unknown gap
	for _, outcome := range []Outcome{Deny, Ask} {
		before := unknown // a deny may beat the ask
		for i := range rules {
			r := &rules[i]
			if r.kind != kind || r.Outcome != outcome {
				continue
			}
			match, why := v.restricted(r)
			if match {
				return Decision{Outcome: outcome, RuleID: r.ID, Reason: r.Reason, Gap: before.code()}
			}
			unknown |= why
		}
	}
	if unknown != 0 {
		return Decision{Gap: unknown.code()}
	}
	var first *rule
	for part := range v.parts() {
		by := (*rule)(nil)
		for i := range rules {
			r := &rules[i]
			if r.kind != kind || r.Outcome != Allow {
				continue
			}
			match, why := v.allowed(part, r)
			if match && why == 0 {
				by = r
				break
			}
			if match {
				unknown |= why
			}
			if !left.take(0) {
				return Decision{Gap: WorkLimit}
			}
		}
		if by == nil {
			return Decision{Gap: unknown.code()}
		}
		if first == nil {
			first = by
		}
	}
	if first == nil {
		return Decision{}
	}
	return Decision{Outcome: Allow, RuleID: first.ID, Reason: first.Reason}
}

// glob is a pattern split at its wildcards.
type glob []string

// Several wildcards in a row are one.
func newGlob(pattern string) glob { return strings.Split(stars.ReplaceAllString(pattern, "*"), "*") }

var stars = regexp.MustCompile(`\*{2,}`)

// canStart reports whether the pattern could match a text that starts with s.
func (g glob) canStart(s string) bool {
	return strings.HasPrefix(s, g[0]) || strings.HasPrefix(g[0], s)
}

// ends reports whether s starts and ends as the pattern does.
func (g glob) ends(s string) bool {
	first, last := g[0], g[len(g)-1]
	if len(g) == 1 {
		return s == first
	}
	return len(s) >= len(first)+len(last) && strings.HasPrefix(s, first) && strings.HasSuffix(s, last)
}

func (g glob) match(s string) bool {
	if len(g) == 1 || !g.ends(s) {
		return g.ends(s)
	}
	first, last := g[0], g[len(g)-1]
	s = s[len(first) : len(s)-len(last)]
	for _, part := range g[1 : len(g)-1] {
		i := strings.Index(s, part)
		if i < 0 {
			return false
		}
		s = s[i+len(part):]
	}
	return true
}
