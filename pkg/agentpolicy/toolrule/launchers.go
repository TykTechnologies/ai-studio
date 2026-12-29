package toolrule

import (
	"regexp"
	"slices"
	"strings"
)

// launchers run commands from their arguments or their input, in ways that are
// not followed. They are a gap, unless harmless knows the form. The value is
// the arguments that make them run one, none if they always do.
var launchers = map[string][]string{
	// Other hosts, users, containers and environments.
	"ssh": nil, "sshpass": nil, "su": nil, "runuser": nil, "sg": nil, "pkexec": nil, "run0": nil, "gosu": nil,
	"chroot": nil, "unshare": nil, "nsenter": nil, "bwrap": nil, "firejail": nil, "wsl": nil,
	"docker": {"exec", "run"}, "podman": {"exec", "run"}, "nerdctl": {"exec", "run"}, "docker-compose": {"exec", "run"},
	"kubectl": {"exec", "run", "debug"}, "nix": {"run", "shell", "develop"}, "nix-shell": nil,
	// Programs that change how a command runs, or watch it.
	"strace": nil, "ltrace": nil, "gdb": nil, "lldb": nil, "valgrind": nil, "perf": nil, "watch": nil, "entr": nil, "watchexec": nil, "hyperfine": nil,
	"flock": nil, "setarch": nil, "linux32": nil, "linux64": nil, "arch": nil, "taskset": nil, "chrt": nil, "numactl": nil, "prlimit": nil, "cgexec": nil,
	"systemd-run": nil, "systemd-inhibit": nil, "dbus-run-session": nil, "dbus-launch": nil, "xvfb-run": nil, "caffeinate": nil,
	"start-stop-daemon": nil, "setpriv": nil, "capsh": nil, "ld.so": nil, "unbuffer": nil, "chronic": nil, "ifne": nil, "torsocks": nil, "proxychains": nil, "proxychains4": nil,
	"parallel": nil, "sem": nil, "script": nil, "scriptreplay": nil, "expect": nil, "socat": nil, "toybox": nil,
	"tmux": nil, "screen": nil, "at": nil, "batch": nil, "run-parts": nil, "csh": nil, "tcsh": nil, "mksh": nil, "rbash": nil, "nu": nil, "elvish": nil, "xonsh": nil,
	"start": nil, "forfiles": nil, "runas": nil, "mshta": nil, "rundll32": nil, "wmic": nil,
	// Builtins.
	"hash": {"-p"}, "enable": {"-f"}, "bind": {"-x"}, "compgen": nil, "complete": nil, "fc": nil, "repeat": nil,
	// Tools that run a command in a project.
	"npm": {"exec", "x"}, "pnpm": {"exec", "dlx"}, "yarn": {"exec", "dlx"}, "npx": {"-c", "--call"}, "bunx": nil, "cross-env": nil, "cross-env-shell": nil, "dotenv": nil, "concurrently": nil,
	"uv": {"run"}, "poetry": {"run"}, "pipenv": {"run", "shell"}, "hatch": {"run"}, "conda": {"run"}, "tox": {"exec"}, "bundle": {"exec"},
	"mise": {"exec", "x"}, "asdf": {"exec"}, "direnv": {"exec"}, "op": {"run"}, "doppler": {"run"}, "aws-vault": {"exec"},
	"git": {"-c", "--config-env", "--exec-path", "bisect", "foreach", "filter-branch", "difftool", "-x", "--exec"},
}

// interpreter is a program that runs code from a file, its input or an argument.
var interpreter = regexp.MustCompile(`^(python|pypy|perl|ruby|node|nodejs|deno|bun|php|lua|luajit|tclsh|wish|osascript|rscript|ts-node|tsx|jshell|groovy|scala|cscript|wscript)[0-9.]*$`)

// harmless reports whether a program runs no command that the line gives it,
// or one that is followed elsewhere. What a script file does is not looked at.
func harmless(name string, words []word) bool {
	args := words[1:]
	switch {
	case interpreter.MatchString(strings.ToLower(name)):
		for i, w := range args {
			switch {
			case w.expands:
				return false
			case !strings.HasPrefix(w.text, "-"):
				return !device(w.text) && w.text != "" && w.text != "eval" && w.text != "repl"
			case slices.Contains([]string{"-V", "-v", "--version", "-version", "--help"}, w.text):
				return len(args) == 1
			case w.text == "-m" && strings.HasPrefix(name, "py"):
				return i+1 < len(args) && !args[i+1].expands
			case !slices.Contains([]string{"-u", "-B", "-s", "-E", "-I", "--test", "-w"}, w.text):
				return false
			}
		}
		return false // it reads its input
	case slices.Contains([]string{"awk", "gawk", "mawk", "nawk"}, name):
		// Only what is needed to run a command or to read a program is a gap.
		return !slices.ContainsFunc(args, func(w word) bool {
			return w.expands || strings.ContainsAny(w.text, "|@") || strings.Contains(w.text, "system") ||
				len(w.text) > 1 && w.text[0] == '-' && w.text[1] != 'F' && w.text[1] != 'v'
		})
	}
	starts, ok := launchers[name]
	if !ok {
		return true
	}
	if len(starts) == 0 {
		return len(args) == 1 && (args[0].text == "--version" || args[0].text == "--help")
	}
	return !slices.ContainsFunc(args, func(w word) bool {
		option, _, _ := strings.Cut(w.text, "=")
		return slices.Contains(starts, option)
	}) && (len(args) == 0 || !args[0].expands)
}
