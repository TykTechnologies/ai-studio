package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// evaluated is what a line has for arithmetic. A shell evaluates the value of a
// variable there, and a text in it can run commands. So only numbers in the line
// itself count, and variables that it gives one; see given.
type evaluated struct {
	// arithmetic, bracket and substitution are what a line needs so that a
	// builtin runs a text in it: one that evaluates a subscript, and a text with
	// a subscript and a substitution.
	arithmetic, bracket, substitution bool
	// unknown: something else is evaluated.
	unknown bool
	// used: a variable is evaluated. unnamed: something sets variables that the
	// line does not name.
	used, unnamed bool
	// numbers are the variables of the text that is read now that have one.
	numbers map[string]bool
	// brackets: the text searched last has [[ in it.
	searched string
	brackets bool
}

const (
	// integers are the variables that evaluate what they are set to.
	integers = "RANDOM SRANDOM SECONDS OPTIND LINENO HISTCMD HISTSIZE SAVEHIST BASHPID PPID UID EUID GID EGID ERRNO ARGC COLUMNS LINES FUNCNEST KEYTIMEOUT LISTMAX MAILCHECK SHLVL TTYIDLE TMOUT REPORTTIME REPORTMEMORY LOGCHECK DIRSTACKSIZE BAUD TRY_BLOCK_ERROR TRY_BLOCK_INTERRUPT ZSH_SUBSHELL EPOCHSECONDS status"
	// textual are others that a shell sets itself, or does not let a line set.
	textual = "_ REPLY reply MAPFILE OPTARG OPTERR BASH_REMATCH MATCH MBEGIN MEND match mbegin mend PWD OLDPWD DIRSTACK dirstack PIPESTATUS pipestatus COPROC GROUPS FUNCNAME EPOCHREALTIME argv psvar signals USERNAME zsh_eval_context"
	// declaring are the builtins that get assignments as arguments.
	declaring = "export declare typeset local readonly integer float private"
)

