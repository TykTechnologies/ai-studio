// Command tyk-ai signs a coding agent in to Tyk AI Studio and hands it a
// valid token, as the credential helper of agents that take one (Claude Code's
// apiKeyHelper, Codex's and OpenCode's auth command). It also gets Claude Code
// its policy, as its policy helper (policyHelperName), and applies the tool
// rules of a policy as an agent's hook (package hook). It can tell which
// repository an agent works on (package workcopy).
//
// Only a command's result goes to standard output: everything else, such as
// how to sign in, goes to standard error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
)

// Version is set at build time (-X main.Version).
var Version = "dev"

// app is what the commands work with; tests replace its parts.
type app struct {
	stdout, stderr io.Writer
	getenv         func(string) string
	stdin          io.Reader
	logins         *login.Manager

	// started is when the program did.
	started time.Time
	// seedPath is where the seed file for an agent type is.
	seedPath func(agentType string) string
	// background starts tyk-ai with other arguments, to run on when this one
	// has ended.
	background func(args ...string) error
	// wait replaces waiting, in tests.
	wait func(context.Context, time.Duration) error
}

type command struct {
	name, summary string
	run           func(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error
}

func commands() []command {
	return []command{
		{"login", "sign an agent in to AI Studio", runLogin},
		{"token", "print a valid access token", runToken},
		{"setup", "set up Claude Code or Codex for a project", runSetup},
		{"policy", "print Claude Code's policy, as its policy helper", runPolicy},
		{"hook", "decide about a tool call of an agent, as its hook", runHook},
		{"vcs", "tell which repository an agent works on", runVCS},
		{"logout", "sign an agent out", runLogout},
		{"version", "print the version", runVersion},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	a := &app{stdout: os.Stdout, stderr: os.Stderr, stdin: os.Stdin, getenv: os.Getenv, started: time.Now(), background: background,
		seedPath: func(agentType string) string { return toolrule.SeedPath(runtime.GOOS, agentType) }}
	dir, err := userdir.Default()
	if err != nil {
		os.Exit(cannotStart(os.Args[1:], err, a.stdout, a.stderr))
	}
	a.logins = &login.Manager{Dir: dir, System: secret.System(), HTTP: httpx.New(), Now: time.Now,
		Message:     func(s string) { fmt.Fprintln(a.stderr, s) },
		OpenBrowser: openBrowser}
	exe, err := os.Executable()
	if err == nil {
		exe, err = filepath.EvalSymlinks(exe)
	}
	if isPolicyHelper(os.Args[0]) || isPolicyHelper(exe) {
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: it cannot find its own path: %v\n", policyHelperName, err)
			os.Exit(1)
		}
		os.Exit(runPolicyHelper(ctx, a, exe, os.Args[1:]))
	}
	os.Exit(run(ctx, a, os.Args[1:]))
}

// run runs one command line and returns the exit code.
func run(ctx context.Context, a *app, args []string) int {
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(a.stderr)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	if args[0] == "--version" || args[0] == "-version" {
		args = append([]string{"version"}, args[1:]...)
	}
	for _, c := range commands() {
		if c.name != args[0] {
			continue
		}
		fs := flag.NewFlagSet("tyk-ai "+c.name, flag.ContinueOnError)
		fs.SetOutput(a.stderr)
		err := c.run(ctx, a, fs, args[1:])
		var exit exitCode
		switch {
		case errors.As(err, &exit):
			return int(exit)
		case err == nil, errors.Is(err, flag.ErrHelp):
			return 0
		case errors.Is(err, errUsage):
			return 2 // the flag package has said why
		}
		fmt.Fprintln(a.stderr, "tyk-ai:", err)
		return 1
	}
	fmt.Fprintf(a.stderr, "tyk-ai: unknown command %q\n\n", args[0])
	usage(a.stderr)
	return 2
}

func usage(w io.Writer) {
	fmt.Fprintln(w, "Usage: tyk-ai <command> [flags]")
	fmt.Fprintln(w)
	for _, c := range commands() {
		fmt.Fprintf(w, "  %-8s %s\n", c.name, c.summary)
	}
	fmt.Fprintln(w, "\nRun tyk-ai <command> -h for its flags.")
}

// exitCode is the error of a command that has said all that there is to say.
type exitCode int

func (e exitCode) Error() string { return "exit code " + strconv.Itoa(int(e)) }

var errUsage = errors.New("usage")

func parse(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return nil
}

func target(fs *flag.FlagSet, args []string) (cliflags.Target, error) {
	f := cliflags.Register(fs)
	if err := parse(fs, args); err != nil {
		return cliflags.Target{}, err
	}
	return f.Target()
}

func runLogin(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	browser := fs.Bool("browser", false, "sign in with a browser on this machine instead of a code")
	inFile := fs.Bool("in-file", false, "keep the sign-in in a file, not in the system's keychain; programs you run can read it")
	t, err := target(fs, args)
	if err != nil {
		return err
	}
	if t.Studio == "" {
		return errors.New("--studio is needed to sign in, such as --studio https://studio.example.com")
	}
	a.logins.InFile = *inFile
	signIn := a.logins.LoginDevice
	if *browser {
		signIn = a.logins.LoginBrowser
	}
	if err := signIn(ctx, t); err != nil {
		return err
	}
	fmt.Fprintf(a.stderr, "Signed in %s to %s.\n", t.Agent, t.Studio)
	a.syncRules(t)
	return nil
}

func runToken(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	t, err := target(fs, args)
	if err != nil {
		return err
	}
	// Claude Code keeps what its helper prints this long.
	var atLeast time.Duration
	if ms, err := strconv.ParseInt(a.getenv("CLAUDE_CODE_API_KEY_HELPER_TTL_MS"), 10, 32); err == nil && ms > 0 {
		atLeast = time.Duration(ms) * time.Millisecond
	}
	token, err := a.logins.Token(ctx, t, atLeast)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(a.stdout, token)
	return err
}

func runLogout(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	t, err := target(fs, args)
	if err != nil {
		return err
	}
	t, err = a.logins.Logout(ctx, t)
	if dropErr := a.dropRules(t); err != nil || dropErr != nil {
		return errors.Join(err, dropErr)
	}
	fmt.Fprintf(a.stderr, "Signed %s out of %s.\n", t.Agent, t.Studio)
	return nil
}

func runVersion(_ context.Context, a *app, fs *flag.FlagSet, args []string) error {
	if err := parse(fs, args); err != nil {
		return err
	}
	_, err := fmt.Fprintln(a.stdout, Version)
	return err
}

// openBrowser opens a sign-in page. Its URL holds no secret: a state and a
// PKCE challenge.
func openBrowser(page string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", page)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", page)
	default:
		cmd = exec.Command("xdg-open", page)
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
