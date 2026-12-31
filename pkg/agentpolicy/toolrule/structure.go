package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// This file has the checks that a line is built only of what the readers of the
// shells know. What is not on a list here is a gap; the readers still look for
// commands in it, so that a deny rule can match.

var (
	// substitutes is the start of a substitution, also at the end of a text that
	// another one can follow, and written as printf reads it.
	substitutes = regexp.MustCompile("`|\\$([({]|$)|\\\\(x(24|60)|0?(44|140)|[uU]0*(24|60))")
	subscripted = regexp.MustCompile(`\[|\\(x5[bB]|0?133|[uU]0*5[bB])`)
	// constant is a subscript that is only itself.
	constant = regexp.MustCompile(`^\s*(-?[0-9]*|[@*])\s*$`)
	// modifier is the start of one of zsh, and otherModifier one that is not on
	// the list of those that evaluate nothing: a letter, after flags. :e is on the
	// list, it is the end of a file's name: only the flag of that name, (e), evaluates.
	modifier      = regexp.MustCompile(`^:(?:\\\n)*[A-Za-z&]`)
	otherModifier = regexp.MustCompile(`:(?:\\\n|[fgw])*[B-OR-Z]`)
)

const (
	// parameters are those of one character that is no letter or digit.
	parameters = "@*?$!#-"
	// apart are the characters that make a $ before them a text in every shell.
	apart = " \t\r\n\"'`\\/|;&<>()]},.:%"
)

// bare checks an expansion without braces, of which the text after the $ starts
// at i. What is understood is a parameter, or in zsh the length of one, with
// subscripts that evaluate nothing unknown, and with modifiers of zsh from a
// list. Anything else is a gap, unless the $ is a text.
func (p *splitter) bare(i int) {
	i, c := p.char(i)
	if c == '#' {
		if n, next := p.char(i + 1); inName(next) || next != 0 && strings.IndexByte(parameters, next) >= 0 {
			i, c = n, next
		} else if next != 0 && next != '[' && strings.IndexByte(apart, next) < 0 {
			p.bad = true
		}
	}
	switch {
	case c == 0:
		return
	case strings.IndexByte(parameters, c) >= 0:
		i, c = p.char(i + 1)
	case inName(c) && c < 0x80:
		for inName(c) {
			i, c = p.char(i + 1)
		}
	default:
		p.bad = p.bad || strings.IndexByte(apart, c) < 0
		return
	}
	for c == '[' {
		n := p.subscript(i)
		if n == 0 {
			p.bad = true
			return
		}
		p.limit = p.limit || !p.left.take(n/16)
		p.evaluated.subscript(p.src[i+1 : i+n-1])
		i, c = p.char(i + n)
	}
	if c == ':' && !p.modified && modifier.MatchString(p.src[i:]) {
		// More of them can follow, and a text in one can be anything. So none may
		// be in the whole text, which is looked at once. This is not p.bad, which
		// is set back where a text is read again.
		p.modified = true
		p.evaluated.unknown = p.evaluated.unknown || otherModifier.MatchString(p.src)
	}
}

// char is the character at i, or after the ends of lines that a backslash joins,
// and where it is. It is 0 at the end.
func (p *splitter) char(i int) (at int, c byte) {
	for i < len(p.src) && strings.HasPrefix(p.src[i:], "\\\n") {
		i += 2
	}
	if i >= len(p.src) {
		return i, 0
	}
	return i, p.src[i]
}

// inName reports whether the character can be in the name of a variable. In zsh,
// letters of any language can.
func inName(c byte) bool {
	return c == '_' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= 0x80
}

const (
	// calculating are the builtins that evaluate an argument, in one shell or
	// another, or a subscript in the name of a variable. See also declaring.
	calculating = "read getopts unset mapfile readarray wait print set ulimit umask"
	// loading are the builtins of zsh that load more of them or run what an
	// argument says, or that few lines need.
	loading = "zmodload autoload getln private zpty zstyle zformat zparseopts zregexparse zcompile sched strftime vared zle bindkey compctl zargs functions"
	// leaving are the ones that evaluate a number.
	leaving = "exit return break continue shift logout bye"
	// comparing are the operators of a test that compare numbers.
	comparing = "-eq -ne -lt -le -gt -ge"
)

