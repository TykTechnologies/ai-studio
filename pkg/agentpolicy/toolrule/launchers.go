package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// These always run a command, or can do it in ways that are not followed, so
// any form of them is a gap.
const alwaysRun = `
		ssh sshpass autossh mosh rsh su runuser sg pkexec run0 gosu chroot unshare nsenter bwrap firejail proot fakeroot wsl nix-shell ansible
		strace ltrace gdb lldb valgrind perf watch entr watchexec nodemon hyperfine flock setarch linux32 linux64 arch taskset chrt numactl prlimit cgexec faketime
		systemd-run systemd-inhibit dbus-run-session dbus-launch xvfb-run caffeinate start-stop-daemon daemonize setpriv capsh ld.so unbuffer chronic ifne torsocks proxychains proxychains4 rlwrap winpty
		parallel sem script scriptreplay expect socat toybox tmux screen at batch run-parts csh tcsh mksh rbash nu elvish xonsh vim vi nvim view ex ed emacs
		compgen complete fc repeat bunx cross-env cross-env-shell dotenv concurrently
		sftp start forfiles runas mshta rundll32 wmic schtasks exist not defined errorlevel cmdextversion
		irb pry ghci ipython ipython3 bpython ocaml ftp gunicorn explorer regsvr32
		invoke-item ii iwmi start-process saps invoke-command icm start-job sajb start-threadjob invoke-wmimethod invoke-cimmethod new-scheduledtaskaction register-scheduledjob add-type nerdctl nix mise asdf op doppler aws-vault emulate conhost pcalua wt
		uname26 i386 i486 i586 i686 athlon x86_64 ia64 ppc ppc32 ppc64 ppc64le ppcle s390 s390x sparc sparc32 sparc64 mips mips32 mips64 parisc parisc32 parisc64 alpha arm armv7l aarch64
		runcon choom uclampset openvt newgrp logsave scriptlive catchsegv fakechroot eatmydata nocache cpulimit timelimit trickle softlimit chpst setuidgid envdir envuidgid tini dumb-init
		debconf debconf-apt-progress debugfs dpkg-architecture ssh-agent gpg-agent gdbserver lldb-server ld-linux.so.2 ld-linux-x86-64.so.2 ld-linux-aarch64.so.1 pee zrun ccache distcc sccache rvm fstab-decode
		sandbox-exec launchctl dotenvx infisical teller chamber envchain su-exec with-contenv foreman rush open savelog
		xterm x-terminal-emulator gnome-terminal konsole rvim rview vimdiff vim.tiny vim.basic editor sensible-editor pdb pdb3 ipdb`

// sameAs are the other names of a program.
var sameAs = map[string]string{"gmake": "make", "fdfind": "fd", "docker-compose": "docker compose", "mamba": "conda", "micromamba": "conda", "gsed": "sed", "mariadb": "mysql", "gawk": "awk", "mawk": "awk", "nawk": "awk", "nodejs": "node"}

// pips are the names of pip for one version of Python.
var pips = regexp.MustCompile(`^pip[0-9.]+$`)

func sameName(name string) string {
	if pips.MatchString(name) {
		return "pip"
	}
	if other, ok := sameAs[name]; ok {
		return other
	}
	return name
}

// has reports whether a list has the word.
func has(list, word string) bool {
	for w := range strings.FieldsSeq(list) {
		if w == word {
			return true
		}
	}
	return false
}

// anyOption reports whether a word can turn into an option.
func (w word) anyOption() bool {
	return w.splits || w.expands && strings.ContainsAny(w.text[:min(1, len(w.text))], "$`")
}

// interpreter is a program that runs code from a file, its input or an argument.
var interpreter = regexp.MustCompile(`^(python|pythonw|py|pypy|perl|ruby|node|nodejs|deno|bun|php|lua|luajit|tclsh|wish|osascript|rscript|ts-node|tsx|jshell|groovy|scala|cscript|wscript|julia|elixir|iex|erl|octave|guile|racket|sbcl|clojure|clj|bb|swift|ghc|runghc|r|gnuplot|m4|dc)(?:[0-9.]*|[0-9][0-9.]*[dt]?(?:-(?:intel64|dbg|[a-z0-9_]+-(?:linux|darwin)[a-z0-9_-]*))?)$`)

// otherShell is a shell by a name that scripts does not have, such as one with a
// version or a restricted one.
var otherShell = regexp.MustCompile(`^(?:git-shell|r?(?:sh|bash|zsh|dash|ksh|mksh|lksh|pdksh|oksh|yash|osh|ysh|posh|fish|ash|hush|csh|tcsh)[0-9.-]*(?:static)?)$`)

