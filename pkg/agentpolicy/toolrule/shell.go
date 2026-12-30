package toolrule

import (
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
	// commands are the simple commands anywhere in it.
	commands []simple
	// understood: nothing of the line is missing in commands.
	understood bool
	// plain: every part is on the short list that an allow rule needs.
	plain   bool
	long    bool
	scripts int
	read    int
	// fragments are more texts that a deny or ask rule can match, when the line
	// is not understood.
	fragments []string
	// left is for all of it, and whole for the line as a whole, which counts
	// also if the rest is too much.
	left  *work
	whole work
}

// simple is one command, without what the shell does around it.
type simple struct {
	// raw is the command as written. forms are it and the ways to write it
	// without quotes and without the variables set for it.
	raw   string
	forms []string
	// open are what is known of a form up to where it is not: the shell or
	// another program puts something there that the line does not say.
	open []string
	// writes: its output goes to a file.
	writes bool
	// assigns: it starts with A=b, so its text does not start with its name.
	assigns bool
	left    *work
}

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
// and of the texts in it is read in all, since a text can be in another one.
// maxCommands is how many commands are looked at, each for every rule.
const (
	maxLength   = 100_000
	maxRead     = 10 * maxLength
	maxCommands = 10_000
)

func newLine(command, os string, left *work) subject {
	l := &line{raw: strings.TrimSpace(command), os: os, plain: true, left: left, whole: maxWork / 4}
	if len(command) > maxLength {
		// Only the whole text counts, and nothing allows it.
		l.long = true
		return l
	}
	if os == "windows" && strings.Contains(command, "\r\n") {
		l.plain = false
		command = strings.ReplaceAll(command, "\r\n", "\n")
	}
	l.understood = l.parse(command, 0)
	if os == "windows" && strings.ContainsAny(command, "\\\r") {
		// The shell may be PowerShell, where a backslash escapes nothing and
		// a carriage return can end a line. Both readings count.
		other := strings.ReplaceAll(command, `\`, `\\`)
		alone := strings.Contains(other, "\r")
		l.understood = l.parse(strings.ReplaceAll(other, "\r", "\n"), 0) && l.understood && !alone
	}
	if os == "windows" && (strings.ContainsAny(command, "'%^#") || delayed.MatchString(command) || splat.MatchString(command)) {
		l.understood = false // the first five mean something else in cmd.exe
	}
	if os == "windows" {
		if other := strings.ReplaceAll(command, `\`, `\\`); block.MatchString(other) || strings.Contains(other, "`\n") {
			l.parse(blocks.Replace(other), 0)
			l.understood = false
		}
		// In cmd.exe, a line also ends in double quotes.
		lines := strings.Split(command, "\n")
		l.understood = l.understood && !slices.ContainsFunc(lines[:len(lines)-1], func(s string) bool { return strings.Count(s, `"`)%2 != 0 })
	}
	if !l.understood {
		l.fragments = fragments(command)
	}
	return l
}

func (l *line) restricted(r *rule) (match, known bool) {
	if l.raw == "" {
		return false, false
	}
	if match, known = l.whole.match(r.text, l.raw); match || !known || !l.left.take(0) {
		return match, match
	}
	matches := func(s string) bool {
		match, _ := l.left.match(r.text, s)
		return match
	}
	match = slices.ContainsFunc(l.commands, func(c simple) bool {
		return slices.ContainsFunc(c.forms, matches)
	}) || slices.ContainsFunc(l.fragments, matches)
	return match, match || l.understood && !slices.ContainsFunc(l.commands, func(c simple) bool {
		return slices.ContainsFunc(c.open, func(s string) bool { return !l.left.take(1) || r.text.canStart(s) })
	}) && l.left.take(0)
}

func (l *line) parts() int {
	if l.long {
		return 0
	}
	if !l.understood || !l.plain {
		// Without an allowed part, only a rule for exactly this line counts.
		return min(1, len(l.raw))
	}
	return len(l.commands)
}

func (l *line) allowed(part int, r *rule) (match, known bool) {
	if len(r.text) == 1 && r.text[0] == l.raw {
		return true, true // exactly this line
	}
	if !l.understood || !l.plain {
		return false, true
	}
	c := l.commands[part]
	if c.writes || c.assigns {
		return false, true
	}
	match, _ = l.left.match(r.text, c.raw)
	return match, len(c.open) == 0 || len(r.text) == 1
}