// textFormat is a format of printf that only has texts.
var textFormat = regexp.MustCompile(`^([^%]|%%|%-?[0-9]*(\.[0-9]+)?[sbq])*$`)

// tables reports whether a builtin can define a command by one of its arguments,
// or loads what can.
func tables(name string, args []word) bool {
	switch {
	case has(loading, name):
		return true
	case name == "print" && slices.ContainsFunc(args, func(w word) bool {
		return w.anyOption() && !w.quoted || strings.HasPrefix(w.text, "-") && strings.Trim(w.text, "-rnlND") != ""
	}),
		name == "hash" && slices.ContainsFunc(args, func(w word) bool { return w.expands || strings.Contains(w.text, "=") }):
		return true
	}
	return slices.ContainsFunc(args, func(w word) bool {
		table, _, part := strings.Cut(strings.TrimPrefix(w.text, "-v"), "[")
		return part && has(zshTables, table)
	})
}

// opens reports whether the parenthesis at the position can only start a
// subshell or define one function. After a word, zsh can run what is in it.
func (p *splitter) opens(c *command) bool {
	words := c.words[c.reserved():]
	if rest := strings.TrimLeft(p.src[p.pos+1:], " \t"); strings.HasPrefix(rest, ")") {
		return len(words) < 2 || len(words) == 2 && words[0].text == "function"
	}
	before := p.src[:p.pos]
	for strings.HasSuffix(before, "\\\n") {
		before = before[:len(before)-2]
	}
	return len(words) == 0 && (before == "" || strings.IndexByte(" \t\n;|&()", before[len(before)-1]) >= 0)
}

// odd reports whether the command has a brace or the word function where only
// some shells see a block. All agree on a { that is a word where a command can
// start, on a } there with nothing after it but another such word, and on
// "function name {".
func (c *command) odd() bool {
	n := c.reserved()
	if n < len(c.words) && c.words[n].text != "{" && c.src[c.words[n].start] == '{' {
		return true
	}
	for i, w := range c.words {
		switch {
		case w.quoted && !w.block:
		case w.text == "{" && i >= n:
			if i != n+2 || c.words[n].text != "function" {
				return i != n+1 || n == 0 || c.words[n-1].text != "coproc"
			}
		case w.text == "}" && (i >= n || i+1 < len(c.words) && !c.words[i+1].reserved()):
			return true
		case w.text != "{" && w.text != "}" && w.block:
			return true
		}
	}
	if words := c.words[n:]; len(words) > 0 && !words[0].quoted && words[0].text == "function" {
		return len(words) < 2 || words[1].expands || len(words) > 2 && words[2].text != "{"
	}
	return false
}

// cmdWord is a word of cmd.exe that a command can follow, or that changes what
// a name means.
var cmdWord = regexp.MustCompile(`(?i)(^|[&|()\n@]|\belse\b|\bdo\b)[\s@,;=]*((if|for|start|doskey|assoc|ftype|path|prompt|ren|rename|goto|subst)\b)`)

// cmdJoined is a name in cmd.exe with an argument that no blank comes before:
// some characters end any name, and more of them that of a builtin. The name can be
// that of a command which cmd.exe gets without quotes. cmdSplits also looks after
// call, at names in quotes, and at builtins first.
var (
	cmdJoined = regexp.MustCompile(`(?i)(` + cmdStart + `(?:` + cmdNested + `)*)(?:([^\s&|<>()/;,="]+)(?:(/)|[;,=])|` + cmdBuiltin + `)`)
	cmdSplits = regexp.MustCompile(`(?i)(` + cmdStart + `(?:` + cmdNested + `|call[\s,;=]+)*)(?:` + cmdBuiltin + `|([^\s&|<>()/;,="]+|"[^"\n]*")(?:(/)|[;,=]))`)
)

// cmdNested is cmd.exe with the options before a text.
var cmdNested = `(?:[^\s&|<>()"]*[\\/])?cmd` + ending + `?(?:\s+/\S+)*\s+//?[ckr]\s[\s@,;=]*`

const (
	cmdStart   = `(?:^|[&|()\n@])[\s@,;=]*`
	cmdBuiltin = `(assoc|call|cd|chdir|color|copy|date|del|dir|echo|erase|ftype|md|mkdir|mklink|move|path|popd|prompt|pushd|rd|ren|rename|rmdir|set|start|time|title|type|ver|vol)([.:\\+\[\]])`
)

