package toolrule

import (
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	// maxNesting is how deep substitutions and shells in shells are followed.
	maxNesting = 16
	// maxScripts is how many texts of a line are read as commands. A shell in
	// a substitution is read twice, so nesting them doubles the work.
	maxScripts = 256
)

// line is a call of the shell.
type line struct {
	raw, os string
	// null: the shell has /dev/null.
	null bool
	// foreign: the names of PowerShell and cmd.exe count.
	foreign bool
	// powershell: the text is read as PowerShell does. unknown: the line's shell isn't known.
	powershell, unknown bool
	// naming is that of the shell that reads the text at the moment.
	naming
	// widest is all of them together that the line has had, and inside: the text is one
	// that cmd.exe or PowerShell got from the line.
	widest naming
	inside bool
	// folded: the commands have their folded forms.
	folded bool
	// escaped: the text is a copy for cmd.exe, with more backslashes than the line has.
	escaped bool
	// first: the next text is the line itself. own are then the places in it where its
	// own shell, if it is known to be a POSIX one, runs a command that starts no other.
	first bool
	own   map[int]bool
	// commands are the simple commands anywhere in it, as each shell reads it.
	commands []simple
	// joined are more of them, which no allow rule has to agree with.
	joined []simple
	// missing is why commands may lack something of the line.
	missing gap
	// plain: every part is on the short list that an allow rule needs.
	plain bool
	long  bool
	// scripts, read and from are for the reading by one shell: how many texts
	// were read, their size, and where its commands start.
	scripts, read, from int
	// fragments are more texts that a deny or ask rule can match, when the line
	// is not understood.
	fragments []simple
	// left is for all of it, and whole for the line as a whole, which counts
	// also if the rest is too much.
	left  *work
	whole work
	// evaluated is what the line has for arithmetic to run a text as commands.
	evaluated evaluated
}

// naming is how a shell finds a program by its name.
type naming struct {
	// anyCase: the name can be written in any case. That is also so on Linux if the
	// shell isn't known, since PowerShell ignores it for its own commands.
	anyCase bool
	// endings: the ending can be left out, any (0) or only .ps1 (1), as in rule.short.
	// Not set, it is -1.
	endings int
}

// with is what one of the two shells or the other finds.
func (n naming) with(o naming) naming {
	n.anyCase = n.anyCase || o.anyCase
	if o.endings == 0 || n.endings < 0 {
		n.endings = o.endings
	}
	return n
}

// texts are the patterns of a rule for a command of such a shell.
func (n naming) texts(r *rule) []glob {
	texts := r.texts
	if n.anyCase && len(r.named) > 0 {
		texts = slices.Concat(texts, r.named)
	}
	if n.endings >= 0 && len(r.short[n.endings]) > 0 {
		texts = slices.Concat(texts, r.short[n.endings])
	}
	return texts
}

// simple is one command, without what the shell does around it.
type simple struct {
	// raw is the command as written. forms are it and the ways to write it
	// without quotes and without the variables set for it.
	raw   string
	forms []string
	// folded are the forms for rule.folded or rule.lower, once a rule needs them, and
	// maybeFolded and openFolded those of maybe and open.
	folded, maybeFolded, openFolded []string
	// paths are more forms, for rules with a path, and unsure those without the directory
	// if that can be another one. maybe are those of a text that may be no path. See place.go.
	paths, unsure, maybe []string
	// marked is raw with a mark at each path that leads up, "" if there is none, and
	// backslash if one separates names. See up.
	marked    string
	backslash bool
	// open are what is known of a form up to where it is not: the shell or
	// another program puts something there that the line does not say.
	open []hole
	// writes: its output goes to a file.
	writes bool
	// assigns: it starts with A=b, so its text does not start with its name.
	assigns bool
	// naming is that of the shell which runs it.
	naming naming
	left   *work
}

// hole is a text of which the rest is not known, and why.
type hole struct {
	start string
	why   gap
	of    scope
}

// scope is which rules a hole is for: all, those with a path, or the last parts of those.
type scope int

const (
	everyRule scope = iota
	pathRules
	lastPart
)

// block starts a block of commands in PowerShell.
var block = regexp.MustCompile("(^|[^@$\"'{`])\\{")

// blocks puts the commands of such blocks on lines of their own, and joins the
// lines that a backtick continues.
var blocks = strings.NewReplacer("`\n", " ", "{", "\n", "}", "\n")

// splat is how PowerShell passes arguments that the line does not say.
var splat = regexp.MustCompile(`[ \t]@[A-Za-z_][A-Za-z0-9_]*([ \t;|&)\n]|$)`)

// delayed is a variable of cmd.exe, if it is told to read them late.
var delayed = regexp.MustCompile(`![^!\s]([^!\n]*[^!\s]|:[^!\n]*=[^!\n]*|[^!\n]*:[^!\n]*=[^!\n]*)?!`)

// maxLength is how long a line can be to be read, and maxRead how much of it
// and of the texts in it is read in each reading, since a text can be in another
// one.
// maxCommands is how many commands are looked at, each for every rule.
const (
	maxLength   = 100_000
	maxRead     = 10 * maxLength
	maxCommands = 10_000
)

func newLine(c Call, left *work) subject {
	command := c.Command
	windows := c.OS == "windows"
	unknown := c.Shell != POSIX && c.Shell != PowerShell
	l := &line{raw: strings.TrimSpace(command), os: c.OS, plain: true, left: left, whole: maxWork / 4}
	l.null = !windows || c.Shell == POSIX
	l.anyCase = c.OS != "linux" || c.Shell != POSIX
	switch {
	case windows:
		l.endings = 0
	case c.Shell != POSIX:
		l.endings = 1
	default:
		l.endings = -1
	}
	l.widest, l.unknown = l.naming, unknown
	l.first = c.Shell == POSIX
	if len(command) > maxLength {
		// Only the whole text counts, and nothing allows it.
		l.long, l.missing = true, workLimit
		return l
	}
	if c.Shell != PowerShell {
		l.foreign = windows && unknown
		if windows && unknown && strings.Contains(command, "\r\n") {
			l.plain = false
			command = strings.ReplaceAll(command, "\r\n", "\n")
		}
		l.reading(command)
		if dash, ok := l.dash(command); ok {
			l.reading(dash)
		}
	}
	if windows && unknown {
		l.cmd(command)
	}
	if c.Shell != POSIX {
		l.foreign, l.powershell = true, true
		l.reading(command)
	}
	if l.evaluated.gap() {
		l.missing |= notUnderstood
	}
	if l.missing != 0 {
		l.addFragments(command)
	}
	return l
}

