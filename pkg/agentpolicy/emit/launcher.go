package emit

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Launcher is a script that starts an agent with its gateway in environment
// variables, for an agent that reads the gateway from nowhere else. The key and
// the address are set together, so that the key cannot go to another address.
type Launcher struct {
	// Program is the agent's command.
	Program string `json:"program"`
	// Name is what a person calls the agent.
	Name string `json:"name"`
	// KeyVariable is the variable that the agent reads its key from. The key is
	// what KeyCommand prints, or the value of KeyFrom, which the user sets.
	KeyVariable string  `json:"key_variable"`
	KeyCommand  Command `json:"key_command,omitempty"`
	KeyFrom     string  `json:"key_from,omitempty"`
	// Env are the other variables.
	Env map[string]string `json:"env"`
}

var envName = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)

// encodeLauncher writes a Launcher as decoded JSON. Every value is in single
// quotes, where neither shell gives a character a meaning but the quote itself.
func encodeLauncher(f Format, settings map[string]any) ([]byte, error) {
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, err
	}
	var l Launcher
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, err
	}
	if !plainArg.MatchString(l.Program) || l.Name == "" || (l.KeyCommand == nil) == (l.KeyFrom == "") {
		return nil, errors.New("a launcher needs a program, its name and one source for the key")
	}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(l.Env)), []string{l.KeyVariable, l.KeyFrom}) {
		if !envName.MatchString(name) && (name != "" || l.KeyVariable == "") {
			return nil, fmt.Errorf("%q is not the name of an environment variable", name)
		}
	}
	for _, text := range slices.Concat(slices.Collect(maps.Values(l.Env)), l.KeyCommand, []string{l.Name}) {
		// PowerShell also reads quotes that are not ASCII.
		if strings.ContainsFunc(text, func(r rune) bool { return r < ' ' || r > '~' }) {
			return nil, fmt.Errorf("%q cannot be written into a script", text)
		}
	}
	if f == LauncherPS1 {
		return []byte(l.powerShell()), nil
	}
	return []byte(l.posix()), nil
}

const launcherComment = "# Starts %s with the gateway. Written by Tyk AI Studio.\n"

func (l Launcher) noKey() string {
	if l.KeyFrom != "" {
		return "Set the environment variable " + l.KeyFrom + " to your key for the gateway."
	}
	return "There is no key for the gateway. Sign in with tyk-ai login first."
}

func (l Launcher) posix() string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	var b strings.Builder
	b.WriteString("#!/bin/sh\n")
	fmt.Fprintf(&b, launcherComment, l.Name)
	if l.KeyFrom != "" {
		fmt.Fprintf(&b, "key=${%s:-}\n", l.KeyFrom)
	} else {
		args := make([]string, len(l.KeyCommand))
		for i, arg := range l.KeyCommand {
			args[i] = quote(arg)
		}
		fmt.Fprintf(&b, "key=$(%s) || exit 1\n", strings.Join(args, " "))
	}
	fmt.Fprintf(&b, "if [ -z \"$key\" ]; then\n  echo %s >&2\n  exit 1\nfi\n", quote(l.noKey()))
	fmt.Fprintf(&b, "export %s=\"$key\"\n", l.KeyVariable)
	for _, name := range slices.Sorted(maps.Keys(l.Env)) {
		fmt.Fprintf(&b, "export %s=%s\n", name, quote(l.Env[name]))
	}
	fmt.Fprintf(&b, "exec %s \"$@\"\n", l.Program)
	return b.String()
}

// powerShell puts the variables back when the agent ends: a script runs in the
// user's session, where another program could send them elsewhere.
func (l Launcher) powerShell() string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }
	var b strings.Builder
	fmt.Fprintf(&b, launcherComment, l.Name)
	if l.KeyFrom != "" {
		fmt.Fprintf(&b, "$key = $env:%s\n", l.KeyFrom)
	} else {
		args := make([]string, len(l.KeyCommand))
		for i, arg := range l.KeyCommand {
			args[i] = quote(arg)
		}
		fmt.Fprintf(&b, "$key = & %s\nif ($LASTEXITCODE -ne 0) { exit 1 }\n", strings.Join(args, " "))
	}
	fmt.Fprintf(&b, "if (-not $key) {\n  [Console]::Error.WriteLine(%s)\n  exit 1\n}\n", quote(l.noKey()))
	fmt.Fprintf(&b, "$set = @{\n  %s = $key\n", quote(l.KeyVariable))
	for _, name := range slices.Sorted(maps.Keys(l.Env)) {
		fmt.Fprintf(&b, "  %s = %s\n", quote(name), quote(l.Env[name]))
	}
	b.WriteString("}\n$before = @{}\n$code = 1\n")
	b.WriteString("foreach ($name in $set.Keys) { $before[$name] = [Environment]::GetEnvironmentVariable($name) }\n")
	b.WriteString("try {\n  foreach ($name in $set.Keys) { [Environment]::SetEnvironmentVariable($name, $set[$name]) }\n")
	fmt.Fprintf(&b, "  & %s @args\n  $code = $LASTEXITCODE\n", l.Program)
	b.WriteString("} finally {\n  foreach ($name in $set.Keys) { [Environment]::SetEnvironmentVariable($name, $before[$name]) }\n}\nexit $code\n")
	return b.String()
}
