package hook

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

func TestPowerShell(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("only asked on Linux and macOS, see TestPowerShell_Decision")
	}
	for name, tc := range map[string]struct {
		files              []string
		path, shell, login string
		client             []string
		loginErr, pathErr  error
		fileErr            string
		want               bool
	}{
		"nowhere":                       {login: "/bin/bash"},
		"on the hook's PATH":            {files: []string{"/a/pwsh"}, login: "/bin/bash", want: true},
		"under the other name":          {files: []string{"/a/powershell"}, login: "/bin/bash", want: true},
		"only on the client's PATH":     {files: []string{"/c/pwsh"}, client: []string{"/b:/c"}, login: "/bin/bash", want: true},
		"on neither":                    {files: []string{"/d/pwsh"}, client: []string{"/b:/c"}, login: "/bin/bash"},
		"in the fixed place":            {files: []string{"/usr/local/bin/pwsh"}, login: "/bin/bash", want: true},
		"the account's shell":           {login: "/opt/ps/pwsh", want: true},
		"the account's shell, .exe":     {login: "/opt/ps/pwsh.exe", want: true},
		"SHELL":                         {login: "/bin/bash", shell: "/opt/ps/pwsh", want: true},
		"no shell of the account":       {want: true},
		"the account cannot be read":    {login: "/bin/bash", loginErr: errors.New("x"), want: true},
		"the client's PATH is unknown":  {login: "/bin/bash", pathErr: errors.New("x"), want: true},
		"a directory cannot be read":    {login: "/bin/bash", fileErr: "/a/pwsh", want: true},
		"a PATH with a relative folder": {login: "/bin/bash", path: "/a:bin", want: true},
		"a PATH with an empty folder":   {login: "/bin/bash", path: "/a::/b", want: true},
	} {
		if tc.path == "" {
			tc.path = "/a"
		}
		s := shells{
			getenv: func(k string) string { return map[string]string{"PATH": tc.path, "SHELL": tc.shell}[k] },
			login:  func() (string, error) { return tc.login, tc.loginErr },
			paths:  func() ([]string, error) { return tc.client, tc.pathErr },
			isFile: func(p string) (bool, error) {
				if p == tc.fileErr {
					return false, errors.New("x")
				}
				return slices.Contains(tc.files, p), nil
			}}
		assert.Equal(t, tc.want, s.powerShell(), name)
	}
}

// TestPowerShell_Decision: only a call whose shell is unknown depends on it.
func TestPowerShell_Decision(t *testing.T) {
	const line = `for f in a b; do echo $f; done`
	for agent := range clients {
		w := newWorld(t, agent)
		w.seed()
		w.rules(deny("push", "shell:git push *"))
		asked := 0
		gap := func(found bool, os string) string {
			asked = 0
			w.options = func(o *Options) {
				o.machine.os = os
				o.powerShell = func() bool { asked++; return found }
			}
			return w.check(shellEvent(t, agent, line)).Decision.Gap
		}
		assert.Empty(t, gap(false, "linux"), agent)
		unknown := toolrule.NotUnderstood
		if agent == ClaudeCode {
			unknown = ""
		}
		assert.Equal(t, unknown, gap(true, "linux"), agent)
		assert.Equal(t, unknown != "", asked > 0, agent)
		assert.Equal(t, unknown, gap(false, "windows"), agent)
		assert.Zero(t, asked, "on Windows it is always there")
	}
}

// TestThisShells looks on this machine, as a program that a shell starts whose
// start-up files change PATH.
func TestThisShells(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("not looked up here")
	}
	if os.Getenv("HOOK_TEST_CHILD") != "" {
		s := thisShells()
		login, err := s.login()
		require.NoError(t, err)
		paths, err := s.paths()
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(os.Getenv("HOOK_TEST_CHILD"), []byte(login+"\n"+s.getenv("PATH")+"\n"+strings.Join(paths, "\n")), 0o600))
		return
	}
	dir := t.TempDir()
	exe, err := os.Executable()
	require.NoError(t, err)
	for _, command := range []string{"PATH=/hook; export PATH; %; exit $?", "PATH=/hook; export PATH; exec %"} {
		out := filepath.Join(dir, "out")
		cmd := exec.Command("/bin/sh", "-c", strings.ReplaceAll(command, "%", "'"+exe+"' -test.run='TestThisShells$'"))
		cmd.Env = []string{"PATH=/client", "HOOK_TEST_CHILD=" + out}
		if got, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, got)
		}
		raw, err := os.ReadFile(out)
		require.NoError(t, err)
		lines := strings.Split(string(raw), "\n")
		assert.True(t, strings.HasPrefix(lines[0], "/"), "login shell %q", lines[0])
		assert.Equal(t, "/hook", lines[1])
		// The client is this test, however it was started.
		if strings.Contains(command, "exec") || runtime.GOOS == "darwin" && len(lines) == 3 { // see parentPaths
			assert.Equal(t, []string{os.Getenv("PATH")}, lines[2:])
		} else {
			assert.Equal(t, []string{"/client", os.Getenv("PATH")}, lines[2:])
		}
	}
}