// shells are the names that scripts has.
const shells = "sh bash zsh dash ksh fish ash hush"

// fileOptions are the options of an interpreter that a file can follow. The
// same letter can stand for code in another one.
var fileOptions = map[string]string{"python": "-u -B -s -S -E -I -O -OO", "pythonw": "-u -B -s -S -E -I -O -OO",
	"py": "-2 -3 -3.8 -3.9 -3.10 -3.11 -3.12 -3.13 -3.14 -u -B -s -S -E -I -O -OO", "pypy": "-u -B -s -S -E -I -O -OO", "perl": "-w -T", "ruby": "-w", "node": "--test --watch", "nodejs": "--test --watch", "bun": "--watch --hot", "deno": "-A"}

// optionsAnywhere are the interpreters that take options, code or - for their
// input after the file too, or by which that is not known.
const optionsAnywhere = "py bb clj scala swift octave gnuplot m4 dc ghc osascript cscript wscript julia wish"

// readsInput are the interpreters that go on with their input after a file.
const readsInput = "r jshell iex erl sbcl"

// fileName is a word that no interpreter reads as code instead.
var fileName = regexp.MustCompile(`^[\pL\pN_ ./\\:@%+,~*?-]+$`)

func fromFile(name string, args []word) bool {
	if len(args) == 1 && (args[0].text == "--version" || args[0].text == "--help" || args[0].text == "-V" || args[0].text == "-v" && !strings.HasPrefix(name, "py")) {
		return true
	}
	if has(readsInput, name) {
		return false
	}
	if name == "deno" || name == "bun" {
		if len(args) > 0 && args[0].text == "run" {
			args = args[1:]
		} else if len(args) == 0 || !strings.Contains(args[0].text, ".") {
			return len(args) > 0 && followed(name, args)
		}
	}
	for i, w := range args {
		switch {
		case w.expands:
			return false
		case !strings.HasPrefix(w.text, "-"):
			if has(optionsAnywhere, name) && slices.ContainsFunc(args[i+1:], func(w word) bool {
				return w.expands || strings.HasPrefix(w.text, "-") || strings.HasPrefix(w.text, "//") || device(w.text)
			}) {
				return false
			}
			return !device(w.text) && !has("eval repl inspect debug", w.text) && fileName.MatchString(w.text)
		case w.text == "-m" && strings.HasPrefix(name, "py"):
			// The modules that start nothing are in options.
			return i+1 < len(args) && !args[i+1].expands && followed("python-m "+args[i+1].text, args[i+2:])
		case !has(fileOptions[name], w.text):
			return false
		}
	}
	return false // it reads its input
}

