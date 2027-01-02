package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/hook"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/workcopy"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/pkg/vcsref"
)

const (
	// detectTime is how long finding the working copy may take, and reportTime
	// all of a report, with the pauses between its tries.
	detectTime = 10 * time.Second
	reportTime = 3 * time.Minute
	// maxSession is longer than any client's id of a session.
	maxSession = 200
)

// reportPauses are those after a report that Studio did not take.
var reportPauses = []time.Duration{5 * time.Second, 30 * time.Second}

const customHeaders = "ANTHROPIC_CUSTOM_HEADERS"

// vcsVariables are the variables for the headers of a reference.
var vcsVariables = []struct{ header, name string }{
	{authidentity.HeaderVCSType, "TYK_VCS_TYPE"},
	{authidentity.HeaderVCSRepository, "TYK_VCS_REPOSITORY"},
	{authidentity.HeaderVCSRevision, "TYK_VCS_REVISION"},
}

// runVCS tells which repository an agent works on: as variables for its shell,
// or in a report to Studio.
func runVCS(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	shell := fs.String("shell", "", "the shell that the lines are for: posix or powershell (default: the usual one of this system)")
	report := fs.Bool("report", false, "as an agent's hook for the start of a session, report the working copy to AI Studio")
	send := fs.Bool("send", false, "send the report now; --report starts this in the background")
	session := fs.String("session", "", "with --send: the agent's id of the session")
	dir := fs.String("dir", "", "with --send: the folder that the agent works in")
	as := fs.String("login", "", "with --send: the sign-in that the session started with (default: the one there is now)")
	f := cliflags.Register(fs)
	fs.Usage = func() {
		fmt.Fprintf(fs.Output(), "Usage: tyk-ai vcs [flags]\n\nIt prints lines that set variables with the repository and revision of the current folder. "+
			"Run them before you start the agent there:\n\n  eval \"$(tyk-ai vcs)\"\n  tyk-ai vcs | Out-String | Invoke-Expression    (PowerShell)\n\n"+
			"Claude Code sends the headers in %s; headers that are in it already stay, and are printed too. The same variable in its settings files wins over the shell. For Codex, name the TYK_VCS_ variables in env_http_headers.\n\n", customHeaders)
		fs.PrintDefaults()
	}
	err := parse(fs, args)
	if *report || slices.Contains(args, "--report") { // also after a flag that is wrong
		// Clients take the exit code 2 for a decision, and show others as an
		// error. A session does not need its report.
		if err == nil {
			err = a.startReport(f)
		}
		if err != nil && !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(a.stderr, "tyk-ai: the working copy is not reported:", err)
			return exitCode(hook.ExitFailed)
		}
		return err
	}
	if err != nil {
		return err
	}
	if *send {
		t, err := f.Target()
		if err != nil {
			return err
		}
		return a.sendReport(ctx, t, *as, *session, *dir)
	}

	write := map[string]func(name, value string) string{"posix": posixLine, "powershell": powerShellLine}[cmp.Or(*shell, usualShell(runtime.GOOS))]
	if write == nil {
		return fmt.Errorf("unknown --shell %q; use posix or powershell", *shell)
	}
	at, err := os.Getwd()
	if err != nil {
		return errors.New("the current folder cannot be read")
	}
	ctx, cancel := context.WithTimeout(ctx, detectTime)
	defer cancel()
	for _, v := range variables(workcopy.Detect(ctx, at), a.getenv(customHeaders)) {
		if _, err := fmt.Fprintln(a.stdout, write(v[0], v[1])); err != nil {
			return err
		}
	}
	return nil
}

func usualShell(goos string) string {
	if goos == "windows" {
		return "powershell"
	}
	return "posix"
}

// variables returns names and values, "" for one that must not be set. headers is
// the current value of customHeaders, a header on each line.
func variables(ref vcsref.Reference, headers string) (out [][2]string) {
	if ref.Repository == "" {
		ref = vcsref.Reference{}
	}
	values := []string{ref.Type, ref.Repository, ref.Revision}
	var lines []string
	for line := range strings.Lines(headers) {
		line = strings.TrimSpace(line)
		name, _, _ := strings.Cut(line, ":")
		// Those of an earlier folder go.
		if line != "" && !slices.ContainsFunc(vcsVariables, func(v struct{ header, name string }) bool {
			return strings.EqualFold(v.header, strings.TrimSpace(name))
		}) {
			lines = append(lines, line)
		}
	}
	for i, v := range vcsVariables {
		out = append(out, [2]string{v.name, values[i]})
		if values[i] != "" {
			lines = append(lines, v.header+": "+values[i])
		}
	}
	return append(out, [2]string{customHeaders, strings.Join(lines, "\n")})
}