// addFragments adds the fragments of the line. Which shell reads one isn't known, unless
// it is at the place of a command of the line's own shell.
func (l *line) addFragments(command string) {
	for _, f := range fragments(command) {
		of := l.widest
		if l.own[f.at] {
			of = l.naming
		}
		l.fragments = append(l.fragments, simple{forms: f.texts, naming: of})
	}
}

// both is the redirection &>. The end of a line can be joined in the middle.
var both = regexp.MustCompile(`&((?:\\\n)*)>`)

// dash is the line as dash reads it, where it does so differently: &> is & and
// then >. On Windows, sh is bash.
func (l *line) dash(src string) (string, bool) {
	if l.os == "windows" || !both.MatchString(src) {
		return "", false
	}
	return apartAnd(src), true
}

// apartAnd is the text with a blank between & and >, for the shells where these are two.
func apartAnd(src string) string { return both.ReplaceAllString(src, "& $1>") }

// also reads a text only to find more commands: what is not understood of it, isn't of
// the line.
func (l *line) also(read func()) {
	missing, plain := l.missing, l.plain
	read()
	l.missing, l.plain = missing|l.missing&workLimit, plain
}

// reading reads the line as one more shell does.
func (l *line) reading(command string) {
	l.scripts, l.read, l.from = 0, 0, len(l.commands)
	l.parse(command, 0)
	if l.from == 0 || !l.left.take(len(command)) {
		return
	}
	// Most commands are the same in all of them.
	seen := make(map[string]bool, l.from)
	for i := range l.from {
		seen[l.commands[i].key()] = true
	}
	added := slices.DeleteFunc(l.commands[l.from:], func(c simple) bool { return seen[c.key()] })
	l.commands = l.commands[:l.from+len(added)]
}

// key is the same for commands that no rule can tell apart.
func (s *simple) key() string {
	var b strings.Builder
	fmt.Fprint(&b, s.writes, s.assigns, s.naming, s.backslash, len(s.forms), len(s.paths), len(s.unsure), len(s.maybe))
	for _, f := range slices.Concat(s.forms, s.paths, s.unsure, s.maybe, []string{s.raw, s.marked}) {
		b.WriteString("\x00" + f)
	}
	for _, h := range s.open {
		fmt.Fprint(&b, "\x00", h.why, h.of, h.start)
	}
	return b.String()
}

// cmd reads the line as cmd.exe may, on top of the other readings.
func (l *line) cmd(command string) {
	l.escaped = true
	defer func() { l.escaped = false }()
	// A backslash escapes nothing, and a carriage return can end a line.
	other := strings.ReplaceAll(command, `\`, `\\`)
	if other != command || strings.Contains(command, "\r") {
		l.reading(strings.ReplaceAll(other, "\r", "\n"))
	}
	// The name of a command can end without a blank.
	apart := cmdApart(other)
	if apart != other {
		l.reading(apart)
	}
	// No allow rule has to agree with these: they are only there to find more.
	split, ok := cmdSplit(other)
	if unescaped, _ := cmdSplit(command); !ok || !cmdLine(unescaped, false) {
		l.missing |= notUnderstood
	}
	allowable, plain := len(l.commands), l.plain
	for _, text := range cmdJoins(split) {
		l.reading(text)
	}
	last := ""
	for _, text := range []string{apart, split} {
		if starts := cmdStarts(text); starts != text && starts != last {
			l.also(func() { l.reading(starts) })
			last = starts
		}
	}
	for i := range l.commands[allowable:] {
		// The options after a semicolon are rarely ones of the command before it.
		c := &l.commands[allowable+i]
		c.open = slices.DeleteFunc(c.open, func(h hole) bool { return h.why&runsCode == 0 })
	}
	if split != other && split != apart {
		l.reading(split)
	}
	l.plain = plain
	l.joined = slices.Clone(l.commands[allowable:])
	l.commands = l.commands[:allowable]
	if strings.ContainsAny(command, "'%^#\r") || delayed.MatchString(command) || splat.MatchString(command) || cmdWord.MatchString(command) || !cmdLine(cmdApart(command), false) {
		l.missing |= notUnderstood
	}
	if block.MatchString(other) || strings.Contains(other, "`\n") {
		l.reading(blocks.Replace(other))
		l.missing |= notUnderstood
	}
	// A line also ends in double quotes.
	lines := strings.Split(command, "\n")
	if slices.ContainsFunc(lines[:len(lines)-1], func(s string) bool { return strings.Count(s, `"`)%2 != 0 }) {
		l.missing |= notUnderstood
	}
}

func (l *line) restricted(r *rule) (match bool, why gap) {
	if l.raw == "" {
		return false, notEvaluable
	}
	match, ok := l.whole.match(r.text, l.raw)
	if match {
		return true, 0
	}
	if !ok || !l.left.take(0) {
		return false, workLimit
	}
	var folded glob
	fold := strings.ToLower
	switch l.os {
	case "windows":
		folded, fold = r.folded, foldPath
	case "darwin":
		folded = r.lower
	}
	if folded != nil && !l.folded {
		l.fold(fold)
	}
	of := map[naming][]glob{} // few shells are in a line
	texts := func(n naming) []glob {
		t, ok := of[n]
		if !ok {
			t = n.texts(r)
			of[n] = t
		}
		return t
	}
	matches := func(texts []glob, s string) bool {
		return slices.ContainsFunc(texts, func(g glob) bool {
			match, _ := l.left.match(g, s)
			return match
		})
	}
	matched := func(c simple) bool {
		t := texts(c.naming)
		return slices.ContainsFunc(c.forms, func(s string) bool { return matches(t, s) }) ||
			r.pathed && slices.ContainsFunc(c.paths, func(s string) bool { return matches(t, s) }) ||
			folded != nil && slices.ContainsFunc(c.folded, func(s string) bool { return matches([]glob{folded}, s) })
	}
	if slices.ContainsFunc(l.commands, matched) || slices.ContainsFunc(l.joined, matched) || slices.ContainsFunc(l.fragments, matched) {
		return true, 0
	}
	why = l.missing
	last := map[naming][]glob{}
	lastly := func(n naming) []glob {
		if last[n] == nil {
			last[n] = lastParts(append(slices.Clone(texts(n)), folded))
		}
		return last[n]
	}
	for _, commands := range [][]simple{l.commands, l.joined} {
		for i := range commands {
			for n, h := range commands[i].open {
				if h.of != everyRule && !r.pathed || !l.left.take(1) {
					continue
				}
				of := texts
				if h.of == lastPart {
					of = lastly
				}
				if slices.ContainsFunc(of(commands[i].naming), func(g glob) bool { return g.canStart(h.start) }) ||
					h.of != lastPart && folded != nil && n < len(commands[i].openFolded) && folded.canStart(commands[i].openFolded[n]) {
					why |= h.why
				}
			}
			if r.pathed && slices.ContainsFunc(commands[i].unsure, func(s string) bool { return matches(lastly(commands[i].naming), s) }) {
				why |= notUnderstood
			}
			if r.pathed && (slices.ContainsFunc(commands[i].maybe, func(s string) bool { return matches(texts(commands[i].naming), s) }) ||
				folded != nil && slices.ContainsFunc(commands[i].maybeFolded, func(s string) bool { return matches([]glob{folded}, s) })) {
				why |= notUnderstood
			}
		}
	}
	if !l.left.take(0) {
		why |= workLimit
	}
	return false, why
}