// cmdApart is the text with a blank after such names.
func cmdApart(text string) string { return cmdJoined.ReplaceAllString(text, "$1$2$4 $3$5") }

// cmdSplit is the text with a blank after the names that cmdSplits finds, also
// after one that follows another. ok: there are no more of them.
func cmdSplit(text string) (split string, ok bool) {
	for range 8 {
		next := cmdSplits.ReplaceAllString(text, "$1$2$4 $3$5")
		if next == text {
			return text, true
		}
		text = next
	}
	return text, false
}

// cmdJoins are the text as cmd.exe reads it where a semicolon ends no command: it
// is a part of an argument, or separates two. Backslashes are escaped in it.
func cmdJoins(text string) []string {
	var part, blank strings.Builder
	quoted, found := false, false
	for i := range len(text) {
		b := text[i]
		quoted = quoted != (b == '"') && b != '\n'
		if b == ';' && !quoted {
			found = true
			part.WriteString(`\;`)
			blank.WriteByte(' ')
			continue
		}
		part.WriteByte(b)
		blank.WriteByte(b)
	}
	if !found {
		return nil
	}
	return []string{part.String(), blank.String()}
}

// cmdBefore is what cmd.exe skips before the name of a program, and cmdRedirect a
// redirection with what ends its file. The name can be after both.
var (
	cmdBefore   = regexp.MustCompile(`(^|[&|()\n])[\s@,;=]+`)
	cmdRedirect = regexp.MustCompile(`((?:>>?|<)(?:&[0-9]|[ \t\v\f,;=]*(?:[^\s&|<>()"^,;=]+|"[^"\n]*")))[ \t\v\f,;=@]+`)
)

// cmdStarts is the text with only a blank there, to find the programs that it starts.
func cmdStarts(text string) string {
	return cmdBefore.ReplaceAllString(cmdRedirect.ReplaceAllString(apartAnd(text), "$1 "), "$1 ")
}

// cmdPlain reports whether a text that cmd.exe gets as an argument is one that it
// reads as it looks.
func cmdPlain(text string) bool {
	return !cmdWord.MatchString(text) && !cmdJoined.MatchString(text) && cmdLine(text, true)
}

// What a line of cmd.exe may consist of to be understood: commands with a plain
// name, arguments with a blank between them, and redirections. All else is on no
// list, also what is only unusual.
var (
	cmdBlanks = regexp.MustCompile(`^[ \t]+`)
	// cmdName is a name without quotes, a path, or a path in quotes.
	cmdName = regexp.MustCompile(`^(?:[A-Za-z0-9_.\\][A-Za-z0-9_.\\:+~-]*|\$[A-Za-z_][A-Za-z0-9_.:]*|"[A-Za-z0-9_ .\\/:+~()-]+")`)
	// cmdQuotes is a text in quotes, and cmdPassed one in a text that is in quotes
	// itself: an & in it would count if cmd.exe removes the outer ones.
	cmdQuotes = regexp.MustCompile(`^"[^"%\x00-\x08\x0a-\x1f\x7f]*"`)
	cmdPassed = regexp.MustCompile(`^"[^"&|<>^%!()\x00-\x1f\x7f]*"`)
	cmdFile   = regexp.MustCompile(`^(?:[0-9]?>&[12]|(?:[0-9]?>>?|<)[ \t]*(?:[A-Za-z0-9_.:/\\$-]+|"[A-Za-z0-9_ .:/\\$-]+"))`)
	cmdHidden = regexp.MustCompile(`^\.+[^.\\]`)
	// cmdAlone is a redirection without a command, which is what &> is there.
	cmdAlone = regexp.MustCompile(`^>[ \t]*(?:/dev/null|(?i:nul))[ \t]*(?:$|&&?|\|\|)`)
	cmdNext  = regexp.MustCompile(`^(?:&&?|\|\|?|\r?\n)`)
	// cmdItself is cmd.exe.
	cmdItself = regexp.MustCompile(`^(?:.*[\\/])?cmd` + ending + `?$`)
	// cmdParts are builtins that take a list of files, in which other characters
	// than a blank separate them too.
	cmdParts = "copy del erase md mkdir mklink move rd ren rename rmdir type"
)

