package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// Many programs start what a variable names. So one that a line sets for a
// program is a gap, unless its name says that it is something else: it is in
// harmlessNames, or it ends as harmlessEnding and is not in programNames.
const harmlessNames = "LOG_LEVEL DEBUG NODE_ENV CI TZ LANG LC_ALL TERM NO_COLOR FORCE_COLOR PORT CGO_ENABLED GOOS GOARCH GOMAXPROCS GOMEMLIMIT GOGC PGPASSWORD PGHOST PGPORT PGUSER PGDATABASE AWS_REGION AWS_DEFAULT_REGION"

var (
	harmlessEnding = regexp.MustCompile(`_(KEY|TOKEN|PASSWORD|SECRET|URL|PORT|HOST|REGION|ID|LEVEL|ENABLED|TIMEOUT|DSN|NAME|MODE|ENDPOINT|INTERVAL)$`)
	// programNames are the names that shells and common programs read
	// themselves. A shell variable with one can be there for programs already.
	programNames = regexp.MustCompile(`(?i)^(PATH|LD_.*|DYLD_.*|SHELL|SHELLOPTS|BASHOPTS|BASH_.*|ENV|IFS|PS[0-4]|PROMPT_COMMAND|CDPATH|FPATH|HOME|ZDOTDIR|XDG_.*|TERMINFO.*|.*PAGER|.*EDITOR|VISUAL|.*BROWSER|.*WRAPPER|.*COMMAND|.*CMD|.*FLAGS|.*OPTIONS|.*OPTS?|.*CONFIG(_.*)?|` +
		`GIT_.*|SSH_.*|SUDO_.*|MAKE.*|GO[A-Z]+|CC|CXX|CPP|AR|AS|LD|FC|RUST.*|CARGO_.*|NODE_.*|NPM_.*|PNPM_.*|YARN_.*|BUN_.*|DENO_.*|UV_.*|PIP_.*|PYTHON.*|PERL.*|RUBY.*|GEM_.*|BUNDLE_.*|JAVA_.*|JDK_.*|MAVEN_.*|GRADLE_.*|` +
		`LESS.*|MAN.*|TAR_.*|TAPE|RSYNC_.*|PG(SERVICE.*|SYSCONFDIR|PASSFILE|OPTIONS)|PSQL.*|MYSQL_HOME|WGET.*|CURL_.*|KUBE.*|DOCKER_.*|HELM_.*|COMSPEC|PATHEXT|PSMODULEPATH)$`)
	// defaults is an expansion that sets a variable.
	defaults = regexp.MustCompile(`\$\{((?:\([^)]*\))?!?[A-Za-z0-9_]+)(?:\[[^}=]*\])?:{0,2}=`)
)

// idle are values with which a pager or an editor does nothing of its own, and
// Go reads no other file.
var idle = regexp.MustCompile(`^(?:(?:PAGER|GIT_PAGER|GH_PAGER|AWS_PAGER|MANPAGER)=(?:cat)?|(?:EDITOR|VISUAL|GIT_EDITOR|GIT_SEQUENCE_EDITOR|KUBE_EDITOR)=(?:true|:)|GOWORK=(?:off)?)$`)

// setsHarmlessVariable reports whether A=b can be set for a program.
func setsHarmlessVariable(w word) bool {
	return harmlessVariable(w.variable()) || !w.expands && idle.MatchString(w.text)
}

func harmlessVariable(name string) bool {
	return identifier.MatchString(name) && (has(harmlessNames, name) || harmlessEnding.MatchString(name) && !programNames.MatchString(name))
}

// variable is the name in A=b, A+=b and A[1]=b.
func (w word) variable() string {
	name, _, _ := strings.Cut(w.text, "=")
	name, _, part := strings.Cut(name, "[")
	if part && has(zshTables, name) {
		return "" // it can define a command
	}
	return strings.TrimSuffix(name, "+")
}

func shellVariable(name string) bool {
	return identifier.MatchString(name) && (!programNames.MatchString(name) || has(harmlessNames, name))
}

// zshTables are the arrays through which zsh sets functions, aliases and options.
const zshTables = "functions dis_functions aliases dis_aliases galiases dis_galiases saliases dis_saliases builtins dis_builtins commands options modules widgets keymaps nameddirs"

const (
	// makeNames are the ones that the rules of make itself run.
	makeNames = "CO GET LEX YACC LINT M2C PC MAKEINFO TEX TEXI2DVI WEAVE CWEAVE TANGLE CTANGLE RM OUTPUT_OPTION"
	// cmakeNames are the ones of cmake itself that name no program.
	cmakeNames = "CMAKE_BUILD_TYPE CMAKE_INSTALL_PREFIX CMAKE_PREFIX_PATH CMAKE_EXPORT_COMPILE_COMMANDS CMAKE_C_STANDARD CMAKE_CXX_STANDARD CMAKE_VERBOSE_MAKEFILE CMAKE_POSITION_INDEPENDENT_CODE CMAKE_OSX_ARCHITECTURES CMAKE_OSX_DEPLOYMENT_TARGET"
)

// makes reports whether A=b, as make reads it, sets a variable that starts a
// program only if the project's files say so.
func makes(set string) bool {
	name, _, _ := strings.Cut(set, "=")
	name = strings.TrimRight(name, "+?:")
	return shellVariable(name) && !has(makeNames, name)
}

var (
	// cmakeProgram is a name that cmake's modules use for a program.
	cmakeProgram  = regexp.MustCompile(`(?i)EXECUTABLE|(COMPILER|LAUNCHER|PROGRAM|LINKER|INTERPRETER|TOOL)$`)
	cmakeHarmless = regexp.MustCompile(`^(BUILD|ENABLE|DISABLE|WITH|WITHOUT|USE)_|_(VERSION|DIR|ROOT)$`)
	cmakeSwitch   = regexp.MustCompile(`(?i)^(ON|OFF|TRUE|FALSE|YES|NO|[0-9.]+)$`)
)