// fold sets the folded forms of all commands.
func (l *line) fold(fold func(string) string) {
	l.folded = true
	for _, commands := range [][]simple{l.commands, l.joined, l.fragments} {
		for i := range commands {
			c := &commands[i]
			for _, s := range slices.Concat(c.forms, c.paths) {
				if !l.left.take(1 + len(s)/8) {
					return
				}
				if s = fold(s); !slices.Contains(c.folded, s) {
					c.folded = append(c.folded, s)
				}
			}
		}
	}
	for _, commands := range [][]simple{l.commands, l.joined} {
		for i := range commands {
			c := &commands[i]
			for _, h := range c.open {
				if !l.left.take(1 + len(h.start)/8) {
					return
				}
				c.openFolded = append(c.openFolded, fold(h.start))
			}
			for _, s := range c.maybe {
				if !l.left.take(1 + len(s)/8) {
					return
				}
				c.maybeFolded = append(c.maybeFolded, fold(s))
			}
		}
	}
}

func (l *line) parts() int {
	if l.long {
		return 0
	}
	if l.missing != 0 || !l.plain {
		// Without an allowed part, only a rule for exactly this line counts.
		return min(1, len(l.raw))
	}
	return len(l.commands)
}

func (l *line) allowed(part int, r *rule) (match bool, why gap) {
	if len(r.text) == 1 && r.text[0] == l.raw {
		return true, 0 // exactly this line
	}
	if l.missing != 0 || !l.plain {
		return false, 0
	}
	c := l.commands[part]
	if c.writes || c.assigns {
		return false, 0
	}
	if slices.ContainsFunc(r.inner, func(mark string) bool { return strings.Contains(c.marked, mark) }) {
		return false, 0
	}
	match, _ = l.left.match(r.text, c.raw)
	if match && c.marked != "" {
		match, _ = l.left.match(r.marked[c.backslash], c.marked)
	}
	if len(r.text) > 1 {
		for _, h := range c.open {
			why |= h.why
		}
	}
	return match, why
}

// parse adds the commands of src.
func (l *line) parse(src string, depth int) {
	l.scripts++
	l.read += len(src)
	if l.scripts > maxScripts || l.read > maxRead || !l.left.take(len(src)) {
		l.missing |= workLimit
		return
	}
	first := l.first
	l.first = false
	l.plain = l.plain && plain(src, l.null)
	numbers := l.evaluated.numbers
	defer func() { l.evaluated.numbers = numbers }()
	if !l.powershell { // which has other variables
		l.evaluated.numbers = given(src)
	}
	var p *splitter
	if l.powershell {
		p = splitPowerShell(src, l.null, depth, l.left)
	} else {
		p = &splitter{src: src, null: l.null, depth: depth, tries: new(int), left: l.left, evaluated: &l.evaluated}
		p.list(0)
		l.evaluated.agree(p.commands)
		p.bad = p.bad || len(p.docs) > 0 || slices.ContainsFunc(defaults.FindAllStringSubmatch(src, -1), func(m []string) bool { return !shellVariable(m[1]) })
	}
	if p.refused && l.unknown && depth == 0 {
		// Another shell runs it, or PowerShell runs its other lines: these are only for
		// denials. What follows a << is rather a here-document, which has no commands.
		if text := strings.Index(src, "<<"); text >= 0 {
			p.commands = slices.DeleteFunc(p.commands, func(c *command) bool { return c.end > text })
		}
		at := len(l.commands)
		l.also(func() { l.add(p, src, false) })
		for _, c := range l.commands[at:] {
			c.open, c.unsure, c.maybe = nil, nil, nil
			l.joined = append(l.joined, c)
		}
		l.commands = l.commands[:at]
		return
	}
	if p.limit {
		first = false
		l.missing |= workLimit
	} else if p.bad {
		first = false
		l.missing |= notUnderstood
	} else if !l.powershell {
		if commands, ok := grammatical(src, depth, l.left); !ok || !agrees(commands, src, p.commands) {
			first = false
			l.missing |= notUnderstood
		}
	}
	l.add(p, src, first)
}

// add adds the commands of a text. first: it is the line itself.
func (l *line) add(p *splitter, src string, first bool) {
	for _, c := range p.commands {
		words := c.words
		if !l.powershell {
			if c.odd() {
				l.missing |= notUnderstood
			}
			words = c.unreserved()
		}
		if len(l.commands)-l.from >= maxCommands {
			l.missing |= workLimit
			return
		}
		if len(words) == 0 {
			if c.writes {
				l.missing |= notUnderstood // no command, and yet it can empty a file
			}
			continue
		}
		started := l.simple(c, words, p.depth)
		if first && !started && c.src == src {
			if l.own == nil {
				l.own = map[int]bool{}
			}
			l.own[fragmentAt(src, words[0].start)] = true
		}
		if !l.powershell {
			if other := zsh(words); other != nil {
				l.simple(c, other, p.depth)
			}
		}
	}
}

// written is a part of a command's text as the line has it.
func (l *line) written(c *command, start, end int) string {
	text := strings.TrimSpace(c.src[start:end])
	if l.escaped {
		return unescape.Replace(text)
	}
	return text
}

