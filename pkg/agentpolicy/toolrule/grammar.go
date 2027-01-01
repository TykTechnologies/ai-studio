package toolrule

import (
	"regexp"
	"strings"
)

// This file is the grammar of the lines that count as understood, for sh, bash
// and zsh alike. It has only what means the same in all of them, and it reads the
// text as it was written. What is not in it is a gap. The splitter reads the
// line too, to find the commands that a rule can match, and both have to agree on
// where the commands are.
//
//	list      pipelines with ; & && || or the end of a line between them
//	pipeline  [!] command { | command }
//	command   simple, ( list ), { list; }, if, while, until, for NAME in, [[ ]],
//	          NAME() { list; } and function NAME { list; }
//	simple    assignments, words and redirections
//
// Words and redirections are described at word and redirection.
type grammar struct {
	src   string
	pos   int
	depth int
	// docs are the here-documents whose text starts on the next line.
	docs []heredoc
	// commands are where the simple commands start, with their number of words.
	commands map[int]int
	left     *work
}

var (
	// follows are the reserved words that a blank has to follow, and ends those
	// that end a command.
	follows = "if then elif else while until do for ! { [[ function"
	ends    = "fi done }"
	// otherWords are not understood where a command starts: most of them start
	// something in zsh only.
	otherWords = "case esac in coproc select foreach repeat always end nocorrect noglob - ]]"

	keyword = regexp.MustCompile(`^(?:[a-z]+|[!{}-]|\[\[|\]\])`)
	varName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*`)
	// functionName is one before its parentheses.
	functionName = regexp.MustCompile(`^([A-Za-z_][A-Za-z0-9_-]*)[ \t]*\([ \t]*\)`)
	// item is the start of an assignment to an item of an array, and so not a name.
	item = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\[`)
	// setting is the start of an assignment, and settingPosition one of $1.
	setting         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\[[0-9]+\])?\+?=`)
	settingPosition = regexp.MustCompile(`^[0-9]+\+?=`)
	// descriptors is what can follow >& and <&.
	descriptors = regexp.MustCompile(`^(?:[0-9]+|-)`)
	redirecting = regexp.MustCompile(`^(?:[0-9]*(?:<<<|<<-?|<>|>>|>\||>&|<&|<|>)|&>>?)`)
	// numbers is a pattern of zsh, and not a redirection.
	numbers = regexp.MustCompile(`^[0-9]*<[0-9]*-[0-9]*>`)
	// bracket is a class of characters in a pattern, and brace what a pair of
	// braces can have.
	bracket = regexp.MustCompile(`^\[[!^]?(?:\[:[a-z]+:\]|[A-Za-z0-9_.,:/@%+-])+\]`)
	brace   = regexp.MustCompile(`^\{[A-Za-z0-9_.,:/@%+*-]*\}`)
	// simpleText are the characters of a word that mean only themselves.
	simpleText = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,=~^#!*?-]+`)
	// calculation is what $(( )) can have.
	calculation = regexp.MustCompile(`^(?:[A-Za-z0-9_ \t+*/%<>=!&|?:,()-]|\$[A-Za-z_][A-Za-z0-9_]*|\$[0-9#?]|\$\{#?[A-Za-z_][A-Za-z0-9_]*\})*$`)
	// braced is the start of an expansion in braces.
	braced = regexp.MustCompile(`^(?:#?(?:[A-Za-z_][A-Za-z0-9_]*(?:\[(?:[@*]|[0-9]+)\])?|[0-9]+|[@*])|[#?$!-])`)
	// unary and binary are the operators of [[.
	unary  = "-a -b -c -d -e -f -g -h -k -n -o -p -r -s -t -u -v -w -x -z -G -L -N -O -S"
	binary = "= == != =~ < > -eq -ne -lt -le -gt -ge -nt -ot -ef"
)

