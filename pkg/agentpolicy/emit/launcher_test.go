package emit

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func encodeLauncherOf(t *testing.T, f Format, l Launcher) (string, error) {
	t.Helper()
	raw, err := json.Marshal(l)
	require.NoError(t, err)
	var settings map[string]any
	require.NoError(t, json.Unmarshal(raw, &settings))
	out, err := f.Encode(settings)
	return string(out), err
}

// The agent gets the key and every value as they are, or does not start.
func TestLauncher_Runs(t *testing.T) {
	shells := map[Format][]string{LauncherSh: {"sh"}, LauncherPS1: {"pwsh", "-NoProfile", "-File"}}
	hostile := `https://gw/a b'c"d$(touch x)` + "`touch x`" + `$HOME;touch x&%PATH%\`
	for f, shell := range shells {
		if _, err := exec.LookPath(shell[0]); err != nil || runtime.GOOS == "windows" {
			t.Logf("no %s here", shell[0])
			continue
		}
		run := func(t *testing.T, l Launcher, tyk string, env ...string) (string, error) {
			dir := t.TempDir()
			script, err := encodeLauncherOf(t, f, l)
			require.NoError(t, err)
			for name, content := range map[string]string{
				"agent":  "#!/bin/sh\nprintf '%s|' \"$AGENT_KEY\" \"$AGENT_URL\" \"$@\"\nexit 7\n",
				"tyk-ai": "#!/bin/sh\n" + tyk + "\n",
				"start":  script,
			} {
				if name == "start" && f == LauncherPS1 {
					name += ".ps1"
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o755))
			}
			start := filepath.Join(dir, "start")
			if f == LauncherPS1 {
				start += ".ps1"
			}
			cmd := exec.Command(shell[0], append(append([]string{}, shell[1:]...), start, "-p", "two words")...)
			cmd.Dir, cmd.Env = dir, append([]string{"PATH=" + dir + ":" + os.Getenv("PATH"), "HOME=" + dir}, env...)
			out, err := cmd.Output()
			assert.NoFileExists(t, filepath.Join(dir, "x"))
			return string(out), err
		}
		l := Launcher{Program: "agent", Name: "Agent", KeyVariable: "AGENT_KEY", Env: map[string]string{"AGENT_URL": hostile}}
		byCommand, byUser := l, l
		byCommand.KeyCommand, byUser.KeyFrom = Command{"tyk-ai", "token"}, "TYK_API_KEY"
		t.Run(string(f), func(t *testing.T) {
			out, err := run(t, byCommand, `[ "$1" = token ] && echo secret`)
			var exit *exec.ExitError
			require.ErrorAs(t, err, &exit)
			assert.Equal(t, 7, exit.ExitCode(), "the agent's own")
			assert.Equal(t, "secret|"+hostile+"|-p|two words|", out)
			out, _ = run(t, byUser, "exit 1", "TYK_API_KEY=mine")
			assert.True(t, strings.HasPrefix(out, "mine|"), out)
			gone := byCommand
			gone.Program = "not-installed"
			_, err = run(t, gone, "echo secret")
			assert.Error(t, err, "the agent is not installed")
			for name, start := range map[string]func() (string, error){
				"the helper fails":       func() (string, error) { return run(t, byCommand, "echo x; exit 3") },
				"the helper has nothing": func() (string, error) { return run(t, byCommand, "exit 0") },
				"the user has no key":    func() (string, error) { return run(t, byUser, "exit 1", "AGENT_KEY=other") },
			} {
				out, err := start()
				assert.Error(t, err, name)
				assert.Empty(t, out, name)
			}
		})
	}
}

func TestLauncher_Refuses(t *testing.T) {
	good := Launcher{Program: "agent", Name: "Agent", KeyVariable: "KEY", KeyFrom: "MINE", Env: map[string]string{"URL": "u"}}
	for name, change := range map[string]func(*Launcher){
		"program":       func(l *Launcher) { l.Program = "a b" },
		"no key":        func(l *Launcher) { l.KeyFrom = "" },
		"two keys":      func(l *Launcher) { l.KeyCommand = Command{"a"} },
		"no variable":   func(l *Launcher) { l.KeyVariable = "" },
		"variable name": func(l *Launcher) { l.Env = map[string]string{"A=1;B": "u"} },
		"line break":    func(l *Launcher) { l.Env = map[string]string{"URL": "u\nx"} },
		"curly quote":   func(l *Launcher) { l.Env = map[string]string{"URL": "u\u2019"} },
	} {
		l := good
		change(&l)
		for _, f := range []Format{LauncherSh, LauncherPS1} {
			_, err := encodeLauncherOf(t, f, l)
			assert.Error(t, err, name)
		}
	}
	_, err := encodeLauncherOf(t, LauncherSh, good)
	assert.NoError(t, err)
}
