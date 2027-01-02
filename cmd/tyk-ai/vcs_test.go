package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/hook"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const testHash = "0123456789abcdef0123456789abcdef01234567"

// checkout makes a git checkout with the address of its remote.
func checkout(t *testing.T, remote string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git", "objects"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, ".git", "refs"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "HEAD"), []byte(testHash+"\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, ".git", "config"), []byte("[remote \"origin\"]\n\turl = "+remote+"\n"), 0o600))
	return dir
}

var testReference = vcsref.Reference{Type: "git", Repository: "https://git.example.com/org/repo", Revision: testHash}

// TestVCS_Lines: a shell that runs the lines has the variables, and Studio makes
// the same reference of the headers in them.
func TestVCS_Lines(t *testing.T) {
	const mine = "X-Mine: it's \"$HOME\" `id` \\ \u2019\nx-tyk-vcs-repository : https://old.example.com/a/b"
	const kept = "X-Mine: it's \"$HOME\" `id` \\ \u2019"
	shells := map[string]struct {
		program string
		args    func(lines string) []string
	}{
		"posix": {"sh", func(lines string) []string {
			return []string{"-c", lines + "\nprintf '%s\\001' \"$TYK_VCS_TYPE\" \"$TYK_VCS_REPOSITORY\" \"$TYK_VCS_REVISION\" \"$ANTHROPIC_CUSTOM_HEADERS\""}
		}},
		"powershell": {"pwsh", func(lines string) []string {
			return []string{"-NoProfile", "-Command", lines + "\n[Console]::Out.Write((@($env:TYK_VCS_TYPE, $env:TYK_VCS_REPOSITORY, $env:TYK_VCS_REVISION, $env:ANTHROPIC_CUSTOM_HEADERS) -join [char]1) + [char]1)"}
		}},
	}
	for shell, s := range shells {
		t.Run(shell, func(t *testing.T) {
			if _, err := exec.LookPath(s.program); err != nil {
				t.Skip(s.program + " is not installed")
			}
			for _, c := range []struct {
				dir, before string
				want        vcsref.Reference
				headers     string
			}{
				{checkout(t, "https://user:secret-token@git.example.com/org/repo.git"), mine, testReference, kept + "\n"},
				{checkout(t, "git@git.example.com:org/repo.git"), "", testReference, ""},
				{checkout(t, "/srv/repo"), mine, vcsref.Reference{}, kept},
				{t.TempDir(), "", vcsref.Reference{}, ""},
			} {
				t.Chdir(c.dir)
				var out, errOut bytes.Buffer
				a := &app{stdout: &out, stderr: &errOut, getenv: func(name string) string {
					assert.Equal(t, customHeaders, name)
					return c.before
				}}
				require.Equal(t, 0, run(t.Context(), a, []string{"vcs", "--shell", shell}), errOut.String())
				assert.NotContains(t, out.String()+errOut.String(), "secret-token")

				cmd := exec.Command(s.program, s.args(out.String())...)
				cmd.Env = append(os.Environ(), "TYK_VCS_TYPE=old", "TYK_VCS_REPOSITORY=old", "TYK_VCS_REVISION=old", customHeaders+"="+c.before)
				got, err := cmd.Output()
				require.NoError(t, err, out.String())
				values := strings.Split(string(got), "\x01")
				require.Len(t, values, 5)
				assert.Equal(t, []string{c.want.Type, c.want.Repository, c.want.Revision}, values[:3])

				h := http.Header{}
				rest := ""
				for line := range strings.Lines(values[3]) {
					if name, value, _ := strings.Cut(line, ":"); strings.HasPrefix(name, "X-Tyk-") {
						h.Add(name, strings.TrimSpace(value))
					} else {
						rest += line
					}
				}
				assert.Equal(t, c.headers, rest)
				ref, invalid := vcsref.FromHeader(h)
				assert.Empty(t, invalid)
				assert.Equal(t, c.want, ref)
			}
		})
	}
	assert.Equal(t, "powershell", usualShell("windows"))
	assert.Equal(t, "posix", usualShell("darwin"))
	code, out, errOut := newHookFixture(t).run("", "vcs", "--shell", "fish")
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "posix or powershell")
}