// grammatical reports whether src fits the grammar, and returns its commands.
func grammatical(src string, depth int, left *work) (commands map[int]int, ok bool) {
	g := &grammar{src: src, depth: depth, commands: map[int]int{}, left: left}
	end, ok := g.list(false)
	return g.commands, ok && end == "" && len(g.docs) == 0
}

func (g *grammar) at() string { return g.src[g.pos:] }

func (g *grammar) skip(s string) bool {
	if strings.HasPrefix(g.at(), s) {
		g.pos += len(s)
		return true
	}
	return false
}

// blanks also skips a joined end of a line. It is one only next to a blank: in
// a word it is not understood.
func (g *grammar) blanks() (any bool) {
	for {
		switch {
		case g.skip(" "), g.skip("\t"):
		case (any || g.pos == 0 || g.src[g.pos-1] == '\n') && g.skip("\\\n"), g.skip("\\\n "), g.skip("\\\n\t"):
		default:
			return any
		}
		any = true
	}
}

// newlines skips blanks, comments and ends of lines.
func (g *grammar) newlines() bool {
	for {
		g.blanks()
		if g.comment(); !g.skip("\n") {
			return true
		}
		if !g.readDocs() {
			return false
		}
	}
}

func (g *grammar) comment() {
	if strings.HasPrefix(g.at(), "#") && (g.pos == 0 || strings.IndexByte(" \t\n", g.src[g.pos-1]) >= 0) {
		line, _, _ := strings.Cut(g.at(), "\n")
		g.pos += len(line)
	}
}

// ended reports whether a word ends here.
func (g *grammar) ended() bool {
	return g.pos == len(g.src) || strings.IndexByte(" \t\n;|&()<>", g.src[g.pos]) >= 0 || strings.HasPrefix(g.at(), "\\\n")
}

// starts reports whether the next word is w, without quotes.
func (g *grammar) starts(w string) bool {
	return strings.HasPrefix(g.at(), w) && (&grammar{src: g.src, pos: g.pos + len(w)}).ended()
}

// reserved returns the word that starts here if it is one of the shell's.
func (g *grammar) reserved() string {
	w := keyword.FindString(g.at())
	if w == "" || !g.starts(w) || !has(follows, w) && !has(ends, w) && !has(otherWords, w) {
		return ""
	}
	return w
}

// list reads commands up to a word or parenthesis that ends them, which it
// returns, or the end of the text.
func (g *grammar) list(one bool) (end string, ok bool) {
	defer func() { g.depth-- }()
	if g.depth++; g.depth > maxNesting {
		return "", false
	}
	more := false // the operator before needs a command
	for n := 0; ; n++ {
		if !g.newlines() {
			return "", false
		}
		if g.pos == len(g.src) || strings.HasPrefix(g.at(), ")") {
			end := g.src[g.pos:min(g.pos+1, len(g.src))]
			g.pos += len(end)
			return end, !more && (n > 0 || !one)
		}
		w := g.reserved()
		if has("then elif else do fi done }", w) && w != "" {
			g.pos += len(w)
			return w, !more && n > 0 && (has(ends, w) || g.spaced())
		}
		if w == "!" {
			g.pos++
			if g.blanks(); g.reserved() == "!" {
				return "", false
			}
		}
		if !g.command() {
			return "", false
		}
		g.blanks()
		g.comment()
		next := g.at()
		switch {
		case next == "" || next[0] == ')' || next[0] == '\n':
			more = false
		case g.skip("&&"), g.skip("||"), g.skip("|&"):
			more = true
			if strings.HasPrefix(g.at(), "!") || strings.HasPrefix(g.at(), "|") || strings.HasPrefix(g.at(), "&") {
				return "", false
			}
		case next[0] == '|':
			g.pos++
			more = true
		case next[0] == ';', next[0] == '&':
			g.pos++
			more = false
			if len(next) > 1 && strings.IndexByte(";&|!", next[1]) >= 0 {
				return "", false
			}
		default:
			return "", false
		}
	}
}