// cmdLine reports whether all of a line is on the list. passed: it is an argument.
func cmdLine(text string, passed bool) bool {
	ends := func() bool { return text == "" || strings.IndexByte(" \t\r\n&|<>", text[0]) >= 0 }
	quotes := cmdQuotes
	if passed {
		quotes = cmdPassed
	}
	for {
		text = text[len(cmdBlanks.FindString(text)):]
		if s := cmdAlone.FindString(text); s != "" {
			text = text[len(s):] // it runs nothing
			if text == "" {
				return true
			}
			continue
		}
		name := cmdName.FindString(text)
		if text = text[len(name):]; !cmdNamed(name) || !ends() || text != "" && (text[0] == '<' || text[0] == '>') {
			return false
		}
		if passed && cmdHidden.MatchString(name) {
			return false // where a backslash escapes, it can have been .\name
		}
		name = strings.ToLower(strings.Trim(name, `"`))
		variable := name[0] == '$' // PowerShell; it is no program
		for {
			blank := cmdBlanks.FindString(text)
			text = text[len(blank):]
			if text == "" {
				return true
			}
			if cmdNext.MatchString(text) {
				break
			}
			if file := cmdFile.FindString(text); file != "" {
				if text = text[len(file):]; !ends() {
					return false
				}
				continue
			}
			n, parted := cmdArgument(text, quotes, variable)
			if n == 0 || blank == "" {
				return false
			}
			if parted && has(cmdParts, name) {
				return false
			}
			switch shell := cmdItself.MatchString(name); {
			case shell && text[0] == '/': // an option
			case shell && text[0] == '"': // a text that is read by itself, or a name
				if strings.IndexByte(text[1:], '"') != n-2 {
					return false
				}
				name, _, _ = strings.Cut(strings.ToLower(text[1:n-1])+" ", " ")
			case shell || name == "call":
				if !cmdNamed(text[:n]) {
					return false
				}
				name = strings.ToLower(strings.Trim(text[:n], `"`))
			}
			if text = text[n:]; !ends() {
				return false
			}
		}
		next := cmdNext.FindString(text)
		text = text[len(next):]
		if strings.HasSuffix(next, "\n") {
			if text = strings.TrimLeft(text, " \t\r\n"); text == "" {
				return true
			}
		}
	}
}

// cmdNamed reports whether a name is on the list, and the program that it looks
// like.
func cmdNamed(name string) bool {
	return name != "" && cmdName.FindString(name) == name && !unusual(strings.Trim(name, `"`))
}

// cmdDots are the builtins that are often written with dots after them.
var cmdDots = regexp.MustCompile(`(?i)^(?:cd|chdir|echo)\.+$`)

// unusual reports whether Windows can run another program than the one that a name
// looks like: one in the current directory of a drive, or one with a short name, or
// with an ending that Windows leaves out.
func unusual(name string) bool {
	if name == "." || name == ".." || name == ":" || strings.HasPrefix(name, "$") || cmdDots.MatchString(name) {
		return false
	}
	if at := strings.LastIndexByte(name, ':'); at >= 0 {
		if at != 1 || len(name) > 2 && name[2] != '\\' && name[2] != '/' {
			return true
		}
		if len(name) == 2 {
			return false // the drive
		}
	}
	last := name[strings.LastIndexAny(name, `\/`)+1:]
	return last == "" || strings.Contains(last, "~") || strings.Trim(last, ". ") != strings.TrimLeft(last, ".")
}

// cmdArgument is the length of the argument that text starts with, 0 for one that is
// not on the list. parted: a character in it can separate two. variable: an
// argument of an assignment of PowerShell.
func cmdArgument(text string, quotes *regexp.Regexp, variable bool) (n int, parted bool) {
	for n < len(text) {
		switch b := text[n]; {
		case b == '"':
			if n > 0 && strings.IndexByte("=:,", text[n-1]) < 0 {
				return 0, false
			}
			q := len(quotes.FindString(text[n:]))
			if n += q; q == 0 || n < len(text) && strings.IndexByte(" \t\r\n&|<>;,", text[n]) < 0 {
				return 0, false
			}
		case b == ',' || b == ';' || b == '=':
			if n == 0 && !variable {
				return 0, false
			}
			n++
			parted = parted || n < len(text) && strings.IndexByte(" \t\r\n&|<>", text[n]) < 0
		case 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || strings.IndexByte(`_./\:+~@*?$[]{}()-`, b) >= 0:
			n++
		case b == '!' && quotes == cmdQuotes: // two of them are looked for elsewhere
			n++
		default:
			return n, parted
		}
	}
	return n, parted
}

