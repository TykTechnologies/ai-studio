package toolrule

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// powershell splits a line of PowerShell into its commands. It is not strict: it
// finds what it can, and what is in parentheses or braces is read as commands
// anywhere. That this is all is only said of a line that is understood.
type powershell struct {
	src      string
	null     bool // there is /dev/null
	pos      int
	depth    int
	bad      bool
	limit    bool
	commands []*command
	// invalid: PowerShell refuses the whole line, so that nothing of it runs.
	invalid bool
}

func splitPowerShell(src string, null bool, depth int, left *work) *splitter {
	p := &powershell{src: src, null: null, depth: depth}
	p.list(0)
	if p.invalid {
		return &splitter{src: src, depth: p.depth, left: left}
	}
	return &splitter{src: src, depth: p.depth, bad: p.bad || !understood(src), limit: p.limit, commands: p.commands, left: left}
}

const (
	singleQuotes = "'\u2018\u2019\u201a\u201b"
	doubleQuotes = "\"\u201c\u201d\u201e"
	// powershellWords can come before a command.
	powershellWords = "return throw exit if elseif else while do until for foreach switch try catch finally begin process end trap default"
	// powershellUnknown start what is not followed.
	powershellUnknown = "class enum using data configuration workflow dynamicparam parallel sequence inlinescript param function filter"
)