// spaced reports whether a blank or the end of a line comes next.
func (g *grammar) spaced() bool {
	return g.pos < len(g.src) && strings.IndexByte(" \t\n\\", g.src[g.pos]) >= 0
}

// until reads a list that the word ends.
func (g *grammar) until(word string) bool {
	end, ok := g.list(true)
	return ok && end == word
}

// command reads one command with its redirections.
func (g *grammar) command() bool {
	if !g.left.take(1) {
		return false
	}
	w := g.reserved()
	if has("if while until for { [[ function", w) && w != "" {
		if g.pos += len(w); !g.spaced() {
			return false
		}
	}
	switch w {
	case "":
	case "if":
		for {
			if !g.until("then") {
				return false
			}
			end, ok := g.list(true)
			if ok && end == "else" {
				end, ok = g.list(true)
				return ok && end == "fi" && g.redirections()
			}
			if !ok || end != "elif" {
				return ok && end == "fi" && g.redirections()
			}
		}
	case "while", "until":
		return g.until("do") && g.until("done") && g.redirections()
	case "for":
		return g.forIn() && g.until("done") && g.redirections()
	case "{":
		return g.until("}") && g.redirections()
	case "[[":
		return g.test()
	case "function":
		g.blanks()
		n := len(varName.FindString(g.at()))
		g.pos += n
		if g.skip("()"); n == 0 || !g.blanks() {
			return false
		}
		return g.skip("{") && g.spaced() && g.until("}") && g.redirections()
	default:
		return false
	}
	if g.skip("(") {
		return !strings.HasPrefix(g.at(), "(") && !strings.HasPrefix(g.at(), "#") && g.until(")") && g.redirections()
	}
	if f := functionName.FindString(g.at()); f != "" {
		g.pos += len(f)
		return g.newlines() && g.skip("{") && g.spaced() && g.until("}") && g.redirections()
	}
	return g.simple()
}

// forIn reads what is between for and its list.
func (g *grammar) forIn() bool {
	g.blanks()
	n := len(varName.FindString(g.at()))
	g.pos += n
	if n == 0 || !g.ended() {
		return false
	}
	if g.blanks() && g.skip("in") {
		if !g.ended() {
			return false
		}
		for g.blanks() && !g.ended() && g.src[g.pos] != '#' {
			if !g.word(false) {
				return false
			}
		}
	}
	g.blanks()
	g.comment()
	if !g.skip(";") && !strings.HasPrefix(g.at(), "\n") || !g.newlines() || g.reserved() != "do" {
		return false
	}
	g.pos += len("do")
	return g.spaced()
}

// redirections reads those after a compound command.
func (g *grammar) redirections() bool {
	for {
		g.blanks()
		if redirecting.FindString(g.at()) == "" || g.substitutes() {
			return true
		}
		if !g.redirection() {
			return false
		}
	}
}

// substitutes reports whether <( or >( comes next.
func (g *grammar) substitutes() bool {
	return strings.HasPrefix(g.at(), "<(") || strings.HasPrefix(g.at(), ">(")
}

// redirection reads an operator with its target. After >& and <& that is a
// descriptor or -, and nothing else can follow it directly.
func (g *grammar) redirection() bool {
	if numbers.MatchString(g.at()) {
		return false
	}
	operator := redirecting.FindString(g.at())
	g.pos += len(operator)
	switch operator = strings.TrimLeft(operator, "0123456789"); operator {
	case ">&", "<&":
		g.pos += len(descriptors.FindString(g.at()))
		return strings.IndexByte("&", g.src[g.pos-1]) < 0 && g.ended()
	case "<<", "<<-":
		g.blanks()
		d := heredoc{tabs: operator == "<<-"}
		if quote := g.at(); g.skip("'") || g.skip(`"`) {
			d.literal = true
			d.end = varName.FindString(g.at())
			g.pos += len(d.end)
			if !g.skip(quote[:1]) {
				return false
			}
		} else {
			d.end = varName.FindString(g.at())
			g.pos += len(d.end)
		}
		g.docs = append(g.docs, d)
		return d.end != "" && g.ended()
	}
	if strings.HasPrefix(g.at(), "!") || strings.HasPrefix(g.at(), "&") || strings.HasPrefix(g.at(), "|") {
		return false
	}
	g.blanks()
	return !g.ended() && g.word(false)
}