// PowerShell sets what the value is, whatever is in it, and runs nothing of it. The
// lines need no code page.
func TestPowerShellLine(t *testing.T) {
	values := []string{
		"X-Note: Z\u00fcrich", "\u00fc", "a\u00fc", "\u00fcb", "\u00fc\u00fc'\u00fc", "\u65e5\u672c \U0001f600!", "\u00a0\u2028\u2029\u0085\ufeff\u200b",
		"a\nb", "a\r\nb\r", "\n", "\t\x01\x1b[0m\x7f", "'", "''", "a'b''c'", "it's $HOME ${HOME} $(exit 7) $env:PATH `n ` \"x\" \\ # | ; & @{} %20",
		"'; exit 7; '", "' + (exit 7) + '", "'\n; exit 7 #", "\n'@\nexit 7\n@'", "$", "`", "\\'", "--% ' ; exit 7",
		strings.Repeat("long ' \u00fc $x ", 500),
	}
	for _, quote := range "'\"\u2018\u2019\u201a\u201b\u201c\u201d\u201e\u2032\uff07\u00b4" {
		q := string(quote)
		values = append(values, q, "a"+q, q+"; exit 7; "+q, q+q+"; exit 7 #", "\u00fc"+q+"; exit 7; "+q+"\n")
	}
	var script, want strings.Builder
	for _, v := range values {
		line := powerShellLine("TYK_TEST", v)
		for _, c := range []byte(line) {
			require.True(t, c >= ' ' && c <= '~', "%q", line)
		}
		file := filepath.Join(t.TempDir(), "line.txt")
		require.NoError(t, os.WriteFile(file, []byte(line+"\n"), 0o600))
		fmt.Fprintf(&script, "Get-Content '%s' | Out-String | Invoke-Expression\n[Console]::Out.WriteLine(([int[]][char[]]$env:TYK_TEST) -join ' ')\n", file)
		var codes []string
		for _, c := range utf16.Encode([]rune(v)) {
			codes = append(codes, strconv.Itoa(int(c)))
		}
		want.WriteString(strings.Join(codes, " ") + "\n")
	}
	if _, err := exec.LookPath("pwsh"); err != nil {
		t.Skip("pwsh is not installed")
	}
	file := filepath.Join(t.TempDir(), "all.ps1")
	require.NoError(t, os.WriteFile(file, []byte("$ErrorActionPreference = 'Stop'\n"+script.String()), 0o600))
	got, err := exec.Command("pwsh", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", file).CombinedOutput()
	require.NoError(t, err, "%s", got)
	assert.Equal(t, want.String(), strings.ReplaceAll(string(got), "\r\n", "\n"))
}

func startEvent(t *testing.T, dir string) string {
	raw, err := json.Marshal(map[string]any{"hook_event_name": "SessionStart", "session_id": "-s 1", "cwd": dir, "source": "startup"})
	require.NoError(t, err)
	return string(raw)
}

// TestVCS_Report: the start of a session has its working copy reported in the
// background, by the hook for tool rules or by one of its own.
func TestVCS_Report(t *testing.T) {
	dir := checkout(t, "https://user:secret-token@git.example.com/org/repo")
	for name, args := range map[string]func(f *hookFixture) []string{
		"tool rules": func(f *hookFixture) []string { f.seed(); return []string{"hook", "codex"} },
		"own hook": func(f *hookFixture) []string {
			return []string{"vcs", "--report", "--agent", "codex", "--studio", f.studio.URL}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newHookFixture(t)
			line := args(f)
			f.signIn()
			f.started = nil
			code, out, errOut := f.run(startEvent(t, dir), line...)
			assert.Equal(t, 0, code)
			assert.Empty(t, out+errOut)
			var send []string
			for _, s := range f.started {
				if s[0] == "vcs" {
					send = s
				}
			}
			require.NotNil(t, send, f.started)
			assert.Empty(t, f.reports, "nothing is sent while the session waits")

			f.reportStatus = []int{503, 429, 204}
			code, out, errOut = f.run("", send...)
			assert.Equal(t, 0, code, errOut)
			assert.Empty(t, out+errOut)
			require.Len(t, f.reports, 3)
			assert.JSONEq(t, `{"session_id":"-s 1","type":"git","repository":"https://git.example.com/org/repo","revision":"`+testHash+`"}`, f.reports[2])
			assert.Equal(t, []time.Duration{5 * time.Second, 40 * time.Second}, f.waited[len(f.waited)-2:], "as long as Studio says")

			for status, tries := range map[int]int{200: 1, 400: 1, 402: 1, 404: 1, 413: 1, 503: 3} {
				f.reports, f.reportStatus = nil, []int{status}
				code, _, errOut = f.run("", send...)
				assert.Equal(t, 1, code)
				assert.Len(t, f.reports, tries, status)
				assert.NotContains(t, errOut, "secret-token")
			}
		})
	}
}