// configures reports the same of A=b and A:type=b, as cmake reads it. Its
// modules start programs that many names give.
func configures(set string) bool {
	name, value, _ := strings.Cut(set, "=")
	name, _, _ = strings.Cut(name, ":")
	switch {
	case has(cmakeNames, name):
		return true
	case !shellVariable(name) || strings.HasPrefix(name, "CMAKE_") || cmakeProgram.MatchString(name):
		return false
	}
	return cmakeHarmless.MatchString(name) || cmakeSwitch.MatchString(value)
}

// builtins are the options of the builtins that set variables; see
// parseOptions. The names come after them.
var builtins, _ = parseOptions(`
export: -fnp
setx: /M /m
declare, typeset, readonly, local: -aAfFgilprtux
read: -ersa -p: -d: -n: -N: -t: -u: -i:
mapfile, readarray: -t -d: -n: -O: -s: -u:
for, select:
getopts:
printf: --
set: --
shopt: -supqo
setopt, unsetopt:
`)

// shellOptions are the ones that run nothing and export nothing.
const shellOptions = "errexit nounset pipefail xtrace verbose noglob noclobber noexec posix monitor errtrace functrace braceexpand physical extglob globstar nullglob dotglob failglob nocaseglob nocasematch lastpipe inherit_errexit checkwinsize " +
	"extendedglob nonomatch shwordsplit ksharrays"

// operands returns the words after the options of a builtin. known is false if
// one is not known, or a word can turn into one.
func (a arguments) operands(args []word) (rest []word, known bool) {
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w.anyOption() || w.braces {
			return nil, false
		}
		if len(w.text) < 2 || w.text[0] != '-' && !has(a.flags, w.text) {
			return args[i:], true
		}
		if w.text == "--" {
			return args[i+1:], true
		}
		if has(a.flags, w.text) {
			continue
		}
		_, _, next, known := a.option(w)
		if !known {
			return nil, false
		}
		if next {
			i++
		}
	}
	return nil, true
}

// setsHarmless reports whether the variables that a builtin of a shell sets, or
// the options, start no program.
func setsHarmless(name string, args []word, foreign bool) bool {
	a, ok := builtins[name]
	if !ok {
		return !foreign || !has(renames, name) && (has(readsDrives, name) || !slices.ContainsFunc(args, func(w word) bool { return drive.MatchString(w.text) }))
	}
	all := func(words []word, harmless func(string) bool) bool {
		return !slices.ContainsFunc(words, func(w word) bool { return w.anyOption() || w.braces || !harmless(w.variable()) })
	}
	exported := func(words []word) bool {
		return !slices.ContainsFunc(words, func(w word) bool { return w.anyOption() || w.braces || !setsHarmlessVariable(w) })
	}
	if name == "set" && (!foreign || len(args) > 0 && strings.HasPrefix(args[0].text, "-")) {
		return setsOptions(args)
	}
	if name == "printf" && len(args) > 0 && strings.HasPrefix(args[0].text, "-v") {
		if w := args[0]; w.text != "-v" {
			w.text = w.text[2:]
			return all([]word{w}, shellVariable)
		}
		return all(args[1:min(2, len(args))], shellVariable)
	}
	rest, known := a.operands(args)
	if !known {
		return false
	}
	switch name {
	case "export":
		return exported(rest)
	case "setx":
		return all(rest[:min(1, len(rest))], harmlessVariable)
	case "set": // in cmd.exe
		return all(rest, harmlessVariable)
	case "for", "select":
		return all(rest[:min(1, len(rest))], shellVariable)
	case "getopts":
		return len(rest) < 2 || all(rest[1:2], shellVariable)
	case "printf":
		return true
	case "shopt", "setopt", "unsetopt":
		return !slices.ContainsFunc(rest, func(w word) bool {
			return w.expands || !has(shellOptions, w.text) && !has(shellOptions, strings.ToLower(strings.ReplaceAll(w.text, "_", "")))
		})
	case "declare", "typeset", "readonly", "local":
		if slices.ContainsFunc(args[:len(args)-len(rest)], func(w word) bool { return strings.Contains(w.text, "x") }) {
			return exported(rest)
		}
	}
	return all(rest, shellVariable)
}

// setsOptions reports whether set changes only harmless options. Words without
// a -- before them are a variable and its value in fish.
func setsOptions(args []word) bool {
	for i := 0; i < len(args); i++ {
		w := args[i].text
		switch {
		case args[i].anyOption() || args[i].braces:
			return false
		case w == "--" || w == "-":
			return true
		case len(w) < 2 || w[0] != '-' && w[0] != '+' || strings.Trim(w[1:], "eufxvnCbhmBEHPTo") != "":
			return false
		}
		if strings.HasSuffix(w, "o") {
			if i++; i < len(args) && !has(shellOptions, args[i].text) {
				return false
			}
		} else if strings.Contains(w[1:], "o") {
			return false
		}
	}
	return true
}

// drive is a path of PowerShell that a variable for programs, an alias or a
// function can be at. readsDrives are the commands that only read there, and
// renames the ones that can give a program another name or a drive one.
var drive = regexp.MustCompile(`(?i)(^|[^A-Za-z0-9${ ])(env|alias|function):|(environment|alias|function)::`)

const (
	readsDrives = "get-childitem gci ls dir get-item gi get-content gc cat type test-path write-output write-host echo select-string"
	renames     = "set-alias sal new-alias nal import-alias ipal doskey new-psdrive ndr mount"
)