// readDocs reads the texts of the here-documents of the line before.
func (g *grammar) readDocs() bool {
	docs := g.docs
	g.docs = nil
	for _, d := range docs {
		start := g.pos
		for {
			if g.pos >= len(g.src) {
				return false // it has no end
			}
			text, _, _ := strings.Cut(g.at(), "\n")
			at := g.pos
			g.pos = min(g.pos+len(text)+1, len(g.src))
			if d.tabs {
				text = strings.TrimLeft(text, "\t")
			}
			if text != d.end {
				continue
			}
			if !d.literal {
				if in := (&grammar{src: g.src[start:at], depth: g.depth, commands: map[int]int{}, left: g.left}); !in.quoted(0) {
					return false
				}
			}
			break
		}
	}
	return true
}

// simple reads assignments, words and redirections.
func (g *grammar) simple() bool {
	start, words, named, any := g.pos, 0, false, false
	for {
		if g.blanks(); g.pos < len(g.src) && g.src[g.pos] == '#' && any {
			break
		}
		switch at := g.at(); {
		case redirecting.FindString(at) != "" && !g.substitutes():
			if !g.redirection() {
				return false
			}
		case g.ended() && !g.substitutes():
			if words > 0 {
				g.commands[start] = words
			}
			return any
		default:
			if words == 0 {
				start = g.pos
			}
			if set := setting.FindString(at); !named && set != "" {
				from := g.pos
				g.pos += len(set)
				// A second = or one after a : is the path of a program in zsh, and a
				// parenthesis starts an array.
				if !g.ended() && (g.src[g.pos] == '=' || !g.word(true)) || strings.HasPrefix(g.at(), "(") || strings.Contains(g.src[from:g.pos], ":=") {
					return false
				}
			} else {
				if !any && g.starts("time") {
					g.pos += len("time")
					words++
					any = true
					if g.blanks(); g.starts("-p") {
						g.pos += len("-p")
						words++
						g.blanks()
					}
					if strings.HasPrefix(g.at(), "-") {
						return false
					}
					continue
				}
				if w := g.reserved(); w == "{" || w == "}" || !named && !g.name(any) {
					return false
				}
				if !g.word(false) {
					return false
				}
				named = true
			}
			words++
			if !g.ended() || strings.HasPrefix(g.at(), "(") {
				return false
			}
		}
		any = true
	}
	if words > 0 {
		g.commands[start] = words
	}
	return true
}

// name reports whether the next word can be the name of a program. This holds for
// each word that is still where a command starts: the first one, and those after
// time, settings and redirections (later), where a reserved word can count too.
func (g *grammar) name(later bool) bool {
	at := g.at()
	return !settingPosition.MatchString(at) && !item.MatchString(at) && strings.IndexByte("{}~", at[0]) < 0 && (!later || g.reserved() == "" && !g.starts("time"))
}

// substitution reads the commands of $( ), <( ) or >( ) and its end. A
// here-document has to be all inside or all outside of it: shells disagree about
// where the text of another one starts.
func (g *grammar) substitution() bool {
	start, docs := g.pos, g.docs
	g.docs = nil
	ok := g.until(")") && len(g.docs) == 0 && (len(docs) == 0 || !strings.Contains(g.src[start:g.pos], "\n"))
	g.docs = docs
	return ok
}