// sedScript is a script of sed without commands that run one: s without the
// flag e, the ones that print, delete and move text, and a, c and i.
var sedScript = func() *regexp.Regexp {
	// A pattern has a list in brackets as a whole, or it is not known: what
	// ends it there depends on the version.
	pattern := func(end string) string {
		class := `|\[\^?\[:[a-z]+:\]\]`
		if end == ":" {
			class = ""
		}
		member := `\[\]` + end + `\\\n]`
		return `(?:[^\[` + end + `\\\n]|\\(?:.|\n)|\[\^?[^\^` + member + `[^` + member + `*\]` + class + `)*`
	}
	address := `(?:[0-9]+(?:~[0-9]+)?|\$|/` + pattern("/") + `/[IM]*)`
	var commands []string
	for _, d := range []string{"/", "|", "#", ",", "@", ":", "!", "%", "~", "_", "+"} {
		from, part := pattern(d), `(?:[^`+d+`\\\n]|\\(?:.|\n))*`
		if d == "|" || d == "+" {
			d = `\` + d
		}
		commands = append(commands, `s`+d+from+d+part+d+`[gpiIM0-9]*`, `y`+d+part+d+part+d)
	}
	command := `(?:` + strings.Join(commands, "|") + `|[dDgGhHlnNpPqQxz=][0-9]*|[aci](?:[^\\\n]|\\(?:.|\n))*)`
	return regexp.MustCompile(`^[\s;]*(?:(?:` + address + `(?:,[+~]?` + address + `)?)?\s*!?\s*\{?\s*` + command + `\s*(?:[;}\n]\s*)*)*$`)
}()

func sedRunsNothing(args []word) bool {
	given := false // is the script, by an option
	for i := 0; i < len(args); i++ {
		switch w := args[i]; {
		case w.anyOption():
			return false
		case !strings.HasPrefix(w.text, "-") || w.text == "-":
		case has("-e --expression", w.text), !strings.HasPrefix(w.text, "--") && !strings.HasPrefix(w.text, "-i") && strings.HasSuffix(w.text, "e") && strings.Trim(w.text, "-nErsuze") == "":
			if i++; i >= len(args) || args[i].expands || !sedScript.MatchString(args[i].text) {
				return false
			}
			given = true
		case strings.HasPrefix(w.text, "-i"), has("--in-place --quiet --silent --regexp-extended --null-data --separate --unbuffered --posix --version --help", w.text), strings.HasPrefix(w.text, "--in-place="),
			!strings.HasPrefix(w.text, "--") && strings.Trim(w.text, "-nErsuz") == "":
		default:
			return false
		}
	}
	if given {
		return true
	}
	for _, w := range args {
		if w.text != "" && w.text[0] == '-' {
			continue
		}
		if w.expands || !sedScript.MatchString(w.text) {
			return false
		}
		if w.text != "" { // on a Mac, -i can have an empty argument
			return true
		}
	}
	return true
}

// client is a database client. It runs what its statements and settings say, so
// only the options here are known: flags, the ones a value follows, and the
// ones for a statement and for a file with statements. With one of alone and
// nothing else it only shows something.
type client struct{ flags, values, statement, file, alone string }

var clients = map[string]client{
	"psql": {
		flags:     "A a b e E n q t w W x X 1 z 0 no-align echo-all echo-errors echo-queries echo-hidden no-readline quiet tuples-only no-password password expanded no-psqlrc single-transaction csv html H",
		values:    "h p U d F R v T host port username dbname field-separator record-separator set variable",
		statement: "c command", file: "f file", alone: "-l --list -V --version --help",
	},
	"mysql": {
		flags:     "N B s r t v f q A C b H X E password batch silent skip-column-names raw table verbose force quick no-auto-rehash compress html xml vertical",
		values:    "h P u D S host port user database socket protocol default-character-set connect-timeout",
		statement: "e execute", alone: "-V --version --help",
	},
	"sqlite3": {
		flags: "header noheader csv json line list column html markdown table box quote tabs readonly batch bail echo", values: "separator nullvalue newline", alone: "-version --version -help --help",
	},
}

// A statement of a client is known when it is SQL of a common kind, without a
// comment, a name that loads or starts something, or a function that is not in
// sqlKnown; or a command of the client's own that only shows or sets something.
var (
	clientCommand = regexp.MustCompile(`^\s*(?:\\(?:d[a-zA-Z+]*|l\+?|x|timing|conninfo)|\.(?:tables|schema|headers?|mode|indexes|databases))(?:[ \t][\w.* ]*)?$`)
	clientSQL     = regexp.MustCompile(`(?i)^(?:\s*(?:(?:select|with|insert|update|delete|truncate|show|describe|desc|explain|use|begin|commit|rollback|grant|revoke|values)\b|(?:create|alter|drop)\s+(?:temp\s+|temporary\s+|unique\s+)?(?:table|index|view|database|schema)\b)[^\\;]*(?:;|$))+\s*$`)
	clientStarts  = regexp.MustCompile(`(?im)\b(?:system|program|load_extension|load_file|uescape|edit|pager|language|plugin|soname|execute|outfile|dumpfile)\b|^\s*(?:[.!]|(?:source|tee|delimiter)\b)|--|/\*|#`)
	sqlTable      = regexp.MustCompile(`(?i)\b(into|table(?:\s+if\s+not\s+exists)?)\s+[a-z_][\w.]*\s*\(`)
	sqlCall       = regexp.MustCompile(`([^\s(),:;=<>+*/%|&!-]+)\s*\(`)
)

// sqlKnown are the words before a parenthesis that call nothing else.
const sqlKnown = "select from where and or not in as on by using values exists any all some over filter when then else case union intersect except limit like between having with into set return returning key primary unique check default " +
	"count sum avg min max total coalesce ifnull nullif if iif greatest least abs round floor ceil ceiling mod power sqrt random rand lower upper length char_length substr substring trim ltrim rtrim left right concat concat_ws group_concat string_agg " +
	"array_agg json_agg jsonb_agg json_object json_extract json_build_object row_number rank dense_rank lag lead first_value last_value now date time datetime strftime timestamp date_trunc date_part date_format date_add date_sub extract to_char to_date " +
	"cast convert typeof version database current_database changes last_insert_rowid pg_size_pretty pg_database_size pg_relation_size pg_total_relation_size varchar char character decimal numeric int integer float bit"

func sqlRunsNothing(s string) bool {
	if !clientSQL.MatchString(s) || clientStarts.MatchString(s) {
		return false
	}
	for _, call := range sqlCall.FindAllStringSubmatch(sqlTable.ReplaceAllString(s, "$1 ("), -1) {
		if !has(sqlKnown, strings.ToLower(call[1])) {
			return false
		}
	}
	return true
}

func (c client) runsNothing(args []word) bool {
	if len(args) == 1 && has(c.alone, args[0].text) {
		return true
	}
	given, database := false, false
	known := func(w word) bool {
		given = true
		return !w.expands && (clientCommand.MatchString(w.text) || sqlRunsNothing(w.text))
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w.anyOption() || w.braces || w.expands && !w.quoted {
			return false // it can be any option
		}
		name, dash := strings.CutPrefix(w.text, "-")
		switch {
		case !dash && c.statement != "": // a database or a user
			continue
		case !dash:
			if database && !known(w) {
				return false
			}
			database = true
			continue
		}
		long, value, attached := strings.Cut(strings.TrimPrefix(name, "-"), "=")
		for !strings.HasPrefix(name, "-") && c.statement != "" { // letters, which can stand together
			if name == "" {
				return false
			}
			long, value = name[:1], name[1:]
			if attached = value != ""; !attached || !has(c.flags, long) {
				break
			}
			name = value
		}
		if long == "p" && c.file == "" && c.statement != "" || long == "password" && attached {
			continue // the password can only be in the same word
		}
		if has(c.flags, long) && !attached {
			continue
		}
		if !attached {
			if i++; i >= len(args) || args[i].splits {
				return false
			}
			value = args[i].text
		}
		switch {
		case has(c.values, long):
		case has(c.statement, long):
			if !known(word{text: value, expands: w.expands || args[i].expands}) {
				return false
			}
		case has(c.file, long) && value != "-" && !device(value) && !w.expands && !args[i].expands:
			given = true
		default:
			return false
		}
	}
	return given // else it reads its input
}

// checks are the programs whose arguments are read in a way of their own. All
// others that can start one are in options.
var checks = map[string]func(args []word) bool{
	"awk": func(args []word) bool {
		// Only what is needed to run a command or to read a program is a gap.
		return !slices.ContainsFunc(args, func(w word) bool {
			return w.expands || strings.ContainsAny(w.text, "|@") || strings.Contains(w.text, "system") ||
				len(w.text) > 1 && w.text[0] == '-' && w.text[1] != 'F' && w.text[1] != 'v'
		})
	},
	"psql": clients["psql"].runsNothing, "mysql": clients["mysql"].runsNothing, "sqlite3": clients["sqlite3"].runsNothing,
	"sed":  sedRunsNothing,
	"less": func(args []word) bool { return !startsCommand(args) && followed("less", args) },
	"more": func(args []word) bool { return !startsCommand(args) && followed("more", args) }, // less on some systems
	"fd": func(args []word) bool {
		// Another program with this name reads its arguments as a shell does.
		return !slices.ContainsFunc(args, func(w word) bool { return strings.ContainsAny(w.text, "=`") || strings.Contains(w.text, "$(") }) && followed("fd", args)
	},
	"crontab": func(args []word) bool { return len(args) > 0 && followed("crontab", args) }, // else it reads its input
	"tar": func(args []word) bool {
		if len(args) > 0 && !args[0].expands && !strings.HasPrefix(args[0].text, "-") {
			args = slices.Clone(args)
			args[0].text = "-" + args[0].text // the old way to write options
		}
		return followed("tar", args)
	},
}

// startsCommand reports whether less can read an argument as a command of its own.
func startsCommand(args []word) bool {
	return slices.ContainsFunc(args, func(w word) bool { return w.braces || strings.HasPrefix(w.text, "+") })
}

// harmless reports whether a program runs no command that the line gives it,
// or one that is followed elsewhere. What a script file does is not looked at.
func harmless(name string, words []word) bool {
	args := words[1:]
	if lower := strings.ToLower(name); interpreter.MatchString(lower) {
		return fromFile(interpreter.FindStringSubmatch(lower)[1], args)
	} else if otherShell.MatchString(lower) && !has(shells, name) {
		return false
	}
	name = sameName(name)
	if check, ok := checks[name]; ok {
		return check(args)
	}
	if _, ok := programs[name]; !ok && !groups[name] && !has(alwaysRun, name) {
		return true // it is in none of the tables
	}
	return followed(name, args)
}
