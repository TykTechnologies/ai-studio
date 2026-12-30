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
	// bareSubscript is one of zsh, without braces.
	bareSubscript = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*\[([^\]]{0,64})`)
	// zshExpansion is one that reads the value as a pattern or as several words.
	zshExpansion = regexp.MustCompile(`^[~=^+]+[A-Za-z_{]`)
)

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

var (
	// cmdName and cmdPart are all that a line of cmd.exe may consist of to be
	// understood: names of programs, words, texts in double quotes, what
	// separates commands, and redirections. In a text, & would count as well if
	// cmd.exe removes the quotes around it.
	cmdName = regexp.MustCompile(`^[ \t]*[A-Za-z0-9_][A-Za-z0-9_.:\\-]*`)
	cmdPart = regexp.MustCompile("^(?:[ \t]+|(?:[A-Za-z0-9_.:/\\\\=,+~@*?-]|\"[^\"&|<>^%!()\\x00-\\x1f\\x7f]*\")+|[0-9]?>&[12]|[0-9]?>>?[ \t]*[A-Za-z0-9_.:\\\\-]+)")
	cmdNext = regexp.MustCompile(`^(?:&&?|\|\|?)`)
)

// cmdJoined is a name in cmd.exe with an argument that no blank comes before:
// some characters end any name, and more of them that of a builtin.
var cmdJoined = regexp.MustCompile(`(?i)((?:^|[&|()\n@])[\s@,;=]*)(?:([^\s&|<>()/;,="]+)(?:(/)|[;,=])|(assoc|call|cd|chdir|color|copy|date|del|dir|echo|erase|ftype|md|mkdir|mklink|move|path|popd|prompt|pushd|rd|ren|rename|rmdir|set|start|time|title|type|ver|vol)([.:\\+\[\]]))`)

// cmdApart is the text with a blank after such names.
func cmdApart(text string) string { return cmdJoined.ReplaceAllString(text, "$1$2$4 $3$5") }

// cmdPlain reports whether the text is one that cmd.exe reads as it looks.
func cmdPlain(text string) bool {
	if cmdWord.MatchString(text) || cmdJoined.MatchString(text) {
		return false
	}
	for {
		name := cmdName.FindString(text)
		if text = text[len(name):]; name == "" || text != "" && strings.IndexByte(" \t&|", text[0]) < 0 {
			return false
		}
		for n := -1; n != 0; text = text[n:] {
			n = len(cmdPart.FindString(text))
		}
		if text == "" {
			return true
		}
		next := cmdNext.FindString(text)
		if next == "" {
			return false
		}
		text = text[len(next):]
	}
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