// word reads one word, or the value of an assignment. It has text without a
// meaning, quotes, expansions, and patterns for the names of files.
func (g *grammar) word(value bool) bool {
	if g.substitutes() {
		g.pos += 2
		return g.substitution() && g.ended()
	}
	start := g.pos
	for !g.ended() {
		switch c := g.src[g.pos]; c {
		case '\'':
			n := strings.IndexByte(g.src[g.pos+1:], '\'')
			if n < 0 {
				return false
			}
			g.pos += n + 2
		case '"':
			g.pos++
			if !g.quoted('"') {
				return false
			}
		case '\\':
			if g.pos++; g.pos == len(g.src) || g.src[g.pos] < ' ' || g.src[g.pos] >= 0x7f {
				return false
			}
			g.pos++
		case '$':
			if !g.dollar(false) {
				return false
			}
		case '`':
			if !g.backquotes() {
				return false
			}
		case '[', '{':
			pattern := bracket
			if c == '{' {
				pattern = brace
			}
			n := len(pattern.FindString(g.at()))
			if n == 0 && c == '[' && g.pos == start {
				g.pos++
				return g.ended() // the test
			}
			if n == 0 {
				return false
			}
			g.pos += n
		case ']':
			g.pos++
			return g.pos == start+1 && g.ended()
		default:
			n := len(simpleText.FindString(g.at()))
			if n == 0 {
				return false
			}
			g.pos += n
		}
	}
	if len(g.docs) > 0 && strings.Contains(g.src[start:g.pos], "\n") {
		return false // a here-document can start in it
	}
	// In zsh, a = at the start makes it the path of the program after it, which has
	// no such name here.
	text := g.src[start:g.pos]
	if descriptor := g.pos < len(g.src) && (g.src[g.pos] == '<' || g.src[g.pos] == '>') && text[0] == '{'; descriptor {
		return false
	}
	return value || text[0] != '=' || text == "=" || text == "=~" || strings.HasPrefix(text, "==")
}

// quoted reads text in double quotes up to the end, or a here-document, for
// which end is 0.
func (g *grammar) quoted(end byte) bool {
	for g.pos < len(g.src) {
		switch c := g.src[g.pos]; {
		case c == end && end != 0:
			g.pos++
			return true
		case c == '\\':
			g.pos = min(g.pos+2, len(g.src))
		case c == '$':
			if !g.dollar(true) {
				return false
			}
		case c == '`':
			if !g.backquotes() {
				return false
			}
		case c < ' ' && c != '\n' && c != '\t' || c == 0x7f:
			return false
		default:
			g.pos++
		}
	}
	return end == 0
}

// dollar reads an expansion, or a $ that is only itself.
func (g *grammar) dollar(double bool) (ok bool) {
	g.pos++
	if double {
		// The end of a line can be joined in the middle of an expansion.
		defer func() { ok = ok && !strings.HasPrefix(g.at(), "\\\n") }()
	}
	switch at := g.at(); {
	case g.skip("(("):
		return g.calculated()
	case g.skip("("):
		return !strings.HasPrefix(g.at(), "#") && g.substitution()
	case g.skip("{"):
		return g.parameter(double)
	case at == "":
		return true
	case varName.MatchString(at):
		g.pos += len(varName.FindString(at))
	case strings.IndexByte("0123456789@*?$!#-", at[0]) >= 0:
		g.pos++
		for at[0] >= '0' && at[0] <= '9' && g.pos < len(g.src) && g.src[g.pos] >= '0' && g.src[g.pos] <= '9' {
			g.pos++ // to zsh, $10 is the tenth
		}
		if at[0] == '#' && !g.apart() {
			return false // in zsh, a length
		}
	default:
		return g.ended() || double && strings.IndexByte(`"\/|;&<>)],.:%`+"'", at[0]) >= 0
	}
	// In zsh, a subscript, or more of the name.
	return g.pos == len(g.src) || g.src[g.pos] != '[' && g.src[g.pos] < 0x80
}