var unescape = strings.NewReplacer(`\\`, `\`, `\;`, ";")

// simple adds one command, and reports whether it starts a shell that finds programs in
// another way. Then the end of the command can be one for that shell.
func (l *line) simple(c *command, words []word, depth int) (started bool) {
	out := simple{raw: l.written(c, words[0].start, c.end), writes: c.writes, assigns: assignment.MatchString(words[0].text), naming: l.naming, left: l.left}
	out.forms = []string{out.raw, join(words)}
	l.mark(&out, c, words)
	at := len(l.commands)
	l.commands = append(l.commands, out)
	own, before := l.naming, l.widest
	l.widest = own
	l.run(&out, run{words: words, end: c.end}, c, depth)
	out.naming = l.widest
	if l.escaped { // no shell takes the backslash away in single quotes
		for i := range out.forms {
			out.forms[i] = strings.ReplaceAll(out.forms[i], `\;`, ";")
		}
		for i := range out.open {
			out.open[i].start = strings.ReplaceAll(out.open[i].start, `\;`, ";")
		}
	}
	l.naming, l.widest = own, before.with(l.widest)
	l.commands[at] = out
	return out.naming != own
}

// unreserved returns the words after the reserved ones.
func (c *command) unreserved() []word {
	n := c.reserved()
	if n > 0 && n < len(c.words) && c.words[n-1].text == "time" {
		n-- // it has options, and is a program in other shells
	}
	words := c.words[n:]
	if len(words) > 2 && !words[0].quoted && words[0].text == "function" && words[2].reserved() {
		words = words[2:] // its body
	} else if n > 0 && len(words) > 1 && c.words[n-1].text == "coproc" && words[1].reserved() {
		words = words[1:] // after the name
	}
	for len(words) > 0 && words[0].reserved() && words[0].text != "time" {
		words = words[1:]
	}
	return words
}

var position = regexp.MustCompile(`^[0-9]+\+?=`)

// zsh returns the command that only zsh finds in these words, nil for none.
func zsh(words []word) []word {
	changed := false
	for len(words) > 0 {
		first := words[0]
		// A block needs no blank there, and ! can follow &! or &|.
		rest := strings.TrimLeft(first.text, "{!")
		if n := len(first.text) - len(rest); n > 0 && len(first.text) > 1 {
			if !changed {
				words, changed = slices.Clone(words), true
			}
			words[0].text = rest
			words[0].start += n
			if last := &words[len(words)-1]; strings.HasPrefix(first.text, "{") && len(last.text) > 1 {
				last.text = strings.TrimSuffix(last.text, "}")
			}
		}
		if !changed || words[0].text != "" && !words[0].reserved() {
			break
		}
		words = words[1:]
	}
	if len(words) == 0 {
		return nil
	}
	// It can set $1, also after other variables.
	n, sets := 0, false
	for n < len(words) && (position.MatchString(words[n].text) || assignment.MatchString(words[n].text)) {
		sets = sets || position.MatchString(words[n].text)
		n++
	}
	if sets && n < len(words) {
		return words[n:]
	}
	if words[0].text == "[[" {
		// A command can follow the test of a loop.
		if n := slices.IndexFunc(words, func(w word) bool { return w.text == "]]" }); n > 0 && n+1 < len(words) {
			return words[n+1:]
		}
	}
	if !changed {
		return nil
	}
	return words
}

// reserved are the words of the shell that a command can follow.
var reserved = map[string]bool{
	"if": true, "then": true, "elif": true, "else": true, "fi": true, "while": true, "until": true,
	"do": true, "done": true, "esac": true, "{": true, "}": true, "!": true, "time": true, "coproc": true,
}

// reserved is how many reserved words the command starts with.
func (c *command) reserved() int {
	n := 0
	for n < len(c.words) && c.words[n].reserved() {
		n++
	}
	return n
}

func (w word) reserved() bool { return !w.quoted && reserved[w.text] }

func join(words []word) string {
	text := make([]string, len(words))
	for i, w := range words {
		text[i] = w.text
	}
	return strings.Join(text, " ")
}

var (
	assignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[.*\])?\+?=`)
	identifier = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

// scripts are the texts that a command runs as shell commands, if it is a
// shell or a builtin such as eval. stdin is what the line itself gives it to
// read. known is false if it reads them from elsewhere. file is the words from
// the name of a script on: what is in it is not looked at. src is the text of the
// words.
func scripts(name string, words []word, src string, stdin []string) (texts []string, file []word, known bool) {
	// Words that the line does not say can be options, or nothing.
	said := !slices.ContainsFunc(words[1:], func(w word) bool { return w.expands })
	switch name {
	case "eval":
		return []string{join(words[1:])}, nil, said && (len(words) == 1 || !strings.HasPrefix(words[1].text, "-"))
	case "trap":
		if len(words) > 1 && words[1].text == "--" {
			words = words[1:]
		}
		if len(words) > 2 {
			return []string{words[1].text}, nil, said
		}
		return nil, nil, said
	case "alias":
		return nil, nil, said && !slices.ContainsFunc(words, func(w word) bool { return strings.Contains(w.text, "=") })
	case "mapfile", "readarray":
		return nil, nil, said && !slices.ContainsFunc(words, func(w word) bool { return strings.HasPrefix(w.text, "-") && strings.Contains(w.text, "C") })
	case "source", ".":
		n := slices.IndexFunc(words[1:], func(w word) bool { return w.expands || !strings.HasPrefix(w.text, "-") })
		if n >= 0 {
			file, said = words[1+n:], !words[1+n].expands
		}
		return stdin, file, said && (len(stdin) > 0 || !slices.ContainsFunc(words, func(w word) bool { return device(w.text) }))
	case "invoke-expression":
		words = words[1:]
		if len(words) > 0 && strings.EqualFold(words[0].text, "-command") {
			words = words[1:]
		}
		return []string{join(words)}, nil, false
	case "cmd":
		return cmdTexts(words, src, said, stdin)
	case "powershell", "pwsh":
		for i := 1; i < len(words); i++ {
			switch option := strings.ToLower(words[i].text); {
			case has("-c -command", option):
				if rest := join(words[i+1:]); rest != "" && rest != "-" {
					return []string{rest}, nil, said
				}
				return stdin, nil, false
			case has("-nologo -noprofile -nop -noninteractive -noexit -sta -mta", option):
			case has("-executionpolicy -ep -ex -windowstyle -w", option):
				i++
			default:
				said = false // the text can start here
			}
		}
		return stdin, nil, false
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "ash", "hush":
	default:
		return nil, nil, true
	}
	command, input, exact := false, false, true
	for i := 1; i < len(words); i++ {
		w := words[i].text
		if words[i].expands && !command {
			exact = false // it can be options, or nothing
			continue
		}
		if w == "-" || w == "--" {
			exact = false // what follows is not the same in every shell
			continue
		}
		if w == "" || w[0] != '-' && w[0] != '+' {
			switch {
			case command:
				return []string{w}, nil, exact
			case input:
				return stdin, nil, exact && len(stdin) > 0
			}
			return stdin, words[i:], exact && (len(stdin) > 0 || !device(w))
		}
		if strings.HasPrefix(w, "--") {
			switch w {
			case "--rcfile", "--init-file":
				i++ // the file's name
				exact = exact && (i >= len(words) || !words[i].expands && !device(words[i].text))
			case "--login", "--noprofile", "--norc", "--posix", "--restricted", "--verbose", "--noediting":
			default:
				exact = false
			}
			continue
		}
		options := w[1:]
		command = command || strings.Contains(options, "c")
		input = input || strings.Contains(options, "s")
		if value := strings.IndexAny(options, "oO"); value >= 0 {
			exact = exact && value == len(options)-1
			if value == len(options)-1 {
				i++ // the option's name
			}
			exact = exact && (i >= len(words) || has(shellOptions, words[i].text))
		}
		known := "bcefhilmnoprsuvxBCEHOPT"
		if name == "fish" {
			known = "cil" // others have a value, which can be commands
		}
		exact = exact && strings.Trim(options, known) == ""
	}
	return stdin, nil, exact && !command && len(stdin) > 0
}