// TestVCS_ReportOfAnotherLogin: when somebody else signs in on the same account of
// the machine, the report of the earlier user's session is not sent as theirs.
func TestVCS_ReportOfAnotherLogin(t *testing.T) {
	dir := checkout(t, "https://git.example.com/org/repo")
	start := func(t *testing.T) (*hookFixture, []string) {
		f := newHookFixture(t)
		f.seed()
		f.signIn()
		f.started = nil
		f.run(startEvent(t, dir), "hook", "codex")
		i := slices.IndexFunc(f.started, func(s []string) bool { return s[0] == "vcs" })
		require.GreaterOrEqual(t, i, 0, f.started)
		return f, f.started[i]
	}
	t.Run("before the first try", func(t *testing.T) {
		f, send := start(t)
		f.signInAs("bob")
		code, _, errOut := f.run("", send...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, login.ErrOtherLogin.Error())
		assert.Empty(t, f.reportedBy)
	})
	t.Run("between two tries", func(t *testing.T) {
		f, send := start(t)
		f.reportStatus = []int{503}
		waits := 0
		f.waiting = func(time.Duration) error {
			if waits++; waits == 1 {
				f.waiting = nil
				f.signInAs("bob")
			}
			return nil
		}
		code, _, errOut := f.run("", send...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, login.ErrOtherLogin.Error())
		assert.Equal(t, []string{"ann"}, f.reportedBy, "and it is not tried again")
	})
	t.Run("signed out", func(t *testing.T) {
		f, send := start(t)
		code, _, errOut := f.run("", "logout", "--agent", "codex", "--studio", f.studio.URL)
		require.Equal(t, 0, code, errOut)
		code, _, _ = f.run("", send...)
		assert.Equal(t, 1, code)
		assert.Empty(t, f.reportedBy)
	})
}

// TestVCS_ReportOnlyAtTheStart: a tool call has no report, signed in or not.
func TestVCS_ReportOnlyAtTheStart(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	for range 2 {
		f.started = nil
		f.calls("ls")
		for _, s := range f.started {
			assert.NotEqual(t, "vcs", s[0])
		}
		f.signIn()
	}
}

// TestVCS_NoWorkingCopy: the report says so, because the session can have had one.
func TestVCS_NoWorkingCopy(t *testing.T) {
	f := newHookFixture(t)
	f.signIn()
	for _, dir := range []string{t.TempDir(), "relative", filepath.Join(t.TempDir(), "gone")} {
		f.reports = nil
		code, _, errOut := f.run("", "vcs", "--send", "--agent=codex", "--studio="+f.studio.URL, "--session=s", "--dir="+dir)
		assert.Equal(t, 0, code, errOut)
		assert.Equal(t, []string{`{"session_id":"s","type":"unknown","repository":""}`}, f.reports)
	}
}

// TestVCS_NotReported: only the start of a session is, and nothing that goes
// wrong ends with the exit code that denies.
func TestVCS_NotReported(t *testing.T) {
	f := newHookFixture(t)
	f.seed()
	f.run(startEvent(t, "/w"), "hook", "codex")
	for _, s := range f.started {
		assert.NotEqual(t, "vcs", s[0], "not signed in")
	}
	f.started = nil
	good := []string{"vcs", "--report", "--agent", "codex", "--studio", f.studio.URL}
	long, _ := json.Marshal(map[string]string{"hook_event_name": "SessionStart", "session_id": strings.Repeat("s", maxSession+1), "cwd": "/w"})
	for _, event := range []string{string(long), `{"hook_event_name":"SessionStart","cwd":"/w"}`, `{"hook_event_name":"SessionStart","session_id":"s"}`} {
		code, out, _ := f.run(event, good...)
		assert.Equal(t, 0, code)
		assert.Empty(t, out)
	}
	for _, c := range []struct {
		event string
		args  []string
	}{
		{"", good}, {"{}", good}, {`{"hook_event_name":"PreToolUse","session_id":"s","cwd":"/w","tool_name":"Bash","tool_input":{"command":"x"}}`, good},
		{sessionStart, []string{"vcs", "--report"}}, {sessionStart, []string{"vcs", "--report", "--agent", "opencode", "--studio", f.studio.URL}},
		{sessionStart, []string{"vcs", "--nothing", "--report"}}, {sessionStart, append(good, "more")},
	} {
		code, out, errOut := f.run(c.event, c.args...)
		assert.Equal(t, hook.ExitFailed, code, c.args)
		assert.Empty(t, out)
		assert.NotEmpty(t, errOut)
	}
	assert.Empty(t, f.started)
	code, _, _ := f.run("", "vcs", "--report", "-h")
	assert.Equal(t, 0, code)
	code, _, _ = f.run("", "vcs", "--send")
	assert.Equal(t, 1, code)
}
