package toolrule

import (
	"cmp"
	"regexp"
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
	"call":    {}, // in cmd.exe
	"npx": {
		flags: "yq", values: "pw", shell: true,
		longFlags: []string{"yes", "no", "no-install", "quiet", "ignore-existing"}, longValues: []string{"package", "workspace"},
	},
	"uvx": {
		flags: "qv", shell: true,
		longFlags: []string{"quiet", "verbose", "isolated", "offline"}, longValues: []string{"from", "with", "index", "index-url"},
	},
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
// commands of the shells that it starts.
func (l *line) run(out *simple, r run, c *command, depth int) {
	variables := 0
	for variables < len(r.words) && assignment.MatchString(r.words[variables].text) {
		name, value, _ := strings.Cut(r.words[variables].text, "=")
		l.evaluated.assign(strings.TrimSuffix(name, "+"), value)
		variables++
	}
	if slices.ContainsFunc(r.words[:variables], func(w word) bool {
		if variables == len(r.words) {
			return !shellVariable(w.variable()) // for this shell only
		}
		return !setsHarmlessVariable(w)
	}) {
		out.open = append(out.open, hole{"", notUnderstood, everyRule})
	}
	r.words = r.words[variables:]
	if len(r.words) == 0 {
		return
	}
	if depth++; depth > maxNesting {
		l.missing |= workLimit
		return
	}
	words := r.words
	name := l.program(words[0].text)
	out.add(join(words))
	out.add(l.written(c, words[0].start, r.end))
	first := []string{words[0].text}
	for _, name := range l.names(words[0].text) {
		if name == words[0].text {
			continue
		}
		first = append(first, name)
		out.add(strings.TrimSpace(name + " " + join(words[1:])))
		if len(words) > 1 {
			out.add(name + " " + l.written(c, words[1].start, r.end))
		}
	}
	place := l.place(words[0].text)
	out.respell(place, join(words[1:]), false)
	if len(words) > 1 {
		out.respell(place, l.written(c, words[1].start, r.end), false)
	}
	if strings.HasPrefix(words[0].text, "=") {
		words[0].expands = true // in zsh, the path of a program
	}
	unsaid := slices.IndexFunc(words, func(w word) bool { return w.expands })
	if unsaid < 0 && r.more {
		unsaid = len(words)
	}
	if unsaid == 0 {
		// What runs is not known, and it may be the rest.
		l.missing |= notUnderstood
		l.run(out, run{words: words[1:], end: r.end, more: r.more}, c, depth)
		return
	}
	if unsaid > 0 {
		for _, f := range first {
			out.open = append(out.open, hole{strings.TrimSpace(f + " " + join(words[1:unsaid])), notUnderstood, everyRule})
		}
		out.respell(place, join(words[1:unsaid]), true)
	}

	// Where a backslash escapes, a path loses those that are not quoted.
	if l.os == "windows" && unusual(words[0].text) &&
		(l.powershell || strings.Contains(words[0].text, `\`) || !strings.Contains(c.src[words[0].start:r.end], `\`)) {
		l.missing |= notUnderstood
	}
	if !l.powershell {
		l.evaluated.command(c.src, words)
		if tables(name, words[1:]) {
			l.missing |= notUnderstood
		}
	}
	if l.batch(words, r.more) {
		l.missing |= notUnderstood
	}

	if l.foreign && name == "iex" { // a shell of Elixir elsewhere
		name = "invoke-expression"
	}
	texts, file, exact := scripts(name, words, c.src[words[0].start:max(r.end, words[0].start)], c.stdin)
	exact = exact && (l.foreign || name != "pwsh" && name != "powershell")
	switch {
	case exact:
	case len(texts) == 0 && len(file) == 0 && unsaid < 0 && has(shells, name):
		l.missing |= runsCode // it reads its input
	default:
		l.missing |= notUnderstood
	}
	if len(texts) > 0 && (unsaid > 0 || c.open) {
		out.open = append(out.open, hole{"", notUnderstood, everyRule}) // more commands can be in it
	}
	for _, text := range texts {
		l.script(name, text, depth)
	}
	l.naming = l.widest // the other words can be for that shell too

	if group := sameName(name); groups[group] {
		// A rule can also mean the subcommand without the options before it.
		if at, _ := programs[group].subcommand(words[1:]); at > 0 {
			rest := join(words[1+at:])
			for _, name := range append(first, name) {
				out.add(strings.TrimSpace(name + " " + rest))
			}
			out.respell(place, rest, false)
		}
	}
	if form := started(name, words[1:]); form != "" {
		out.add(form)
		name, rest, _ := strings.Cut(form, " ")
		out.respell(l.place(name), rest, false)
	}

	inner, ok := unwrap(name, r)
	all := words
	if r.more {
		all = append(slices.Clone(words), word{text: "$@", expands: true, splits: true})
	}
	ok = ok && harmless(name, all) && setsHarmless(name, all[1:], l.foreign)
	if !ok {
		out.open = append(out.open, hole{"", whyNot(name, all), everyRule})
	}
	if len(file) > 0 {
		n := slices.IndexFunc(file, func(w word) bool { return w.expands })
		if n < 0 && r.more {
			n = len(file)
		}
		if n > 0 {
			args := " " + join(file[1:n])
			out.open = append(out.open, hole{strings.TrimSpace(file[0].text + args), notUnderstood, everyRule})
			for _, name := range l.names(file[0].text) {
				out.open = append(out.open, hole{strings.TrimSpace(name + args), notUnderstood, everyRule})
			}
			out.respell(l.place(file[0].text), join(file[1:n]), true)
		}
		out.add(join(file))
		for _, name := range l.names(file[0].text) {
			out.add(strings.TrimSpace(name + " " + join(file[1:])))
		}
		out.respell(l.place(file[0].text), join(file[1:]), false)
	}
	if !ok || !exact {
		// Where the command starts is not known: it can be at any word.
		for i, size := 1, 0; i < len(words) && size < maxTails && l.left.take(0); i++ {
			tail := join(words[i:])
			size += len(tail)
			out.add(tail)
			for _, name := range l.names(words[i].text) {
				out.add(strings.TrimSpace(name + " " + join(words[i+1:])))
			}
			if !several.MatchString(words[i].text) {
				out.respell(l.place(words[i].text), join(words[i+1:]), false)
			}
		}
	}
	for _, i := range inner {
		l.run(out, i, c, depth)
	}
}

// script reads a text that a shell in the line runs, as that shell does.
func (l *line) script(shell, text string, depth int) {
	powershell, foreign, os, null, naming, inside, escaped := l.powershell, l.foreign, l.os, l.null, l.naming, l.inside, l.escaped
	defer func() {
		l.powershell, l.foreign, l.os, l.null, l.naming, l.inside, l.escaped = powershell, foreign, os, null, naming, inside, escaped
	}()
	if l.escaped {
		text = strings.ReplaceAll(text, `\;`, ";")
	}
	l.escaped = false
	switch {
	case shell == "cmd":
		l.anyCase, l.endings, l.inside = true, 0, true
	case has("powershell pwsh invoke-expression", shell):
		l.anyCase, l.endings, l.inside = true, max(l.endings, 0), true // PowerShell can be that of Windows
	case !has("eval trap source .", shell) && l.endings == 1 && !l.inside:
		l.anyCase, l.endings = l.os != "linux", -1
	}
	l.widest = l.widest.with(l.naming)
	switch {
	case shell == "cmd":
		l.powershell, l.foreign, l.os, l.null = false, true, "windows", false
		if !cmdPlain(text) {
			l.missing |= notUnderstood
		}
		other := strings.ReplaceAll(text, `\`, `\\`)
		apart := cmdApart(other)
		l.escaped = true
		l.parse(apart, depth)
		l.escaped = false
		l.parse(text, depth)
		l.escaped = true
		first := cmdStarts(apart)
		if first != apart {
			l.also(func() { l.parse(first, depth) })
		}
		split, ok := cmdSplit(other)
		if !ok {
			l.missing |= notUnderstood
		}
		for _, text := range append(cmdJoins(split), split) {
			if text != apart {
				l.parse(text, depth)
			}
			if starts := cmdStarts(text); starts != text && starts != first {
				l.also(func() { l.parse(starts, depth) })
			}
		}
	case has("powershell pwsh invoke-expression", shell):
		if !powershell {
			l.parse(text, depth)
		}
		l.powershell, l.foreign, l.null = true, true, l.null && l.os != "windows"
		l.parse(text, depth)
	case has("eval trap source . sh bash zsh dash ash", shell):
		l.powershell = false
		l.parse(text, depth)
		if dash, ok := l.dash(text); ok {
			l.parse(dash, depth)
		}
	default: // a shell with its own rules
		l.missing |= notUnderstood
		l.powershell = false
		l.parse(text, depth)
	}
}

// whyNot is why a program with these arguments is not known to be harmless.
func whyNot(name string, words []word) gap {
	name = strings.ToLower(name)
	if !interpreter.MatchString(name) {
		return notUnderstood
	}
	if len(words) > 1 {
		switch first := words[1].text; {
		case first == "-m" && strings.HasPrefix(name, "py"),
			(name == "deno" || name == "bun") && !strings.HasPrefix(first, "-") && !has("run eval repl exec", first):
			return notUnderstood // a subcommand or a module, or its option
		}
	}
	said := slices.Clone(words)
	for i := range said {
		if said[i].expands {
			said[i] = word{text: "a"}
		}
	}
	if harmless(name, said) {
		return notUnderstood // a word of it can be an option, or a device
	}
	return runsCode
}

func (s *simple) add(form string) { s.addTo(&s.forms, form) }

func (s *simple) addTo(forms *[]string, form string) {
	if !s.left.take(2 + len(form)/2 + len(*forms)/8) {
		return
	}
	if !slices.Contains(*forms, form) {
		*forms = append(*forms, form)
	}
}

// started is the command that Start-Process of PowerShell runs, if the line
// says it in the usual way.
func started(name string, args []word) string {
	if name != "start-process" && name != "saps" && name != "start" {
		return ""
	}
	var form []string
	for i := 0; i < len(args); i++ {
		switch option := strings.ToLower(args[i].text); {
		case has("-filepath -argumentlist -args", option), option == ",":
		case has("-workingdirectory -verb -windowstyle -credential", option):
			i++
		case has("-wait -passthru -nonewwindow", option):
		default:
			form = append(form, strings.Fields(strings.ReplaceAll(args[i].text, ",", " "))...)
		}
	}
	return strings.Join(form, " ")
}

// program is the name that the tables have for a program.
func (l *line) program(name string) string {
	return l.baseNames(name)[0]
}

// names are the names of a program that rules can have: the one in the tables, and as
// written if it is another. Both are without the directory, and in the case that rules
// have where the system ignores it. There, the name with its ending and the path are
// more of them, each also without an ending that can be left out. See anyCase.
func (l *line) names(name string) []string {
	out := l.baseNames(name)
	if !l.anyCase {
		return out
	}
	path, base := l.clean(strings.ReplaceAll(strings.ToLower(name), `\`, "/"))
	for _, n := range []string{base, path, l.shortened(base), l.shortened(path)} {
		if n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

// clean returns the path of a program as its system reads it, and the name in it.
func (l *line) clean(name string) (path, base string) {
	windows := l.os == "windows"
	if windows || l.powershell {
		name = strings.ReplaceAll(name, `\`, "/")
	}
	if windows || l.os == "darwin" || l.powershell {
		name = strings.ToLower(name)
	}
	base = name[strings.LastIndexByte(name, '/')+1:]
	if windows {
		if len(base) > 2 && base[1] == ':' {
			base = base[2:] // in the current directory of that drive
		}
		if short := strings.TrimRight(base, ". "); short != "" { // not of . itself
			name, base = name[:len(name)-len(base)+len(short)], short
		}
	}
	return name, base
}

// shortened returns a name in lower case without an ending that this system or shell
// adds by itself.
func (l *line) shortened(name string) string {
	if l.os != "windows" && !l.powershell {
		return name
	}
	return shortened(name, l.os == "windows")
}

func (l *line) baseNames(name string) []string {
	path, base := l.clean(name)
	if lower := strings.ToLower(base); has("cmd.exe powershell.exe pwsh.exe bash.exe wsl.exe", lower) {
		base = strings.TrimSuffix(lower, ".exe") // Linux in Windows starts them too
	}
	for short := l.shortened(base); short != base; short = l.shortened(base) {
		base = cmp.Or(strings.TrimRight(short, ". "), short)
	}
	if base == "" {
		return []string{path}
	}
	if !l.foreign && !l.powershell && base[0] == 'g' && has(gnuNames, base[1:]) {
		return []string{base[1:], base}
	}
	return []string{base}
}

// gnuNames are the programs that have a g before their name where the system
// has its own ones, such as on macOS.
const gnuNames = `
		arch b2sum base32 base64 basename basenc cat chcon chgrp chmod chown chroot cksum comm cp csplit cut date dd df dir dircolors dirname du echo env expand expr factor false fmt fold
		groups head hostid id install join kill link ln logname ls md5sum mkdir mkfifo mknod mktemp mv nice nl nohup nproc numfmt od paste pathchk pinky pr printenv printf ptx pwd
		readlink realpath rm rmdir runcon seq sha1sum sha224sum sha256sum sha384sum sha512sum shred shuf sleep sort split stat stdbuf stty sum sync
		tac tail tee test timeout touch tr true truncate tsort tty uname unexpand uniq unlink uptime users vdir wc who whoami yes
		find locate updatedb xargs awk grep egrep fgrep m4 make sed tar time which patch ed indent diff cmp diff3 sdiff`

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
			known = known && assignment.MatchString(words[0].text) && setsHarmlessVariable(words[0])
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

// findRunsNothing are the options and tests of find that run no command.
const findRunsNothing = "-H -L -P -E -X -d -x -s -daystart -depth -files0-from -follow -ignore_readdir_race -noignore_readdir_race -maxdepth -mindepth -mount -xdev -noleaf -regextype -warn -nowarn " +
	"-amin -anewer -atime -cmin -cnewer -ctime -empty -executable -false -fstype -gid -group -ilname -iname -inum -ipath -iregex -iwholename -links -lname -mmin -mtime -name -newer -nogroup -nouser -path -perm -readable -regex -samefile -size -true -type -uid -used -user -wholename -writable -xtype " +
	"-delete -fls -fprint -fprint0 -fprintf -ls -print -print0 -printf -prune -quit -a -and -o -or -not --version --help"

// findTest is a test of find with a letter or number in its name or value.
var findTest = regexp.MustCompile(`^(-newer[aBcm][aBcmt]|-[0-9]+[A-Za-z]*|-O[0-3]|-B(min|newer|time))$`)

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
			option := strings.HasPrefix(words[i].text, "-") && len(words[i].text) > 1
			known = known && !words[i].expands && (!option || has(findRunsNothing, words[i].text) || findTest.MatchString(words[i].text))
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