// cmdOption are the options of cmd.exe before the one that a text follows, cmdUsual
// is that one and cmdText all that can be it. All of them can be joined, also with the text.
var (
	cmdOption = regexp.MustCompile(`(?i)^/(?:[adqsu]|[efv]:(?:on|off)|t:[0-9a-f]+)$`)
	cmdUsual  = regexp.MustCompile(`(?i)^/[ck]$`)
	cmdText   = regexp.MustCompile(`(?i)^/(?:/?[adqsu]|/?[efvt]:[a-z0-9]+|/)*?/?[ckr]`)
)

// cmdTexts are what cmd.exe can take as the text to run: a program's path in
// quotes stays one, and the quotes around all of it don't count.
func cmdTexts(words []word, src string, known bool, stdin []string) ([]string, []word, bool) {
	var texts []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(texts, s) {
			texts = append(texts, s)
		}
	}
	quoted := func(s string) {
		s = strings.TrimSpace(s)
		if last := strings.LastIndexByte(s, '"'); last > 0 && s[0] == '"' {
			add(s[1:last] + s[last+1:])
			if strings.Count(s, `"`) != 2 || strings.ContainsAny(s[:last], "&<>()@^|") {
				return
			}
		}
		add(s)
	}
	for i := 1; i < len(words); i++ {
		option := words[i].text
		if cmdOption.MatchString(option) {
			continue
		}
		start := cmdText.FindString(option)
		if start == "" && option == "-c" {
			start = option
		}
		if start == "" {
			known = false // it can still follow
			continue
		}
		known = known && cmdUsual.MatchString(option)
		rest := words[i+1:]
		if joined := option[len(start):]; joined != "" {
			add(joined + " " + join(rest))
		}
		if len(rest) == 0 {
			break
		}
		add(join(rest))
		var again strings.Builder
		for _, w := range rest {
			if strings.ContainsAny(w.text, " \t") && !strings.Contains(w.text, `"`) {
				again.WriteString(` "` + w.text + `"`)
			} else {
				again.WriteString(" " + w.text)
			}
		}
		quoted(again.String())
		if raw := src[rest[0].start-words[0].start:]; strings.Contains(raw, `"`) && !strings.Contains(raw, "'") && !strings.Contains(raw, `\"`) {
			quoted(raw)
		}
		if cmdUsual.MatchString(option) {
			break
		}
	}
	if len(texts) == 0 {
		return stdin, nil, false
	}
	return texts, nil, known
}

// device reports whether a file can be what the line itself writes.
func device(file string) bool { return devices.MatchString(path.Clean(file)) }

// devices also has paths that lead there from another directory.
var devices = regexp.MustCompile(`(?i)^/(dev|proc)/|(^|/)(dev/(stdin|fd|tty|pts|shm|tcp|udp)|proc/(self|thread-self|[0-9]+))(/|$)`)

// splitter splits a line of a POSIX shell or bash into simple commands. It is
// not strict: it finds what it can, and says in bad that there may be more.
type splitter struct {
	src   string
	null  bool // the shell has /dev/null
	pos   int
	depth int
	bad   bool
	// limit: it is too deep or too much, and the rest was not read.
	limit bool
	// refused is that of powershell. Then bad is set too.
	refused  bool
	commands []*command
	docs     []heredoc // whose text starts on the next line
	// closed is the first ] from closedFrom on, or the end.
	closedFrom, closed int
	// modified: the text was searched for modifiers of zsh.
	modified bool
	// texts are where the comments and here-documents are.
	texts [][2]int
	// expanded: an expansion was read.
	expanded bool
	// tries counts the texts that are read more than once, for the whole line.
	tries *int
	left  *work
	// evaluated is for the whole line.
	evaluated *evaluated
}

type command struct {
	src    string // that word.start and end are in
	words  []word
	end    int
	writes bool
	stdin  []string
	// open: stdin has expansions, which can be more commands.
	open bool
	// assigns: after the reserved words that it starts with there was an
	// assignment, and named: a word that is none.
	assigns, named bool
}

func (c *command) add(w word) {
	c.words = append(c.words, w)
	switch {
	case !c.assigns && !c.named && w.reserved():
	case assignment.MatchString(w.text):
		c.assigns = true
	default:
		c.named = true
	}
}

type word struct {
	// text is the word as the command gets it. Expansions stay as written.
	text   string
	start  int
	quoted bool
	// expands: the shell puts something else in its place, or a part of it.
	expands bool
	// splits: that can be several words, of which one is an option. The names
	// of files are not looked at.
	splits bool
	// braces: it is several words, a{b,c}.
	braces bool
	// block: it has a brace without its other one, which zsh can see as the start
	// or end of a block.
	block bool
}

