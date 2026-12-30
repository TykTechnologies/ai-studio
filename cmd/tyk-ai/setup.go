package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/cliflags"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/settings"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// harness is an agent that setup can write the settings of.
type harness struct {
	agent string
	// file is the settings file as Studio names it. dirEnv is the variable
	// that puts its directory elsewhere.
	file, dirEnv string
	format       settings.Format
	// override are variables that the agent uses instead of its sign-in.
	override []string
}

var harnesses = []harness{
	{
		// https://code.claude.com/docs/en/authentication#authentication-precedence
		agent: "claude-code", file: "~/.claude/settings.json", dirEnv: "CLAUDE_CONFIG_DIR", format: settings.JSON,
		override: []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_API_KEY"},
	},
	{
		agent: "codex", file: "~/.codex/config.toml", dirEnv: "CODEX_HOME",
		format: settings.TOML(func(path []string) bool { return slices.Equal(path, []string{"model_providers", "tyk"}) }),
	},
}

// setupAnswer is what Studio answers (services.AgentSetup).
type setupAnswer struct {
	// Project is the budget code of the project that the sign-in is for.
	Project     string `json:"project"`
	Unavailable string `json:"unavailable"`
	Providers   []struct {
		ID   uint   `json:"id"`
		Name string `json:"name"`
	} `json:"providers"`
	ProviderID uint `json:"provider_id"`
	Policy     *struct {
		PackID      string   `json:"pack_id"`
		PackVersion string   `json:"pack_version"`
		Locked      []string `json:"locked"`
	} `json:"policy"`
	Files []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"files"`
	KeyEnv   string `json:"key_env"`
	Notice   string `json:"notice"`
	Warnings []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"warnings"`
}