const (
	psBlank = "(?:[ \t]`\r?\n|[ \t])"
	psText  = `'[^'` + noQuote + `]*'`
	psName  = `\$(?:env:)?[A-Za-z_][A-Za-z0-9_]*`
	psQuote = `"(?:[^"$` + "`" + noQuote + `]|` + psName + `)*"`
)

// What a line of PowerShell may consist of to be understood. Blocks, methods,
// types, operators, tables, lists and keywords are on no list.
var (
	psBlanks = regexp.MustCompile("^" + psBlank + "+")
	// psSets is the one form of an assignment. A command or a value follows.
	psSets = regexp.MustCompile(`^` + psName + psBlank + `*=(?:[^=]|$)`)
	psCall = regexp.MustCompile(`^(?:[A-Za-z_~]|\.{0,2}[/\\])[A-Za-z0-9_./:\\~+-]*`)
	// psValue is a value on its own, which runs nothing.
	psValue = regexp.MustCompile(`^(?:` + psName + `(?:\.[A-Za-z][A-Za-z0-9_]*)*|[0-9]+|(?:` + psText + `)+|(?:` + psQuote + `)+)`)
	psWord  = regexp.MustCompile(`^(?:` + psName + `(?:\.[A-Za-z][A-Za-z0-9_]*)*|(?:[A-Za-z0-9_./:=+,~^%*?\\-]|` + psText + `|` + psQuote + `)(?:@\{[0-9]+\}|[A-Za-z0-9_./:=+,~^%*?!\\@-]|` + psText + `|` + psQuote + `)*|\{\})`)
	// psRedirect has its target with it.
	psRedirect = regexp.MustCompile(`^(?:2>&1|[12*]?>>?[ \t]*(?:\$null|[A-Za-z0-9_./:\\-]+))`)
	// psQuiet ends a command that goes on by itself, and then has no command.
	psQuiet   = regexp.MustCompile(`^&>[ \t]*/dev/null[ \t]*(?:$|[;|&\r\n])`)
	psComment = regexp.MustCompile(`^#[^\r\n]*`)
	psNext    = regexp.MustCompile(`^(?:;|&&|\|\|?|\r?\n)`)
	psKeyword = regexp.MustCompile(`(?i)^(?:` + strings.ReplaceAll(powershellWords+" "+powershellUnknown, " ", "|") + `)$`)
)

// understood reports whether a line of PowerShell is commands with simple words,
// pipes between them, and variables that get such a command or a value.
func understood(src string) bool {
	take := func(r *regexp.Regexp) string {
		s := r.FindString(src)
		src = src[len(s):]
		return s
	}
	ends := func() bool { return src == "" || strings.IndexByte(" \t\r\n;|&", src[0]) >= 0 }
	for {
		take(psBlanks)
		if s := psSets.FindString(src); s != "" {
			src = src[strings.IndexByte(s, '=')+1:]
			take(psBlanks)
			if src == "" {
				return false
			}
		}
		if call := take(psCall); call != "" {
			if !ends() || psKeyword.MatchString(call) {
				return false
			}
			for src != "" {
				blank := take(psBlanks) != ""
				if s := psQuiet.FindString(src); s != "" {
					src = strings.TrimLeft(src[len("&>"):], " \t")[len("/dev/null"):]
					take(psBlanks)
				}
				if src == "" || psNext.MatchString(src) {
					break
				}
				if !blank || strings.HasPrefix(src, "--%") {
					return false
				}
				if take(psComment) == "" && take(psRedirect) == "" && take(psWord) == "" || !ends() {
					return false
				}
			}
		} else {
			if take(psValue) == "" {
				take(psRedirect)
			}
			if !ends() {
				if take(psComment) == "" {
					return false
				}
			}
			take(psBlanks)
			take(psComment)
		}
		if src == "" {
			return true
		}
		if take(psNext) == "" {
			return false
		}
	}
}