var (
	// assigned is a variable that gets a value. What comes next is an
	// expression or a command.
	assigned = regexp.MustCompile(`^\$(env:)?([A-Za-z_][A-Za-z0-9_]*)[ \t]*[-+*/%]?=`)
	// special are variables that PowerShell itself reads.
	special = regexp.MustCompile(`(?i)^(PS.*|.*Preference|OutputEncoding|ExecutionContext|input|args|this|_)$`)
	// value is a variable, with or without its properties, or a number.
	value      = regexp.MustCompile(`^(\$[A-Za-z0-9_:?^$]+|[0-9.]+)([.\[][A-Za-z0-9_\]]+)*(\+\+|--)?$`)
	redirected = regexp.MustCompile(`^[0-9*]?>>?`)
	merged     = regexp.MustCompile(`^[0-9*]>&[12]`)
	program    = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_./-]*$`)
	name       = regexp.MustCompile(`^([A-Za-z0-9_:?^$]+|\{[^{}` + "`" + `]*\})`)
)

// blank is the length of the blank at the position, 0 for none. A backtick at
// the end of a line is one.
func (p *powershell) blank() int {
	rest := p.src[p.pos:]
	for _, s := range []string{"`\r\n", "`\n", "`\r"} {
		if strings.HasPrefix(rest, s) {
			return len(s)
		}
	}
	if r, n := utf8.DecodeRuneInString(rest); r != '\n' && r != '\r' && (unicode.IsSpace(r) || unicode.Is(unicode.Z, r)) {
		return n
	}
	return 0
}

// quote is the kind of quote at the position, 0 for none, and its length.
func (p *powershell) quote() (kind byte, size int) {
	r, n := utf8.DecodeRuneInString(p.src[p.pos:])
	switch {
	case n == 0:
	case strings.ContainsRune(singleQuotes, r):
		return '\'', n
	case strings.ContainsRune(doubleQuotes, r):
		return '"', n
	}
	return 0, 0
}

// list reads commands up to and including the byte end, 0 for all.
func (p *powershell) list(end byte) {
	defer func() { p.depth-- }()
	if p.depth++; p.depth > maxNesting {
		p.limit, p.pos = true, len(p.src)
		return
	}
	c := &command{src: p.src}
	called := false // by & or .
	finish := func() {
		p.finish(c, called)
		c, called = &command{src: p.src}, false
	}
	for p.pos < len(p.src) {
		rest := p.src[p.pos:]
		if n := p.blank(); n > 0 {
			p.pos += n
			continue
		}
		if rest[0] == '`' {
			// Between words, a backtick before a blank is one too.
			p.pos++
			if p.blank() > 0 {
				continue
			}
			p.pos--
		}
		if len(c.words) == 0 && !called {
			if m := assigned.FindStringSubmatch(rest); m != nil {
				if m[1] != "" {
					p.bad = p.bad || !harmlessVariable(m[2])
				} else {
					p.bad = p.bad || special.MatchString(m[2])
				}
				p.pos += len(m[0])
				p.bad = p.bad || strings.HasPrefix(p.src[p.pos:], "=")
				continue
			}
		}
		switch at := rest[0]; {
		case at == end && end != 0:
			p.pos++
			finish()
			return
		case at == '\n' || at == '\r' || at == ';' || at == '|':
			p.pos++
			finish()
		case at == '&':
			// It calls what follows, or ends a command that goes on by itself.
			calls := len(c.words) == 0 && !strings.HasPrefix(rest, "&&")
			finish()
			called = calls
			p.pos++
			if strings.HasPrefix(rest, "&&") {
				p.pos++
			}
		case at == '#':
			n := strings.IndexAny(rest, "\r\n")
			if n < 0 {
				n = len(rest)
			}
			p.pos += n
		case strings.HasPrefix(rest, "<#"):
			n := strings.Index(rest, "#>")
			if n < 0 {
				p.bad, n = true, len(rest)-2
			}
			p.pos += n + 2
		case strings.HasPrefix(rest, "@(") || strings.HasPrefix(rest, "@{") || at == '(' || at == '{':
			start, touches := p.pos, c.end == p.pos && len(c.words) > 0
			p.pos++
			if at == '@' {
				at = rest[1]
				p.pos++
			}
			if touches && c.words[len(c.words)-1].expands {
				p.bad = true // a method
			}
			if at == '{' {
				p.list('}')
			} else {
				p.list(')')
			}
			c.add(word{text: p.src[start:p.pos], start: start, expands: true, splits: true})
			c.end = p.pos
			if at == '{' {
				finish() // another command can follow
			}
		case at == ')' || at == '}':
			p.pos++
			p.bad = true
			finish()
		case merged.MatchString(rest):
			p.pos += len(merged.FindString(rest))
			c.end = p.pos
		case redirected.MatchString(rest):
			joined := p.pos > 0 && p.src[p.pos-1] == '&' // &> of a POSIX shell; see psQuiet
			p.pos += len(redirected.FindString(rest))
			for n := p.blank(); n > 0; n = p.blank() {
				p.pos += n
			}
			if w := p.word(); w.text != "/dev/null" || !p.null {
				writes := !strings.EqualFold(w.text, "$null")
				c.writes = c.writes || writes
				// Without a command before it, it can empty a file.
				p.bad = p.bad || writes && len(c.words) == 0 && (w.text != "/dev/null" || !joined)
			}
			if len(c.words) > 0 {
				c.end = p.pos
			}
		case at == '<':
			// It is reserved after a command, if this is not in a text after all.
			// At the start, it is a name. Next to an expansion, it can be text.
			if len(c.words) > 0 && c.end < p.pos && program.MatchString(c.words[0].text) && !has(powershellWords+" "+powershellUnknown, strings.ToLower(c.words[0].text)) && !c.words[0].quoted {
				p.invalid = p.invalid || !p.bad && !p.limit && understood(p.src[:p.pos])
			}
			p.bad = true
			p.pos++
		case strings.HasPrefix(rest, "--%"):
			p.bad = true
			p.pos++
		default:
			w := p.word()
			if w.text == "." && !w.quoted && len(c.words) == 0 {
				called = true
			}
			c.words = append(c.words, w)
			c.end = p.pos
		}
	}
	finish()
	p.bad = p.bad || end != 0
}

// finish adds c, unless it is an expression, which runs nothing itself.
func (p *powershell) finish(c *command, called bool) {
	for len(c.words) > 0 && !called {
		first := c.words[0]
		lower := strings.ToLower(first.text)
		switch {
		case first.quoted || first.expands || value.MatchString(first.text) || first.text == "!":
			if len(c.words) > 1 && !c.words[1].quoted && strings.EqualFold(c.words[1].text, "in") {
				c.words = c.words[2:] // of foreach; a command can follow
				continue
			}
			// Operators and values can follow. Methods are found by their
			// parenthesis, and types by their bracket.
			for _, w := range c.words[1:] {
				p.bad = p.bad || !w.quoted && !w.expands && !value.MatchString(w.text) && !strings.HasPrefix(w.text, "-") && !has(", ! + * / %", w.text)
			}
			p.bad = p.bad || c.writes
			if !p.bad {
				return
			}
		case strings.HasPrefix(first.text, "["):
			p.bad = true
		case has(powershellUnknown, lower):
			p.bad = true
		case has(powershellWords, lower):
			c.words = c.words[1:]
			continue
		}
		break
	}
	if len(c.words) > 0 { // a redirection alone runs nothing
		p.commands = append(p.commands, c)
	}
}

// word reads one word. A quote at its start ends it with the other quote.
func (p *powershell) word() word {
	w := word{start: p.pos}
	var text strings.Builder
	for p.pos < len(p.src) {
		if p.blank() > 0 {
			if p.src[p.pos] == '`' && p.pos > w.start {
				// Inside a word, the line does not always go on after it.
				p.bad = true
				p.pos++
			}
			break
		}
		if kind, n := p.quote(); kind != 0 {
			alone := p.pos == w.start
			w.quoted = true
			p.pos += n
			if kind == '\'' {
				p.single(&text)
			} else {
				p.double(&text, &w)
			}
			if alone {
				break
			}
			continue
		}
		c := p.src[p.pos]
		// Inside a word, < and > are text, but not after each expansion.
		if strings.IndexByte("\n\r;|&(){}", c) >= 0 || (c == '<' || c == '>') && (w.expands || p.pos == w.start) {
			break
		}
		p.pos++
		switch c {
		case '`':
			w.quoted = true
			// In an option, it escapes nothing.
			p.bad = p.bad || p.src[w.start] == '-'
			p.escaped(&text)
		case '$':
			if p.dollar(&text) {
				w.expands, w.splits = true, true
			}
		case '@':
			if p.pos-1 == w.start {
				w.expands, w.splits = true, true
				if kind, _ := p.quote(); kind != 0 {
					p.bad = true // a text on several lines
				}
			}
			text.WriteByte(c)
		default:
			text.WriteByte(c)
		}
	}
	w.text = text.String()
	return w
}

// escaped reads what follows a backtick.
func (p *powershell) escaped(text *strings.Builder) {
	if p.pos == len(p.src) {
		p.bad = true
		return
	}
	// Some letters are other characters, depending on the version.
	p.bad = p.bad || strings.IndexByte("0abefnrtuv", p.src[p.pos]) >= 0
	text.WriteByte(p.src[p.pos])
	p.pos++
}

// dollar reads what follows a $, and reports whether that is an expansion.
func (p *powershell) dollar(text *strings.Builder) bool {
	start := p.pos - 1
	if strings.HasPrefix(p.src[p.pos:], "(") {
		p.pos++
		p.list(')')
	} else {
		p.pos += len(name.FindString(p.src[p.pos:]))
	}
	text.WriteString(p.src[start:p.pos])
	return p.pos > start+1
}

func (p *powershell) single(text *strings.Builder) {
	for p.pos < len(p.src) {
		kind, n := p.quote()
		if kind == '\'' {
			p.pos += n
			if kind, n = p.quote(); kind != '\'' {
				return
			}
		}
		n = max(n, 1)
		text.WriteString(p.src[p.pos : p.pos+n])
		p.pos += n
	}
	p.bad = true
}

func (p *powershell) double(text *strings.Builder, w *word) {
	for p.pos < len(p.src) {
		kind, n := p.quote()
		if kind == '"' {
			p.pos += n
			if kind, n = p.quote(); kind != '"' {
				return
			}
			text.WriteString(p.src[p.pos : p.pos+n])
			p.pos += n
			continue
		}
		c := p.src[p.pos]
		p.pos++
		switch c {
		case '`':
			p.escaped(text)
		case '$':
			w.expands = p.dollar(text) || w.expands
		default:
			text.WriteByte(c)
		}
	}
	p.bad = true
}