// calculated reads the rest of $(( )).
func (g *grammar) calculated() bool {
	open := 0
	for i := g.pos; i < len(g.src); i++ {
		switch g.src[i] {
		case '(':
			open++
		case ')':
			if open--; open >= 0 {
				continue
			}
			in := g.src[g.pos:i]
			g.pos = i + 1
			return calculation.MatchString(in) && g.skip(")")
		}
	}
	return false
}

// apart reports whether what comes next cannot belong to a $# before it.
func (g *grammar) apart() bool {
	return g.pos == len(g.src) || strings.IndexByte(apart, g.src[g.pos]) >= 0
}

// parameter reads an expansion in braces, after the first one. The splitter
// decides which operators are understood.
func (g *grammar) parameter(double bool) bool {
	n := len(braced.FindString(g.at()))
	if g.pos += n; n == 0 {
		return false
	}
	if g.skip("}") {
		return true
	}
	if g.pos == len(g.src) || !double || strings.IndexByte(":-+=?#%/^,", g.src[g.pos]) < 0 {
		return false
	}
	for g.pos < len(g.src) {
		switch c := g.src[g.pos]; {
		case c == '}':
			g.pos++
			return true
		case c == '$':
			if !g.dollar(true) {
				return false
			}
		case c == '\\' || c == '"' || c == '\'' || c == '`' || c == '{' || c < ' ' || c >= 0x7f:
			return false
		default:
			g.pos++
		}
	}
	return false
}

// backquotes reads the older form of $( ).
func (g *grammar) backquotes() bool {
	g.pos++
	var in strings.Builder
	for ; g.pos < len(g.src) && g.src[g.pos] != '`'; g.pos++ {
		if g.src[g.pos] == '\\' {
			return false // it depends on the quotes around it
		}
		in.WriteByte(g.src[g.pos])
	}
	if !g.skip("`") || !g.left.take(in.Len()) {
		return false
	}
	_, ok := grammatical(in.String(), g.depth, g.left)
	return ok
}

// test reads the rest of [[ ]], which is all on one line and has only listed
// operators. Nothing but the end of the command can follow it.
func (g *grammar) test() bool {
	g.commands[g.pos-2] = 0
	open, operand, unaryBefore := 0, false, false
	for {
		if !g.blanks() || g.pos == len(g.src) {
			return false
		}
		at := g.at()
		word, _, _ := strings.Cut(at, " ")
		switch {
		case word == "(" && !operand && !unaryBefore:
			g.pos++
			open++
			continue
		case strings.HasPrefix(at, ")") && operand && open > 0:
			g.pos++
			open--
			continue
		case (word == "&&" || word == "||") && operand:
			g.pos += 2
			operand = false
			continue
		case word == "!" && !operand && !unaryBefore:
			g.pos++
			continue
		case strings.HasPrefix(at, "]]"):
			g.pos += 2
			return operand && open == 0 && (g.pos == len(g.src) || strings.IndexByte(" \t\n;&|)", g.src[g.pos]) >= 0) && g.afterTest()
		case has(binary, word) && operand:
			g.pos += len(word)
			if !g.blanks() || g.ended() || !g.word(false) {
				return false
			}
			continue
		case has(unary, word) && !operand && !unaryBefore:
			g.pos += len(word)
			unaryBefore = true
			continue
		}
		if operand || g.ended() || !g.word(false) {
			return false
		}
		operand, unaryBefore = true, false
	}
}

func (g *grammar) afterTest() bool {
	g.blanks()
	g.comment()
	return g.pos == len(g.src) || strings.IndexByte("\n;&|)", g.src[g.pos]) >= 0
}

// agrees reports whether the splitter found the same commands.
func agrees(commands map[int]int, src string, found []*command) bool {
	words := make(map[int]int, len(found))
	for _, c := range found {
		if w := c.unreserved(); c.src == src && len(w) > 0 {
			words[w[0].start] = len(w)
		}
	}
	for start, n := range commands {
		if got, ok := words[start]; !ok || n > 0 && got != n {
			return false
		}
	}
	return true
}