// runSetup writes an agent's settings for a project into the user's own
// settings file. It never writes a key.
func runSetup(ctx context.Context, a *app, fs *flag.FlagSet, args []string) error {
	f := cliflags.Register(fs)
	project := fs.String("project", "", "the budget code of the project to set up; without it, the one that you signed in for")
	provider := fs.String("provider", "", "the model provider to use, by name or ID, if the project has several")
	browser := fs.Bool("browser", false, "sign in with a browser on this machine instead of a code")
	inFile := fs.Bool("in-file", false, "if it has to sign in, keep the sign-in in a file, not in the system's keychain; programs you run can read it")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: tyk-ai setup <agent> --studio <url> [flags]")
		fs.PrintDefaults()
	}
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if err := fs.Set("agent", args[0]); err != nil {
			return err
		}
		args = args[1:]
	}
	if err := parse(fs, args); err != nil {
		return err
	}
	agent := fs.Lookup("agent").Value.String()
	i := slices.IndexFunc(harnesses, func(h harness) bool { return h.agent == agent })
	if i < 0 {
		return errors.New("name the agent to set up: tyk-ai setup claude-code or tyk-ai setup codex")
	}
	h := harnesses[i]
	t, err := f.Target()
	if err != nil {
		return err
	}

	current, _, err := a.logins.Login(t)
	if errors.Is(err, login.ErrNotLoggedIn) && t.Studio == "" {
		return errors.New("--studio is needed to sign in, such as --studio https://studio.example.com")
	}
	if err == nil {
		t = current
	}
	a.logins.InFile = *inFile
	a.logins.InFileCommand = t.Command("setup")
	for _, f := range []struct{ name, value string }{{"project", *project}, {"provider", *provider}} {
		if f.value != "" {
			a.logins.InFileCommand += " --" + f.name + ` "` + f.value + `"`
		}
	}
	if *browser {
		a.logins.InFileCommand += " --browser"
	}
	a.logins.InFileCommand += " --in-file"
	if err == nil {
		_, err = a.logins.Token(ctx, t, 0)
	}
	noStore := errors.Is(err, login.ErrUnreadable) || errors.Is(err, secret.ErrLocked)
	if errors.Is(err, login.ErrNotLoggedIn) || errors.Is(err, login.ErrLoginEnded) || noStore && *inFile {
		signIn := a.logins.LoginDevice
		if *browser {
			signIn = a.logins.LoginBrowser
		}
		err = signIn(ctx, t)
	} else if errors.Is(err, login.ErrUnreadable) {
		err = fmt.Errorf("%w. To sign in again and keep that in a file, run: %s", err, a.logins.InFileCommand)
	}
	if err != nil {
		return err
	}

	s, err := a.fetchSetup(ctx, t, *project, *provider)
	if err != nil {
		return err
	}
	if len(s.Files) != 1 || s.Files[0].Path != h.file {
		return errors.New("AI Studio sent settings that this version of tyk-ai cannot write; update tyk-ai")
	}
	path, err := h.path(a.getenv)
	if err != nil {
		return err
	}
	written, backup, err := a.writeSettings(h, path, []byte(s.Files[0].Content))
	if err != nil {
		return err
	}
	say := func(format string, args ...any) { fmt.Fprintf(a.stderr, format+"\n", args...) }
	say("Set up %s for the project %s.", h.agent, oneLine(s.Project))
	switch {
	case !written:
		say("%s already has these settings.", path)
	case backup != "":
		say("The settings are in %s. The file as it was is in %s.", path, backup)
	default:
		say("The settings are in %s.", path)
	}
	if s.Policy != nil {
		locked := ""
		if len(s.Policy.Locked) > 0 {
			locked = " Do not change: " + oneLine(strings.Join(s.Policy.Locked, ", ")) + "."
		}
		say("They follow your organization's policy %s, version %s.%s", oneLine(s.Policy.PackID), oneLine(s.Policy.PackVersion), locked)
	}
	for _, w := range s.Warnings {
		if w.Code == "requires" || w.Code == "recommended" || w.Code == "not_enforced" || w.Code == "exposes" || w.Code == "may_fail" { // others say what a policy cannot do here
			say("Note: %s", oneLine(w.Message))
		}
	}
	if s.KeyEnv != "" {
		say("Next: set the environment variable %s to your key. It is not written anywhere here.", oneLine(s.KeyEnv))
	} else {
		for _, name := range h.override {
			if a.getenv(name) != "" {
				say("Warning: %s is set, and %s uses it instead of the sign-in. Unset it.", name, h.agent)
			}
			if setsEnv(path, name) {
				say("Warning: %s sets %s under env, and %s uses it instead of the sign-in. Remove it there.", path, name, h.agent)
			}
		}
	}
	say("Warning: %s", oneLine(s.Notice))
	return nil
}

// setsEnv reports whether the JSON settings file at path sets the variable.
func setsEnv(path, name string) bool {
	var s struct {
		Env map[string]any `json:"env"`
	}
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return false
	}
	v := s.Env[name]
	return v != nil && v != ""
}

// fetchSetup asks Studio for the setup, with the provider the user named. It
// is an error if the sign-in is not for project, unless that is "".
func (a *app) fetchSetup(ctx context.Context, t cliflags.Target, project, provider string) (*setupAnswer, error) {
	get := func(query string) (*setupAnswer, error) {
		res, err := a.get(ctx, t, "/setup"+query, "", httpx.Timeout, httpx.Timeout)
		if err != nil {
			return nil, err
		}
		var s setupAnswer
		if json.Unmarshal(res.body, &s) != nil || s.Notice == "" {
			return nil, fmt.Errorf("%w: %d, but no setup; check the address of AI Studio", login.ErrUnexpected, res.status)
		}
		if project != "" && !strings.EqualFold(project, s.Project) { // as models.BudgetCodeKey
			return nil, fmt.Errorf("nothing was changed: you are signed in for the project %s, not %s. Sign in again, choose %[2]s, and then repeat this command. To sign in, run: %[3]s",
				oneLine(s.Project), oneLine(project), t.Command("login"))
		}
		return &s, nil
	}
	s, err := get("")
	if err != nil {
		return nil, err
	}
	if provider != "" {
		names := []string{}
		id := uint(0)
		for _, p := range s.Providers {
			names = append(names, oneLine(p.Name))
			if strings.EqualFold(p.Name, provider) || strconv.FormatUint(uint64(p.ID), 10) == provider {
				id = p.ID
			}
		}
		switch {
		case len(names) == 0 && s.Unavailable == "":
			return nil, errors.New("the policy sets the address of the gateway, so there is no provider to choose; leave --provider out")
		case len(names) > 0 && id == 0:
			return nil, fmt.Errorf("there is no provider %q; use one of: %s", provider, strings.Join(names, ", "))
		case id != 0 && id != s.ProviderID:
			if s, err = get("?" + url.Values{"provider_id": {strconv.FormatUint(uint64(id), 10)}}.Encode()); err != nil {
				return nil, err
			}
		}
	}
	if s.Unavailable != "" {
		return nil, errors.New(oneLine(s.Unavailable))
	}
	if len(s.Files) == 0 && len(s.Providers) > 1 {
		names := make([]string, len(s.Providers))
		for i, p := range s.Providers {
			names[i] = oneLine(p.Name)
		}
		return nil, fmt.Errorf("the project has several model providers; add --provider with one of: %s", strings.Join(names, ", "))
	}
	return s, nil
}