type heredoc struct {
	end     string
	literal bool // no expansions
	tabs    bool // in front of a line do not count
	command *command
}

// enter counts a level of nesting, and gives up on the rest at the limit.
func (p *splitter) enter() bool {
	if p.depth++; p.depth <= maxNesting {
		return true
	}
	p.limit, p.pos = true, len(p.src)
	return false
}

// again counts a text of this size that is read once more, and refuses at the
// limit.
func (p *splitter) again(size int) bool {
	if *p.tries++; *p.tries <= maxScripts && p.left.take(size) {
		return true
	}
	p.limit = true
	return false
}

// next returns where the token ends if it comes next, and 0 if it does not.
// As in the shell, a backslash at the end of a line joins it with the next.
func (p *splitter) next(token string) int {
	at := p.pos
	for i := range len(token) {
		for strings.HasPrefix(p.src[at:], "\\\n") {
			at += 2
		}
		if at == len(p.src) || p.src[at] != token[i] {
			return 0
		}
		at++
	}
	return at
}

// skip reads the token if it comes next.
func (p *splitter) skip(token string) bool {
	end := p.next(token)
	if end > 0 {
		p.pos = end
	}
	return end > 0
}

// list reads commands up to and including the byte end, 0 for all.
func (p *splitter) list(end byte) {
	defer func() { p.depth-- }()
	if !p.enter() {
		return
	}
	c := &command{src: p.src}
	cases := 0      // that are open, where a ) ends a pattern
	comment := true // a # would start one
	finish := func() {
		n := c.reserved()
		for _, w := range c.words[:n] {
			if w.text == "esac" {
				cases = max(cases-1, 0)
			}
		}
		// In "case x in case)", the second one is a pattern.
		if words := c.words[n:]; len(words) > 1 && !words[0].quoted && words[0].text == "case" {
			if cases++; len(words) > 3 && words[3].text == "esac" {
				cases--
			}
		}
		if len(c.words) > 0 || c.writes {
			p.commands = append(p.commands, c)
		}
		c = &command{src: p.src}
	}
	for p.pos < len(p.src) {
		at, wasComment := p.src[p.pos], comment
		comment = true
		switch {
		case strings.HasPrefix(p.src[p.pos:], "\\\n"):
			p.pos += 2
			comment = wasComment
		case at == end && end != 0:
			p.pos++
			finish()
			if at == ')' && cases > 0 {
				p.bad = true
				continue
			}
			return
		case at == ' ' || at == '\t':
			p.pos++
		case at == '\n':
			p.pos++
			finish()
			p.readDocs()
		case at == '<' || at == '>' || p.next("&>") > 0:
			p.redirect(c)
			c.end = p.pos
			comment = false
		case at == ';' || at == '|' || at == '&':
			p.pos++
			finish()
		case at == '(':
			p.bad = p.bad || !p.opens(c)
			p.pos++
			if inner := p.pos; len(c.words) == c.reserved() && p.skip("(") {
				if p.arithmetic() {
					p.bad = true // it can set variables
					continue
				}
				p.pos = inner
			}
			if len(c.words) > 0 && p.pos > 1 && p.src[p.pos-2] == '=' {
				p.bad = true // an array, whose words are no commands
			}
			finish()
			p.list(')')
		case at == ')':
			p.pos++
			p.bad = true
			finish()
		case at == '#' && wasComment:
			from := p.pos
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
			p.texts = append(p.texts, [2]int{from, min(p.pos+1, len(p.src))})
		default:
			w := p.word(!c.named)
			redirected := p.next("<") > 0 || p.next(">") > 0
			// In some shells, this is a variable for the descriptor.
			p.bad = p.bad || redirected && strings.HasPrefix(w.text, "{") && strings.HasSuffix(w.text, "}")
			if descriptor := redirected && !w.quoted && strings.Trim(w.text, "0123456789") == ""; !descriptor && (w.text != "" || w.quoted) {
				c.add(w)
				c.end = p.pos
			}
			comment = false
		}
	}
	finish()
	p.bad = p.bad || end != 0
}

// substitution reads $(...), <(...) or >(...), after the first parenthesis.
func (p *splitter) substitution(quoted bool) {
	start, texts := p.pos, len(p.texts)
	p.list(')')
	if !p.bad && !p.limit {
		p.bad = !p.samePlace(start, quoted, p.texts[texts:])
	}
}

func (p *splitter) blanks() {
	for p.skip(" ") || p.skip("\t") {
	}
}

// redirect reads a redirection of c with its target.
func (p *splitter) redirect(c *command) {
	start := p.pos
	switch {
	case p.skip("<("), p.skip(">("):
		p.substitution(false)
		// The command gets the name of a file for it.
		c.add(word{text: p.src[start:p.pos], start: start, expands: true})
		return
	case p.skip("<<<"):
		p.blanks()
		w := p.word(false)
		c.stdin, c.open = append(c.stdin, w.text), c.open || w.expands
		return
	case p.skip("<<"):
		tabs := p.skip("-")
		p.blanks()
		w := p.word(false)
		p.bad = p.bad || w.text == ""
		p.docs = append(p.docs, heredoc{end: w.text, literal: w.quoted, tabs: tabs, command: c})
		return
	}
	var operator strings.Builder
	for more := true; more; {
		more = false
		for _, o := range []string{"<", ">", "&", "|"} {
			if p.skip(o) {
				operator.WriteString(o)
				more = true
			}
		}
	}
	p.blanks()
	target := p.word(false)
	// After >&, bash also expands <(...) in double quotes.
	p.bad = p.bad || target.text == "" || strings.Contains(target.text, "(")
	// In zsh, a ! after > belongs to the operator, and the file is the next word.
	p.bad = p.bad || target.text == "!"
	descriptor := strings.HasSuffix(operator.String(), "&") && strings.Trim(target.text, "0123456789-") == ""
	if strings.Contains(operator.String(), ">") && !descriptor && (target.text != "/dev/null" || !p.null) {
		c.writes = true
	}
}

