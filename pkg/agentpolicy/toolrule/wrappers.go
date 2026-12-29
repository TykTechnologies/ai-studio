package toolrule

import (
	"slices"
	"strings"
)

// wrapper is a program or builtin that runs the command in its arguments.
type wrapper struct {
	// flags are its short options without a value, and values those with one.
	flags, values string
	// longFlags and longValues are the same for long options. One with a = has
	// its value in it.
	longFlags, longValues []string
	// args is how many arguments come before the command.
	args int
	// variables: words with a = can come before the command.
	variables bool
	// shell: without a command, it can start a shell.
	shell bool
}

// wrappers are the ones that are followed. A deny or ask rule also applies to
// what they run; an allow rule has to match the line as written.
var wrappers = map[string]wrapper{
	"sudo": {
		flags: "ABbEeHiKklNnPSsVv", values: "CDghpRrTtUu", variables: true, shell: true,
		longFlags:  []string{"askpass", "background", "bell", "edit", "login", "non-interactive", "no-update", "preserve-env", "preserve-groups", "reset-timestamp", "set-home", "shell", "stdin"},
		longValues: []string{"chdir", "chroot", "close-from", "command-timeout", "group", "host", "other-user", "prompt", "role", "type", "user"},
	},
	"doas": {flags: "Lns", values: "aCu", variables: true, shell: true},
	"env": {
		flags: "0iv", values: "aCu", variables: true,
		longFlags:  []string{"block-signal", "debug", "default-signal", "ignore-environment", "ignore-signal", "list-signal-handling", "null"},
		longValues: []string{"argv0", "chdir", "unset"},
	},
	"nohup":  {},
	"setsid": {flags: "cfw", longFlags: []string{"ctty", "fork", "wait"}},
	"timeout": {
		flags: "fpv", values: "ks", args: 1,
		longFlags: []string{"foreground", "preserve-status", "verbose"}, longValues: []string{"kill-after", "signal"},
	},
	"nice": {flags: "0123456789", values: "n", longValues: []string{"adjustment"}},
	"ionice": {
		flags: "t", values: "cnPpu",
		longFlags: []string{"ignore"}, longValues: []string{"class", "classdata", "pgid", "pid", "uid"},
	},
	"stdbuf": {values: "eio", longValues: []string{"error", "input", "output"}},
	"time": {
		flags: "ahlpqv", values: "fo",
		longFlags: []string{"append", "portability", "quiet", "verbose"}, longValues: []string{"format", "output"},
	},
	"command": {flags: "p"},
	"builtin": {},
	"busybox": {},
	// Words of zsh.
	"-":         {},
	"noglob":    {},
	"nocorrect": {},
	"exec":      {flags: "cl", values: "a"},
	"xargs": {
		flags: "0eiloprtx", values: "adEIJLnPRSs",
		longFlags:  []string{"eof", "exit", "interactive", "max-lines", "no-run-if-empty", "null", "open-tty", "replace", "show-limits", "verbose"},
		longValues: []string{"arg-file", "delimiter", "max-args", "max-chars", "max-procs", "process-slot-var"},
	},
}

// maxTails is how much text of a command is tried from every word on.
const maxTails = 1 << 16

// run is a command that a line runs.
type run struct {
	words []word
	end   int // of its text
	// more: other arguments follow that the line does not say.
	more bool
}

// run adds to out the ways to write what the command runs, and to l the
// commands of the shells that it starts. It reports whether it understood that.
func (l *line) run(out *simple, r run, c *command, depth int) bool {
	for len(r.words) > 0 && assignment.MatchString(r.words[0].text) {
		r.words = r.words[1:]
	}
	if len(r.words) == 0 {
		return true
	}
	if depth++; depth > maxNesting {
		return false
	}
	words, known := r.words, true
	name := l.program(words[0].text)
	out.add(join(words))
	out.add(strings.TrimSpace(c.src[words[0].start:r.end]))
	first := []string{words[0].text}
	if name != words[0].text {
		first = append(first, name)
		out.add(strings.TrimSpace(name + " " + join(words[1:])))
		if len(words) > 1 {
			out.add(name + " " + strings.TrimSpace(c.src[words[1].start:r.end]))
		}
	}
	if strings.HasPrefix(words[0].text, "=") {
		words[0].expands = true // in zsh, the path of a program
	}
	hole := slices.IndexFunc(words, func(w word) bool { return w.expands })
	if hole < 0 && r.more {
		hole = len(words)
	}
	if hole == 0 {
		// What runs is not known, and it may be the rest.
		return l.run(out, run{words: words[1:], end: r.end, more: r.more}, c, depth) && false
	}
	if hole > 0 {
		for _, f := range first {
			out.open = append(out.open, strings.TrimSpace(f+" "+join(words[1:hole])))
		}
	}

	texts, file, exact := scripts(name, words, c.stdin)
	known = known && exact
	if len(texts) > 0 && (hole > 0 || c.open) {
		out.open = append(out.open, "") // more commands can be in it
	}
	for _, text := range texts {
		known = l.parse(text, depth) && known
	}

	inner, ok := unwrap(name, r)
	ok = ok && harmless(name, words)
	if !ok {
		out.open = append(out.open, "")
	}
	if len(file) > 0 {
		n := slices.IndexFunc(file, func(w word) bool { return w.expands })
		if n < 0 && r.more {
			n = len(file)
		}
		if n > 0 {
			args := " " + join(file[1:n])
			out.open = append(out.open, strings.TrimSpace(file[0].text+args), strings.TrimSpace(l.program(file[0].text)+args))
		}
		out.add(join(file))
		out.add(strings.TrimSpace(l.program(file[0].text) + " " + join(file[1:])))
	}
	if !ok || !exact {
		// Where the command starts is not known: it can be at any word.
		for i, size := 1, 0; i < len(words) && size < maxTails; i++ {
			tail := join(words[i:])
			size += len(tail)
			out.add(tail)
			out.add(strings.TrimSpace(l.program(words[i].text) + " " + join(words[i+1:])))
		}
	}
	for _, i := range inner {
		known = l.run(out, i, c, depth) && known
	}
	return known
}