// path is where the settings file is on this machine.
func (h harness) path(getenv func(string) string) (string, error) {
	if dir := getenv(h.dirEnv); dir != "" {
		return filepath.Abs(filepath.Join(dir, filepath.Base(h.file)))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, filepath.FromSlash(strings.TrimPrefix(h.file, "~/"))), nil
}

// writeSettings adds ours to the settings file at path, and returns whether
// that changed it and where its old content is.
func (a *app) writeSettings(h harness, path string, ours []byte) (written bool, backup string, err error) {
	// A link stays, and the file it leads to is changed.
	target, mode := path, fs.FileMode(0o600)
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if target, err = filepath.EvalSymlinks(path); err != nil {
			return false, "", err
		}
		info, err := os.Stat(target)
		if err != nil {
			return false, "", err
		}
		mode = info.Mode().Perm()
	case errors.Is(err, fs.ErrNotExist):
		if _, err := os.Lstat(path); err == nil {
			return false, "", fmt.Errorf("%s is a link to a file that does not exist", path)
		}
	default:
		return false, "", err
	}
	exists := err == nil

	record := a.logins.Dir.Setup(h.agent, target)
	added, err := readRecord(record)
	if err != nil {
		return false, "", err
	}
	out, addedNow, err := h.format.Update(data, ours, added)
	if errors.Is(err, settings.ErrNotParsed) {
		return false, "", fmt.Errorf("%s was not changed: %w. Correct it and run the command again", path, err)
	}
	if err != nil {
		return false, "", fmt.Errorf("%s was not changed: %w. Add these settings to it yourself:\n\n%s", path, err, printable(string(ours)))
	}
	b, err := json.Marshal(addedNow)
	if err != nil {
		return false, "", err
	}
	if string(out) != string(data) {
		if exists {
			// Replacing the file would get around this.
			f, err := os.OpenFile(target, os.O_WRONLY, 0)
			if err != nil {
				return false, "", fmt.Errorf("%s was not changed: %w", path, err)
			}
			_ = f.Close()
			backup = path + ".backup-" + a.logins.Now().UTC().Format("20060102T150405.000Z")
			if err := userdir.WriteFile(backup, data); err != nil {
				return false, "", fmt.Errorf("%s was not changed, because it could not be backed up: %w", path, err)
			}
		}
		if err := userdir.WriteFileMode(target, out, mode); err != nil {
			return false, "", fmt.Errorf("%s was not changed: %w", path, err)
		}
		written = true
	}
	if err := userdir.WriteFile(record, b); err != nil {
		a.logins.Message(fmt.Sprintf("Warning: it could not be noted what was added (%v), so a later setup does not remove it.", err))
	}
	return written, backup, nil
}

// readRecord returns what the last setup added to a settings file.
func readRecord(path string) (settings.Table, error) {
	b, err := userdir.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t, err := settings.ParseAdded(b)
	if err != nil {
		return nil, fmt.Errorf("%s is damaged; delete it and run the command again: %w", path, err)
	}
	return t, nil
}