func posixLine(name, value string) string {
	if value == "" {
		return "unset " + name
	}
	return "export " + name + "='" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// powerShellLine returns a line of printable ASCII: PowerShell reads the output of
// a program in the console's code page. Every other character is written as its
// number, outside the quotes, so only ' can end a quoted part.
func powerShellLine(name, value string) string {
	if value == "" {
		return "Remove-Item Env:" + name + " -ErrorAction SilentlyContinue"
	}
	var b strings.Builder
	b.WriteString("$env:" + name + " = '")
	quoted := true
	for _, c := range utf16.Encode([]rune(value)) {
		plain := c >= ' ' && c <= '~'
		if plain && !quoted {
			b.WriteString(" + '")
		} else if !plain && quoted {
			b.WriteString("'")
		}
		quoted = plain
		switch {
		case !plain:
			fmt.Fprintf(&b, " + [char]%d", c)
		case c == '\'':
			b.WriteString("''")
		default:
			b.WriteByte(byte(c))
		}
	}
	if quoted {
		b.WriteString("'")
	}
	return b.String()
}

// startReport reads the event of a session's start and has its working copy
// reported in the background, so that the session does not wait for it.
func (a *app) startReport(f *cliflags.Flags) error {
	t, err := f.Target()
	if err != nil {
		return err
	}
	if !slices.Contains(hook.Agents, t.Agent) || t.Studio == "" {
		return fmt.Errorf("--report needs --studio and an --agent with hooks: %s", strings.Join(hook.Agents, ", "))
	}
	e, err := hook.ReadEvent(t.Agent, a.stdin, a.started.Add(hook.Budget))
	if err != nil {
		return err
	}
	if !e.SessionStart {
		return errors.New("this hook is for the start of a session only")
	}
	t, id, err := a.logins.Login(t)
	if errors.Is(err, login.ErrNotLoggedIn) {
		return nil
	} else if err != nil {
		return err
	}
	return a.reportWorkingCopy(t, id, e)
}

// reportWorkingCopy starts sendReport in the background for the login with this
// ID, if the event says all that it needs.
func (a *app) reportWorkingCopy(t cliflags.Target, id string, e *hook.Event) error {
	if e.Session == "" || len(e.Session) > maxSession || e.Cwd == "" {
		return nil
	}
	return a.background("vcs", "--send", "--agent="+t.Agent, "--studio="+t.Studio, "--login="+id, "--session="+e.Session, "--dir="+e.Cwd)
}

// sendReport tells Studio which working copy a session is in. One without a
// repository is reported too: it replaces an earlier report of the session. The
// session is that of the user who was signed in when it started, so nothing is
// sent once another sign-in has replaced the one with this ID.
func (a *app) sendReport(ctx context.Context, t cliflags.Target, id, session, dir string) error {
	if session == "" || dir == "" || t.Studio == "" {
		return errors.New("--send needs --session, --dir and --studio")
	}
	if id == "" {
		var err error
		if _, id, err = a.logins.Login(t); err != nil {
			return err
		}
	}
	a = a.as(id)
	ctx, cancel := context.WithTimeout(ctx, reportTime)
	defer cancel()
	detect, stop := context.WithTimeout(ctx, detectTime)
	ref := workcopy.Detect(detect, dir)
	late := detect.Err() != nil
	stop()
	if late {
		return errors.New("the working copy was not found in time")
	}
	raw, err := json.Marshal(struct {
		SessionID string `json:"session_id"`
		vcsref.Reference
	}{session, ref})
	if err != nil {
		return err
	}
	for i := 0; ; i++ {
		res, err := a.post(ctx, t, "/vcs-report", raw, httpx.Timeout, httpx.Timeout)
		if err == nil && res.status != http.StatusNoContent { // a page of something else, or of an older Studio
			return fmt.Errorf("%w: the report was not stored; check the address of AI Studio", login.ErrUnexpected)
		}
		if err == nil || !errors.Is(err, login.ErrUnavailable) || i == len(reportPauses) {
			return err
		}
		pause := reportPauses[i]
		var busy errBusy
		if errors.As(err, &busy) {
			pause = max(pause, busy.after)
		}
		if err := a.sleep(ctx, pause); err != nil {
			return err
		}
	}
}
