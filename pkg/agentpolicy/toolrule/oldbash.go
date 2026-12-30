package toolrule

import "strings"

// scan32 finds the end of a substitution as bash 3.2 does, which macOS has as
// sh and bash: in the text, before the commands are read.
type scan32 struct {
	src string
	pos int
	// comments: it skips them, and nested: also in a substitution in another.
	// Which it does depends on where the substitution is.
	comments, nested bool
	// braces: ${...} has other expansions in it. When it splits the line, it has
	// not; when it expands a word, it has.
	braces bool
	depth  int
}

// samePlace reports whether bash 3.2 reads the substitution in p.src[start:end],
// without its first parenthesis, as p did, or refuses the line. quoted: it is
// in double quotes. texts are its comments and here-documents.
func (p *splitter) samePlace(start int, quoted bool, texts [][2]int) bool {
	end := p.pos
	for _, t := range texts {
		// An end of a line that is joined, and a quote that is translated.
		if s := p.src[t[0]:t[1]]; strings.Contains(s, "\\\n") || strings.Contains(s, "$'") || strings.Contains(s, `$"`) {
			return false
		}
	}
	for _, t := range []scan32{
		{}, {comments: true}, {comments: true, nested: true},
		{braces: true}, {comments: true, braces: true}, {comments: true, nested: true, braces: true},
	} {
		t.src, t.pos = p.src, start
		ok := t.until('(', ')')
		if !p.left.take(max(t.pos, end) - start) { // it can read more than the substitution
			p.limit = true
			return true
		}
		switch {
		case t.depth > maxNesting:
			return false
		case !ok, t.pos == end: // without an end, nothing runs
		case t.pos < end && quoted && !strings.ContainsAny(p.src[t.pos:end], "\"$`\\"):
			// The rest is text, up to the same quote.
		default:
			return false
		}
	}
	return true
}

// until reads up to and including the end, and reports whether there is one.
func (t *scan32) until(start, end byte) bool {
	if t.depth++; t.depth > maxNesting {
		return false
	}
	comments := t.comments && start == '('
	if !t.nested {
		t.comments = false
	}
	before, dollar := byte('\n'), false
	for open := 1; t.pos < len(t.src); {
		c := t.src[t.pos]
		t.pos++
		if c == '\\' && start != '\'' {
			if t.pos < len(t.src) {
				if t.src[t.pos] != '\n' {
					before = t.src[t.pos]
				}
				t.pos++
			}
			dollar = false
			continue
		}
		if c == '#' && comments && strings.IndexByte(" \t\n", before) >= 0 {
			n := strings.IndexByte(t.src[t.pos:], '\n')
			if n < 0 {
				return false
			}
			t.pos += n + 1
			before, dollar = '\n', false
			continue
		}
		before = c
		switch {
		case c == end:
			if open--; open == 0 {
				t.depth--
				return true
			}
		case start == '\'' || start == '`':
		case dollar && (start == '"' || start == '{' && t.braces) && (c == '(' || c == '{' || c == '['):
			if !t.until(c, map[byte]byte{'(': ')', '{': '}', '[': ']'}[c]) {
				return false
			}
		case c == '`' || start != '"' && (c == '\'' || c == '"'):
			if !t.until(c, c) {
				return false
			}
		case c == start && start != '{':
			open++
		}
		dollar = c == '$'
	}
	return false
}
