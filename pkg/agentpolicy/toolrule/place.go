package toolrule

import (
	"path"
	"regexp"
	"strings"
)

// A path can be written in several ways. A deny or ask rule for a path also matches the
// others that are the same without a look at the files. An allow rule does not count if
// its wildcard hides that a path leads up.

// short is a directory's name that Windows made up for a longer one.
var short = regexp.MustCompile(`~[0-9]`)

// mounted is how Git Bash writes a drive.
var mounted = regexp.MustCompile(`^/([A-Za-z])/`)

// cleaned returns the path of a program without what changes nothing in it, "" for a name.
// It is unsure if the path can also be another one, such as after a link.
func (l *line) cleaned(name string) (p string, unsure bool) {
	windows := l.os == "windows"
	p = name
	if windows || l.powershell {
		p = strings.ReplaceAll(p, `\`, "/")
	}
	if !strings.Contains(p, "/") || strings.HasSuffix(p, "/") {
		return "", false
	}
	root := ""
	switch {
	case windows && strings.HasPrefix(p, "//"):
		root, unsure = "//", true // another computer, or a device
	case windows && len(p) > 2 && p[1:3] == ":/":
		root = p[:3]
	case p[0] == '/':
		root, unsure = "/", windows && (l.powershell || name[0] == '\\') // of which drive?
	}
	parts := strings.Split(p[len(root):], "/")
	inner := root != ""
	for i, s := range parts {
		if s == ".." {
			unsure = unsure || inner
			continue
		}
		inner = true
		if cut := strings.TrimRight(s, ". "); windows && s != "." && i < len(parts)-1 {
			unsure = unsure || short.MatchString(s) || cut != s && cut+"." != s
			if cut+"." == s {
				parts[i] = cut
			}
		}
	}
	p = strings.Join(parts, "/")
	if root != "" {
		p = root + path.Clean("/" + p)[1:]
		if windows && !l.powershell {
			p = mounted.ReplaceAllString(p, "$1:/")
		}
	} else if p = path.Clean(p); p == "." {
		return "", false // a directory
	} else if parts[0] == "." || !strings.Contains(p, "/") {
		p = "./" + p // a name alone is looked for elsewhere
	}
	return p, unsure
}

// several is a text that can have more than one path, or options. One letter before :// is
// a drive.
var several = regexp.MustCompile(`\s(?:[-/\\]|\.\.?[/\\]|[A-Za-z]:[/\\])|[A-Za-z0-9]{2}://`)

// upAfterBlank is a text that is a relative path with a blank before its "..", or a command
// with such a path: cmd /c "node ../../a.js".
var upAfterBlank = regexp.MustCompile(`(?s)^[^/\\][^:].*\s.*\.\.(?:[/\\]|$)`)

// placed are the cleaned path of a program and, if it can be another one, its names. It is
// open if it isn't clear that the text is a path.
type placed struct {
	paths, last []string
	open        bool
}

// place returns nothing for a name or a path that is as it can be, and no names for a text
// that can be more than a path.
func (l *line) place(name string) (out placed) {
	p, unsure := l.cleaned(name)
	if p == "" || p == name && !unsure {
		return out
	}
	if l.anyCase {
		p = strings.ToLower(p)
	}
	out.paths, out.open = []string{p, l.shortened(p)}, upAfterBlank.MatchString(name)
	if unsure && !several.MatchString(name) {
		for _, n := range l.names(name) {
			out.last = append(out.last, n[strings.LastIndexByte(n, '/')+1:])
		}
	}
	return out
}

// respell adds the forms with these paths. If the arguments go on, the rest isn't known.
func (s *simple) respell(p placed, args string, goOn bool) {
	paths := &s.paths
	if p.open {
		paths = &s.maybe
	}
	add := func(names []string, to *[]string, of scope) {
		for _, n := range names {
			if text := strings.TrimSpace(n + " " + args); goOn {
				s.open = append(s.open, hole{text, notUnderstood, of})
			} else {
				s.addTo(to, text)
			}
		}
	}
	add(p.paths, paths, pathRules)
	add(p.last, &s.unsure, lastPart)
}

// lastParts are the patterns for the name of a program with its arguments, if the
// directory that it is in isn't known. A wildcard can also be more directories. The end of
// a path with blanks but without quotes isn't clear.
func lastParts(patterns []glob) (out []glob) {
	for _, g := range patterns {
		pattern := strings.Join(g, "*")
		blanks := strings.Contains(pattern, `\`) || len(pattern) > 1 && pattern[1] == ':'
		end, at := 0, 0
		for i, w := range strings.SplitAfter(pattern, " ") {
			if i > 0 && strings.ContainsAny(w[:min(1, len(w))], `-/\"'`) {
				break
			}
			at += len(w)
			if i == 0 || strings.ContainsAny(w, `/\`) || blanks && strings.Contains(w, "*") && strings.TrimSpace(w) != "*" {
				end = at
			}
		}
		for i := range end {
			if strings.ContainsAny(pattern[i:i+1], `*/\`) {
				out = append(out, newGlob(strings.TrimLeft(pattern[i:i+1], `/\`)+pattern[i+1:]))
			}
		}
	}
	return out
}

// option is the name before a value.
var option = regexp.MustCompile(`^(?:-{0,2}[A-Za-z0-9_.][A-Za-z0-9_.-]*=|-[A-Za-z])`)

// between are what the names in a word are between, by whether a backslash is.
var between = map[bool]*regexp.Regexp{false: regexp.MustCompile(`[/=:,]`), true: regexp.MustCompile(`[/=:,\\]`)}

// dotted is a name that Windows can read as two dots.
var dotted = regexp.MustCompile(`^\.\.( [. ]*)?$`)

// up returns the mark for a word with a path that leads up, "" for another one, and where
// in the word its path starts. Two dots at the start are marked one by one.
func up(word string, backslash bool) (mark string, at int) {
	if !strings.Contains(word, "..") {
		return "", 0
	}
	at = len(option.FindString(word))
	leading := true
	for _, s := range between[backslash].Split(word[at:], -1) {
		dots := s == ".." || backslash && dotted.MatchString(s)
		switch {
		case !dots:
			leading = false
		case !leading && strings.Contains(word, " "):
			return "\x01\x03", at
		case !leading:
			return "\x01", at
		default:
			mark += "\x02"
		}
	}
	return mark, at
}

// marked puts the mark of a word in its text, which can have quotes.
func marked(text, word, mark string, at int) string {
	if !strings.HasPrefix(text, word[:at]) {
		at = 0
	}
	return text[:at] + mark + text[at:]
}

// mark sets the text of a command with its marks.
func (l *line) mark(out *simple, c *command, words []word) {
	out.backslash = l.os == "windows" || l.powershell
	var b strings.Builder
	from := words[0].start
	for _, w := range words {
		mark, at := up(w.text, out.backslash)
		if mark == "" || w.start < from {
			continue
		}
		start := c.src[w.start:min(w.start+at, c.end)]
		b.WriteString(c.src[from:w.start] + marked(start, w.text, mark, at))
		from = w.start + len(start)
	}
	if b.Len() > 0 {
		out.marked = l.written(&command{src: b.String() + c.src[from:c.end]}, 0, b.Len()+c.end-from)
	}
}

// ruleWord is a word of a pattern, with its quotes.
var ruleWord = regexp.MustCompile(`(?:"[^"]*"|'[^']*'|[^ ])+`)

// markPattern returns a pattern with the marks of up. A word with a wildcard that leads up
// after its start gets none, so that it matches no command with one.
func markPattern(pattern string, backslash bool) glob {
	return newGlob(ruleWord.ReplaceAllStringFunc(pattern, func(text string) string {
		word := strings.NewReplacer(`"`, "", "'", "").Replace(text)
		// Two dots and a wildcard are also only the dots.
		mark, at := up(strings.Replace(word, "..*", "..", 1), backslash)
		if strings.HasPrefix(mark, "\x01") && strings.Contains(word, "*") {
			return text
		}
		return marked(text, word, mark, at)
	}))
}

var (
	innerText = regexp.MustCompile(`\*[^*]*(?:[^*=]|[^*A-Za-z0-9_.-][^*]*=)\*`) // not an option's name with its =
	innerDots = regexp.MustCompile(`\*[./\\]+\*`)
	innerAny  = regexp.MustCompile(`\*[^*]*[^*= "'][^*]*\*`)
)

// inner returns which commands with marks an allow rule doesn't match since it has text
// between two wildcards, the first of which would match a mark too. In a word, that is
// for each path that leads up after its start, or twice if the text is only dots. Over
// several words, it is only for one with a blank in it.
func inner(pattern string) (marks []string) {
	if innerAny.MatchString(pattern) {
		marks = append(marks, "\x01\x03")
	}
	for _, w := range ruleWord.FindAllString(pattern, -1) {
		w = strings.NewReplacer(`"`, "", "'", "").Replace(w)
		if innerText.MatchString(w) {
			marks = append(marks, "\x01")
		}
		if innerDots.MatchString(w) {
			marks = append(marks, "\x02\x02")
		}
	}
	return marks
}