var (
	// sum is a part of an expression, and operand one that is a value.
	sum     = regexp.MustCompile(`^(?:[ \t\n]+|[-+*/%<>=!&|^~?:,()]+)`)
	operand = regexp.MustCompile(`^(?:[0-9][0-9A-Za-z_]*(?:[.#][0-9A-Za-z_]+)?|\$?([A-Za-z_][A-Za-z0-9_]*)|\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([0-9])|\$\{#[A-Za-z_][A-Za-z0-9_]*(?:\[[@*]\])?\}|\$[?#$!]|\$\{[?#$!]\})`)
	// digits is a part of a word that is a number.
	digits = regexp.MustCompile(`^(?:[0-9]+(?:\.[0-9]+)?|\$([A-Za-z_][A-Za-z0-9_]*)|\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$\{#[A-Za-z_][A-Za-z0-9_]*(?:\[[@*]\])?\}|\$[?#$!]|\$\{[?#$!]\}|\$\(\((?:[^()]|\([^()]*\))*\)\))`)
	// sets is the start of an assignment without a subscript.
	sets = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)\+?=`)
	// indexed is a variable with a subscript.
	indexed = regexp.MustCompile(`(?s)^-?[A-Za-z0-9_]*\[(.*)\]`)
	// conversion is one of printf.
	conversion = regexp.MustCompile(`%(?:%|[-+ #0']*(?:\*|[0-9]*)(?:\.(?:\*|[0-9]*))?([A-Za-z(]?))`)

	// plainWord is a word that no shell changes, and that cannot fail.
	plainWord = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*=)?(?:[A-Za-z0-9_./:@%+,-]|"[^"$` + "`" + `\\!\n]*"|'[^'\n]*')*`)
	// numeral is an assignment of a number.
	numeral = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_]*)=(?:-?[0-9]+|"-?[0-9]+"|'-?[0-9]+')$`)
	// reads is arithmetic that sets nothing.
	reads = regexp.MustCompile(`\$\(\((?:[A-Za-z0-9_$ +*/%<>-]|\$\{[A-Za-z0-9_]+\})*\)\)`)
	// named is a name as a word, with what tells how it is used.
	named = regexp.MustCompile(`(?:\$\{?#?|-)?[A-Za-z0-9_]+\[?`)
	// escaped is a quoted text that can write a name in another way.
	escaped = regexp.MustCompile(`\$'[^']*\\`)
	// unjoined is the end of a line after backslashes.
	unjoined = regexp.MustCompile(`\\+\n`)
	// unquoted is a text without what can split a name. In dollars, a $ before a quote is one.
	unquoted = strings.NewReplacer("$'", "", `$"`, "", "\\\n", "", `\`, "", `"`, "", "'", "")
	dollars  = strings.NewReplacer(`\`, "", `"`, "", "'", "")
)

// given returns the variables that a text sets to a number at its start, if it
// names them nowhere else but to read them. Before that, it can only have what
// plainCommand knows, with words that every shell takes as they are, and each
// command has to end with ; or the line.
func given(src string) map[string]bool {
	var out map[string]bool
	var rest strings.Builder
	start := 0 // of what is not in rest yet
	for pos := 0; pos < len(src); {
		var words []string
		var from []int
		if src[pos] == '#' {
			for pos < len(src) && src[pos] != '\n' {
				pos++
			}
		}
		for pos < len(src) {
			if src[pos] == ' ' || src[pos] == '\t' {
				pos++
				continue
			}
			w := plainWord.FindString(src[pos:])
			if w == "" {
				break
			}
			words, from = append(words, w), append(from, pos)
			if pos += len(w); pos < len(src) && strings.IndexByte(" \t;\n", src[pos]) < 0 {
				words = nil
				break
			}
		}
		if pos < len(src) && src[pos] != '\n' && (src[pos] != ';' || len(words) == 0) || len(words) > 0 && !plainCommand(words) {
			break
		}
		if !slices.ContainsFunc(words, func(w string) bool { return !numeral.MatchString(w) }) {
			for i, w := range words {
				if out == nil {
					out = map[string]bool{}
				}
				out[numeral.FindStringSubmatch(w)[1]] = true
				rest.WriteString(src[start:from[i]])
				start = from[i] + len(w)
			}
		}
		pos++
	}
	if out == nil {
		return nil
	}
	rest.WriteString(src[start:])
	if escaped.MatchString(src) {
		return nil
	}
	forget(out, rest.String())
	return out
}

// forget removes the numbers that a text names, other than to read them.
func forget(numbers map[string]bool, text string) {
	text = reads.ReplaceAllString(text, "0")
	// Both ways to read what can be between two names: the end of a line is not joined in a
	// comment, and a $ before a quote can be the end of a text.
	text = unquoted.Replace(text) + "\n" + dollars.Replace(unjoined.ReplaceAllString(text, "\n"))
	for _, name := range named.FindAllString(text, -1) {
		name, item := strings.CutSuffix(name, "[")
		switch name[0] {
		case '$':
			if item { // an expansion can set a part of it
				delete(numbers, strings.TrimLeft(name, "${#"))
			}
		case '-': // an option can end in a name
			if len(name) > 64 {
				clear(numbers)
			}
			for i := 1; i < min(len(name), 65); i++ {
				delete(numbers, name[i:])
			}
		default:
			delete(numbers, name)
		}
	}
}

// agree compares the numbers with the words of the commands, which another reader found.
// If a word names one, it is none, and what was read with it isn't known.
func (e *evaluated) agree(commands []*command) {
	before := len(e.numbers)
	for _, c := range commands {
		for _, w := range c.words {
			if len(e.numbers) > 0 && !numeral.MatchString(w.text) {
				forget(e.numbers, w.text)
			}
		}
	}
	e.unknown = e.unknown || e.used && len(e.numbers) < before
}

// plainCommand reports whether the words are assignments that no shell refuses,
// cd, echo, or set with the usual options. After others, or in a part of a
// larger command, what follows may not run.
func plainCommand(words []string) bool {
	switch words[0] {
	case "cd", "echo":
		return true
	case "set":
		return !slices.ContainsFunc(words[1:], func(w string) bool { return w != "pipefail" && (w[0] != '-' || strings.Trim(w[1:], "euxo") != "") })
	}
	return !slices.ContainsFunc(words, func(w string) bool {
		m := sets.FindStringSubmatch(w)
		return m == nil || !shellVariable(m[1]) || has(integers, m[1]) || has(textual, m[1]) || has(zshTables, m[1])
	})
}

// setsInteger reports whether a text names one of integers, also as the end of
// an option.
func setsInteger(s string) bool {
	return slices.ContainsFunc(named.FindAllString(s, -1), func(name string) bool {
		name = strings.TrimSuffix(name, "[")
		if name[0] != '-' {
			return has(integers, name)
		}
		for i := 1; i < min(len(name), 64); i++ {
			if has(integers, name[i:]) {
				return true
			}
		}
		return len(name) > 64
	})
}

func (e *evaluated) gap() bool {
	return e.unknown || e.arithmetic && e.bracket && e.substitution || e.unnamed && e.used
}

// text looks at a text that the shell passes on as it is.
func (e *evaluated) text(s string) {
	e.substitution = e.substitution || substitutes.MatchString(s)
	e.bracket = e.bracket || subscripted.MatchString(s)
}

// use notes that the value of a variable is evaluated.
func (e *evaluated) use(name string) {
	e.used = true
	e.unknown = e.unknown || !e.numbers[name]
}

// expression looks at what is evaluated: numbers, variables and operators.
func (e *evaluated) expression(s string) {
	after := false // an operand
	for s != "" && !e.unknown {
		if n := len(sum.FindString(s)); n > 0 {
			e.unknown = after && s[0] == '(' // a function
			after = false
			s = s[n:]
			continue
		}
		m := operand.FindStringSubmatch(s)
		if m == nil || after {
			e.unknown = true
			return
		}
		if name := m[1] + m[2] + m[3]; name != "" {
			e.use(name)
		}
		after = true
		s = s[len(m[0]):]
	}
}

// subscript looks at one, or at the numbers of a part of a value.
func (e *evaluated) subscript(s string) {
	if !constant.MatchString(s) {
		e.expression(s)
	}
}

// number looks at a word that is evaluated.
func (e *evaluated) number(s string) {
	s = strings.TrimLeft(s, "-+")
	for s != "" && !e.unknown {
		m := digits.FindStringSubmatch(s)
		if m == nil {
			e.unknown = true
			return
		}
		if name := m[1] + m[2]; name != "" {
			e.use(name)
		}
		s = s[len(m[0]):]
	}
}

// assign looks at what a variable is set to.
func (e *evaluated) assign(name, value string) {
	if name, _, _ = strings.Cut(name, "["); has(integers, name) {
		e.number(value)
	}
}

// command looks at what a command evaluates, and whether it can set variables
// that the line does not name.
func (e *evaluated) command(src string, words []word) {
	name, args := words[0].text, words[1:]
	e.unknown = e.unknown || !understoodBuiltin(name, args)
	switch {
	case has(declaring, name):
		e.declare(name, args)
		return
	case name == "let":
		for _, w := range args {
			e.expression(w.text)
		}
		return
	case has(leaving, name):
		for _, w := range args {
			e.number(w.text)
		}
		return
	case name == "for" || name == "select":
		if slices.ContainsFunc(args, func(w word) bool { return has(integers, w.text) }) {
			e.unknown = e.unknown || len(args) == 1 // the arguments of the shell
			for _, w := range args {
				if !has(integers, w.text) && w.text != "in" {
					e.number(w.text)
				}
			}
		}
		return
	case name == "source" || name == ".":
		e.unnamed = true
	case name == "printf":
		e.printf(args)
	case has(calculating, name):
		e.arithmetic = true
		for _, w := range args {
			if name == "set" && w.text == "--" {
				break
			}
			e.unknown = e.unknown || name != "unset" && setsInteger(w.text)
			if m := indexed.FindStringSubmatch(w.text); m != nil {
				e.subscript(m[1])
			} else if w.expands || w.braces {
				e.number(w.text)
			}
		}
	}
	e.test(src, words)
}

// declare looks at the arguments of a builtin that sets variables.
func (e *evaluated) declare(builtin string, args []word) {
	e.unknown = e.unknown || builtin == "integer" || builtin == "float"
	for _, w := range args {
		if m := sets.FindStringSubmatch(w.text); m != nil && !w.splits {
			e.assign(m[1], w.text[len(m[0]):])
		} else if m := indexed.FindStringSubmatch(w.text); m != nil {
			e.arithmetic = true
			e.subscript(m[1])
		} else if len(w.text) > 1 && (w.text[0] == '-' || w.text[0] == '+') && !w.expands {
			e.unknown = e.unknown || strings.ContainsAny(w.text, "iEFn") // what it is set to is evaluated, or can be
		} else if !identifier.MatchString(w.text) {
			e.unknown = true // it can be any variable
		}
	}
}

// test looks at the operators that compare numbers.
func (e *evaluated) test(src string, words []word) {
	test := has("test [ [[", words[0].text) || words[len(words)-1].text == "]]"
	if !test {
		if src != e.searched { // once for all its commands
			e.searched, e.brackets = src, strings.Contains(src, "[[")
		}
		if !e.brackets {
			return
		}
	}
	value := func(i int) {
		if i < len(words) {
			e.number(words[i].text)
		}
	}
	for i, w := range words {
		switch {
		case has(comparing, w.text) && i > 0:
			value(i - 1)
			value(i + 1)
		case w.text == "-t" && test && i+1 < len(words) && !has("] ]]", words[i+1].text):
			value(i + 1)
		case w.text == "-v" && test && i+1 < len(words) && !identifier.MatchString(words[i+1].text):
			if m := indexed.FindStringSubmatch(words[i+1].text); m != nil && !words[i+1].quoted {
				e.subscript(m[1])
			} else {
				e.unknown = true
			}
		}
	}
}

// printf looks at the arguments that are not for a text.
func (e *evaluated) printf(args []word) {
	if len(args) > 0 && args[0].text == "--" {
		args = args[1:]
	}
	if len(args) > 1 && args[0].text == "-v" {
		e.unknown = e.unknown || args[1].expands || strings.Contains(args[1].text, "[") || setsInteger(args[1].text)
		args = args[2:]
	}
	if len(args) == 0 {
		return
	}
	format := args[0]
	// It can be an option.
	e.unknown = e.unknown || format.expands || strings.HasPrefix(format.text, "-") && setsInteger(format.text)
	var kinds []string
	for _, m := range conversion.FindAllStringSubmatch(format.text, -1) {
		if m[0] != "%%" {
			if strings.Contains(m[0], "*") {
				m[1] = "*"
			}
			kinds = append(kinds, m[1])
		}
	}
	exact := !format.expands && !strings.HasPrefix(format.text, "-")
	if exact && textFormat.MatchString(format.text) {
		return // all of them are texts
	}
	exact = exact && !slices.Contains(kinds, "*")
	for i, w := range args[1:] {
		if exact && (len(kinds) == 0 || has("s b q c", kinds[i%len(kinds)])) && !w.splits {
			continue
		}
		e.number(w.text)
	}
}