// readDocs reads the texts of the here-documents of the line before.
func (p *splitter) readDocs() {
	docs := p.docs
	p.docs = nil
	for _, d := range docs {
		var body strings.Builder
		found, from := false, p.pos
		for p.pos < len(p.src) {
			text, _, _ := strings.Cut(p.src[p.pos:], "\n")
			p.pos = min(p.pos+len(text)+1, len(p.src))
			if d.tabs {
				text = strings.TrimLeft(text, "\t")
			}
			if found = text == d.end; found {
				break
			}
			body.WriteString(text + "\n")
		}
		p.texts = append(p.texts, [2]int{from, p.pos})
		if d.literal {
			p.evaluated.text(body.String())
		} else {
			d.command.open = d.command.open || strings.ContainsAny(body.String(), "$`")
			p.evaluated.bracket = p.evaluated.bracket || strings.Contains(body.String(), "[")
			p.nested(body.String(), func(in *splitter) { in.quote(&strings.Builder{}, 0, true) })
		}
		if !found {
			// Perhaps this is no here-document, and these are commands.
			p.bad = true
			p.nested(body.String(), func(in *splitter) { in.list(0) })
		}
		d.command.stdin = append(d.command.stdin, body.String())
	}
}

// nested reads src, a text of its own, and adds its commands.
func (p *splitter) nested(src string, read func(*splitter)) {
	if !p.again(len(src)) {
		return
	}
	in := &splitter{src: src, null: p.null, depth: p.depth, tries: p.tries, left: p.left, evaluated: p.evaluated}
	read(in)
	p.bad = p.bad || in.bad || len(in.docs) > 0
	p.limit = p.limit || in.limit
	p.commands = append(p.commands, in.commands...)
}

// word reads one word. It is empty if there is none. If it can be an
// assignment, it can have a subscript, in which only expansions count.
func (p *splitter) word(assignable bool) word {
	w := word{start: p.pos}
	var text strings.Builder
	outer := p.expanded
	p.expanded = false
	braces, brackets, alternatives := false, false, false // the first two are open
	level := 0                                            // of braces
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		if strings.IndexByte(" \t\n;|&()<>", c) >= 0 {
			break
		}
		p.pos++
		switch c {
		case '\\':
			switch {
			case p.pos == len(p.src):
				p.bad = true
			case p.src[p.pos] == '\n':
				p.pos++
			default:
				w.quoted = true
				p.evaluated.text(p.src[p.pos : p.pos+1])
				text.WriteByte(p.src[p.pos])
				p.pos++
			}
		case '\'':
			w.quoted = true
			p.single(&text)
		case '"':
			w.quoted = true
			from := p.pos
			p.quote(&text, '"', true)
			w.splits = w.splits || severalWords.MatchString(p.src[from:p.pos])
		case '$':
			from := p.pos
			quote := p.dollar(&text, false)
			w.quoted = quote || w.quoted
			w.splits = w.splits || !quote && (p.pos > from || variable.MatchString(p.src[p.pos:]))
		case '`':
			p.backticks(&text)
			w.splits = true
		case '[':
			first := !brackets
			brackets = true
			text.WriteByte(c)
			if first && assignable && !w.quoted && identifier.MatchString(strings.TrimSuffix(text.String(), "[")) {
				from, commands := p.pos, len(p.commands)
				p.quote(&text, ']', false)
				p.bad = p.bad || len(p.commands) > commands
				p.evaluated.subscript(strings.TrimSuffix(p.src[from:p.pos], "]"))
				text.WriteByte(']')
				// Without a = it is a pattern for the names of files.
				p.expanded = p.expanded || p.next("=") == 0 && p.next("+=") == 0
			}
		default:
			text.WriteByte(c)
			braces = braces || c == '{'
			switch c {
			case '{':
				level++
			case '}':
				level--
				w.block = w.block || level < 0
			}
			alternatives = alternatives || braces && (c == ',' || c == '.' && p.next(".") > 0)
			p.expanded = p.expanded || c == '*' || c == '?' || brackets && c == ']' || alternatives
		}
	}
	w.text, w.expands = text.String(), p.expanded
	w.block = w.block || level > 0
	p.evaluated.bracket = p.evaluated.bracket || strings.Contains(w.text, "[") && w.text != "[" && w.text != "[["
	w.braces = alternatives
	if alternatives && (strings.HasPrefix(w.text, "-") || strings.Contains(w.text, "=") || strings.HasPrefix(w.text, "{") && strings.ContainsAny(w.text, "-$`")) {
		w.splits = true // a{b,c} is only names
	}
	p.expanded = outer
	return w
}

// quote reads text in which only expansions and quotes count, up to and
// including end, 0 for all. In double quotes and here-documents, a single
// quote is text.
func (p *splitter) quote(text *strings.Builder, end byte, double bool) {
	defer func() { p.depth-- }()
	if !p.enter() {
		return
	}
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		p.pos++
		switch {
		case c == end && end != 0:
			return
		case c == '\\' && p.pos < len(p.src):
			if next := p.src[p.pos]; strings.IndexByte("\"\\$`\n", next) < 0 {
				text.WriteByte('\\')
				text.WriteByte(next)
			} else if next != '\n' {
				p.evaluated.text(string(next))
				text.WriteByte(next)
			}
			p.pos++
		case c == '$':
			p.dollar(text, double)
		case c == '`':
			p.backticks(text)
		case c == '"' && end != '"' && end != 0:
			p.quote(text, '"', true)
		case c == '\'' && !double:
			p.single(text)
		case (c == '<' || c == '>') && !double && p.skip("("):
			p.substitution(double)
		case c == '[' && end == ']':
			text.WriteByte(c)
			p.quote(text, end, double)
			text.WriteByte(end)
		default:
			text.WriteByte(c)
		}
	}
	p.bad = p.bad || end != 0
}

// single reads a text in single quotes, after the first one.
func (p *splitter) single(text *strings.Builder) {
	end := strings.IndexByte(p.src[p.pos:], '\'')
	if end < 0 {
		p.bad, end = true, len(p.src)-p.pos
	}
	text.WriteString(p.src[p.pos : p.pos+end])
	p.evaluated.text(p.src[p.pos : p.pos+end])
	p.pos = min(p.pos+end+1, len(p.src))
}