func (s *simple) add(form string) {
	if !slices.Contains(s.forms, form) {
		s.forms = append(s.forms, form)
	}
}

// program is the name of a program without its directory, in the case that
// rules have where the system ignores it.
func (l *line) program(name string) string {
	if l.os == "windows" {
		name = strings.ReplaceAll(name, `\`, "/")
	}
	base := name[strings.LastIndexByte(name, '/')+1:]
	if l.os == "windows" || l.os == "darwin" {
		base = strings.ToLower(base)
	}
	if l.os == "windows" {
		base = strings.TrimSuffix(base, ".exe")
	}
	if base == "" {
		return name
	}
	return base
}

// unwrap returns the commands that a wrapper runs, none for another program.
// known is false if the line does not tell which these are.
func unwrap(name string, r run) (inner []run, known bool) {
	if name == "find" {
		return found(r)
	}
	w, ok := wrappers[name]
	if !ok {
		return nil, true
	}
	known = true
	replaces := false
	words := r.words[1:]
	for len(words) > 0 {
		option := words[0].text
		if len(option) < 2 || option[0] != '-' {
			if option == "-" && name == "env" {
				words = words[1:]
				continue
			}
			break
		}
		words = words[1:]
		if option == "--" {
			break
		}
		value := false // is the next word
		if long, ok := strings.CutPrefix(option, "--"); ok {
			long, _, has := strings.Cut(long, "=")
			replaces = replaces || long == "replace"
			value = !has && slices.Contains(w.longValues, long)
			known = known && (slices.Contains(w.longValues, long) || slices.Contains(w.longFlags, long))
		} else {
			for i := 1; i < len(option); i++ {
				o := option[i]
				if name == "command" && (o == 'v' || o == 'V') {
					return nil, true // it only says what would run
				}
				replaces = replaces || name == "xargs" && (o == 'I' || o == 'i' || o == 'J')
				if strings.IndexByte(w.values, o) >= 0 {
					value = i == len(option)-1
					break
				}
				if name == "xargs" && strings.IndexByte("eil", o) >= 0 {
					break // the rest is its value
				}
				known = known && strings.IndexByte(w.flags, o) >= 0
			}
		}
		if value && len(words) > 0 {
			words = words[1:]
		}
	}
	if w.variables {
		for len(words) > 0 && strings.Contains(words[0].text, "=") {
			known = known && assignment.MatchString(words[0].text)
			words = words[1:]
		}
	}
	words = words[min(w.args, len(words)):]
	if slices.ContainsFunc(r.words[:len(r.words)-len(words)], func(w word) bool { return w.expands }) {
		known = false // it can be more than one word
	}
	if len(words) == 0 {
		return nil, known && !w.shell && !r.more
	}
	if words[0].reserved() {
		known = false // after time, or a program with that name
	}
	if replaces {
		words = slices.Clone(words)
		for i := range words {
			// The command's name is usually not replaced.
			words[i].expands = words[i].expands || i > 0 || strings.ContainsAny(words[i].text, "{}%@#+")
		}
	}
	return []run{{words: words, end: r.end, more: r.more || name == "xargs"}}, known
}

// found returns the commands that find runs.
func found(r run) (inner []run, known bool) {
	known = true
	words := r.words
	for i := 1; i < len(words); i++ {
		if len(inner) == maxScripts {
			return inner, false
		}
		switch words[i].text {
		case "-exec", "-execdir", "-ok", "-okdir":
		default:
			known = known && !words[i].expands // it can be one of these
			continue
		}
		in := run{end: r.end}
		for i++; i < len(words); i++ {
			w := words[i]
			if w.text == ";" || w.text == "+" && words[i-1].text == "{}" {
				in.end = w.start
				break
			}
			w.expands = w.expands || strings.Contains(w.text, "{}")
			in.words = append(in.words, w)
		}
		known = known && i < len(words)
		inner = append(inner, in)
	}
	return inner, known && !r.more
}