// parse adds the commands of src and reports whether it understood all of it.
func (l *line) parse(src string, depth int) bool {
	l.scripts++
	l.read += len(src)
	if l.scripts > maxScripts || l.read > maxRead || !l.left.take(len(src)) {
		return false
	}
	l.plain = l.plain && plain(src, l.os)
	p := &splitter{src: src, os: l.os, depth: depth, tries: new(int), left: l.left}
	p.list(0)
	p.bad = p.bad || len(p.docs) > 0 || slices.ContainsFunc(defaults.FindAllStringSubmatch(src, -1), func(m []string) bool { return !shellVariable(m[1]) })
	for _, c := range p.commands {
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
		if len(l.commands) >= maxCommands {
			return false
		}
		if len(words) == 0 {
			// No command, and yet it can empty a file.
			p.bad = p.bad || c.writes
			continue
		}
		out := simple{raw: strings.TrimSpace(c.src[words[0].start:c.end]), writes: c.writes, assigns: assignment.MatchString(words[0].text), left: l.left}
		out.forms = []string{out.raw, join(words)}
		at := len(l.commands)
		l.commands = append(l.commands, out)
		if !l.run(&out, run{words: words, end: c.end}, c, p.depth) {
			p.bad = true
		}
		l.commands[at] = out
	}
	return !p.bad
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
// the name of a script on: what is in it is not looked at.
func scripts(name string, words []word, stdin []string) (texts []string, file []word, known bool) {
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
	case "cmd", "powershell", "pwsh":
		for i, w := range words {
			switch strings.ToLower(w.text) {
			case "/c", "/k", "-c", "-command":
				if rest := join(words[i+1:]); rest != "" && rest != "-" {
					return []string{rest}, nil, said
				}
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

// device reports whether a file can be what the line itself writes.
func device(file string) bool { return devices.MatchString(path.Clean(file)) }

// devices also has paths that lead there from another directory.
var devices = regexp.MustCompile(`(?i)^/(dev|proc)/|(^|/)(dev/(stdin|fd|tty|pts|shm|tcp|udp)|proc/(self|thread-self|[0-9]+))(/|$)`)

// splitter splits a line of a POSIX shell or bash into simple commands. It is
// not strict: it finds what it can, and says in bad that there may be more.
type splitter struct {
	src, os  string
	pos      int
	depth    int
	bad      bool
	commands []*command
	docs     []heredoc // whose text starts on the next line
	// closed is the first ] from closedFrom on, or the end.
	closedFrom, closed int
	// expanded: an expansion was read.
	expanded bool
	// tries counts the texts that are read more than once, for the whole line.
	tries *int
	left  *work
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
	p.bad, p.pos = true, len(p.src)
	return false
}

// again counts a text of this size that is read once more, and refuses at the
// limit.
func (p *splitter) again(size int) bool {
	if *p.tries++; *p.tries <= maxScripts && p.left.take(size) {
		return true
	}
	p.bad = true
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
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		default:
			w := p.word(!c.named)
			redirected := p.next("<") > 0 || p.next(">") > 0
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

func (p *splitter) blanks() {
	for p.skip(" ") || p.skip("\t") {
	}
}

// redirect reads a redirection of c with its target.
func (p *splitter) redirect(c *command) {
	start := p.pos
	switch {
	case p.skip("<("), p.skip(">("):
		p.list(')')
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
	descriptor := strings.HasSuffix(operator.String(), "&") && strings.Trim(target.text, "0123456789-") == ""
	if strings.Contains(operator.String(), ">") && !descriptor && (target.text != "/dev/null" || p.os == "windows") {
		c.writes = true
	}
}

// readDocs reads the texts of the here-documents of the line before.
func (p *splitter) readDocs() {
	docs := p.docs
	p.docs = nil
	for _, d := range docs {
		var body strings.Builder
		found := false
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
		if !d.literal {
			d.command.open = d.command.open || strings.ContainsAny(body.String(), "$`")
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
	in := &splitter{src: src, os: p.os, depth: p.depth, tries: p.tries, left: p.left}
	read(in)
	p.bad = p.bad || in.bad || len(in.docs) > 0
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
				p.quote(&text, ']', false)
				text.WriteByte(']')
				// Without a = it is a pattern for the names of files.
				p.expanded = p.expanded || p.next("=") == 0 && p.next("+=") == 0
			}
		default:
			text.WriteByte(c)
			braces = braces || c == '{'
			alternatives = alternatives || braces && (c == ',' || c == '.' && p.next(".") > 0)
			p.expanded = p.expanded || c == '*' || c == '?' || brackets && c == ']' || alternatives
		}
	}
	w.text, w.expands = text.String(), p.expanded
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
			p.list(')')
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
	p.pos = min(p.pos+end+1, len(p.src))
}

// dollar reads what follows a $, and reports whether that is a quote. In
// double quotes, $' starts none.
func (p *splitter) dollar(text *strings.Builder, double bool) (quoted bool) {
	start := p.pos - 1
	switch {
	case p.skip("$"): // the process, such as in $$[a]
	case !double && p.next("\"") > 0:
		return true // a translated text, which is quoted as others are
	case p.skip("("):
		if inner := p.pos; !p.skip("(") || !p.arithmetic() {
			p.pos = inner
			p.list(')')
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
	name += p.subscript(p.pos + name)
	pattern := p.pos+name < len(p.src) && strings.IndexByte("#%/^,@", p.src[p.pos+name]) >= 0
	// A default value in double quotes has single quotes that are text.
	p.quote(&strings.Builder{}, '}', double && !pattern)
	inner := p.src[start:p.pos]
	if operand := strings.TrimSuffix(inner[min(name, len(inner)):], "}"); operand != "" && !double {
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