// dollar reads what follows a $, and reports whether that is a quote. In
// double quotes, $' starts none.
func (p *splitter) dollar(text *strings.Builder, double bool) (quoted bool) {
	start := p.pos - 1
	switch {
	case !double && p.next("\"") > 0:
		return true // a translated text, which is quoted as others are
	case p.skip("("):
		if inner := p.pos; !p.skip("(") || !p.arithmetic() {
			p.pos = inner
			p.substitution(double)
		}
	case p.skip("{"):
		p.parameter(double)
	case p.skip("["):
		// Arithmetic in an old form.
		p.bad = true
		p.quote(&strings.Builder{}, ']', double)
	case !double && p.skip("'"):
		// Its escapes can spell any command, so with one it is not understood.
		from := p.pos
		for p.pos < len(p.src) && p.src[p.pos] != '\'' {
			if p.src[p.pos] == '\\' {
				p.bad = true
				p.pos++
			}
			p.pos++
		}
		if p.pos >= len(p.src) {
			p.bad, p.pos = true, len(p.src)
			return true
		}
		text.WriteString(p.src[from:p.pos])
		p.pos++
		return true
	default:
		p.bare(p.pos)
		p.skip("$") // the process, such as in $$[a]
	}
	text.WriteString(p.src[start:p.pos])
	p.expanded = p.expanded || p.pos > start+1 || variable.MatchString(p.src[p.pos:])
	return false
}

// severalWords is an expansion that is several words also in double quotes.
var severalWords = regexp.MustCompile(`\$(@|\{[^}]*[@*])`)

// variable is what follows a $ that is not itself.
var variable = regexp.MustCompile(`^(\\\n)*[A-Za-z0-9_@*#?!-]`)

// parameterName is what starts the text of an expansion in braces. A subscript
// can follow.
var parameterName = regexp.MustCompile(`^[!#]?([A-Za-z0-9_]+|[@*?$!#-])?`)

// expansion is what is understood before the operator: a variable or its length,
// with a subscript, and the names of an array.
var expansion = regexp.MustCompile(`(?s)^(?:#?(?:[A-Za-z0-9_]+(?:\[.*\])?|[@*?$!#-])|#|![A-Za-z_][A-Za-z0-9_]*\[[@*]\])$`)

// subscript is the length of the [...] at i, 0 for none. It looks for each end
// once.
func (p *splitter) subscript(i int) int {
	if i >= len(p.src) || p.src[i] != '[' {
		return 0
	}
	if i < p.closedFrom || i >= p.closed {
		p.closedFrom, p.closed = i, len(p.src)
		if n := strings.IndexByte(p.src[i:], ']'); n >= 0 {
			p.closed = i + n
		}
	}
	if p.closed == len(p.src) {
		return 0
	}
	return p.closed + 1 - i
}

// parameter reads an expansion in braces, after the first one.
func (p *splitter) parameter(double bool) {
	start := p.pos
	name := len(parameterName.FindString(p.src[p.pos:]))
	if n := p.subscript(p.pos + name); n > 0 {
		in := p.src[p.pos+name+1 : p.pos+name+n-1]
		p.limit = p.limit || !p.left.take(len(in)/16)
		p.evaluated.subscript(in)
		p.bad = p.bad || strings.Contains(in, "$(") || strings.Contains(in, "`")
		name += n
	}
	next := byte('}')
	if p.pos+name < len(p.src) {
		next = p.src[p.pos+name]
	}
	// All other forms evaluate the value, or are of one shell only.
	p.bad = p.bad || !expansion.MatchString(p.src[start:p.pos+name]) || strings.IndexByte("}:-+=?#%/^,", next) < 0
	pattern := strings.IndexByte("#%/^,", next) >= 0
	// A default value in double quotes has single quotes that are text.
	p.quote(&strings.Builder{}, '}', double && !pattern)
	inner := p.src[start:p.pos]
	operand := strings.TrimSuffix(inner[min(name, len(inner)):], "}")
	if rest, ok := strings.CutPrefix(operand, ":"); ok && (rest == "" || strings.IndexByte("-+=?", rest[0]) < 0) {
		p.evaluated.subscript(rest) // a part of the value, ${x:1:2}
	} else if rest, ok := strings.CutPrefix(strings.TrimLeft(operand, ":"), "="); ok {
		p.evaluated.assign(inner[:name], rest)
	}
	if operand != "" && !double {
		// It can become a command, or a part of one.
		p.bad = true
		p.nested(strings.TrimLeft(operand, ":-+=?#%/^,@"), func(in *splitter) { in.list(0) })
	}
	// How single quotes count here depends on the operator and the shell.
	p.bad = p.bad || double && strings.Contains(inner, "'")
	if inner != "" && strings.IndexByte(" \t\n|", inner[0]) >= 0 {
		// In newer shells, ${ command; } runs it.
		p.bad = true
		p.nested(strings.TrimSuffix(inner[1:], "}"), func(in *splitter) { in.list(0) })
	}
}

// arithmetic reads the rest of ((...)) after the first two, in which << is no
// here-document. It reads nothing and returns false if this is not that, but a
// subshell in a subshell.
func (p *splitter) arithmetic() bool {
	if !p.again(0) {
		return false
	}
	pos, commands, docs, bad := p.pos, len(p.commands), slices.Clone(p.docs), p.bad
	for open := 1; p.pos < len(p.src); {
		c := p.src[p.pos]
		p.pos++
		switch c {
		case '(':
			open++
		case ')':
			if open--; open > 0 {
				continue
			}
			if p.skip(")") {
				p.evaluated.expression(p.src[pos : p.pos-2])
				p.bad = p.bad || len(p.commands) > commands // its output is evaluated
				return true
			}
			p.pos = len(p.src)
		case '\\':
			p.pos = min(p.pos+1, len(p.src))
		case '"':
			p.quote(&strings.Builder{}, '"', true)
		case '\'':
			p.bad = true
			p.single(&strings.Builder{})
		case '$':
			p.dollar(&strings.Builder{}, false)
		case '`':
			p.backticks(&strings.Builder{})
		}
	}
	p.left.take(len(p.src) - pos) // it is read again
	p.pos, p.commands, p.docs, p.bad = pos, p.commands[:commands], docs, bad
	return false
}

// backticks reads a substitution in backticks, after the first one.
func (p *splitter) backticks(text *strings.Builder) {
	start := p.pos - 1
	var inner strings.Builder
	for p.pos < len(p.src) && p.src[p.pos] != '`' {
		if p.src[p.pos] == '\\' && p.pos+1 < len(p.src) && strings.IndexByte("`\\$", p.src[p.pos+1]) >= 0 {
			p.pos++
		}
		inner.WriteByte(p.src[p.pos])
		p.pos++
	}
	if p.pos == len(p.src) {
		p.bad = true
	} else {
		p.pos++
	}
	text.WriteString(p.src[start:p.pos])
	p.expanded = true
	p.nested(inner.String(), func(in *splitter) { in.list(0) })
}
