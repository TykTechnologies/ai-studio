package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
)

func setupBody(t *testing.T, over map[string]any) string {
	t.Helper()
	s := map[string]any{
		"project":   "ALPHA",
		"providers": []any{map[string]any{"id": 1, "name": "Main"}}, "provider_id": 1,
		"files":    []any{map[string]any{"path": "~/.claude/settings.json", "content": `{"apiKeyHelper":"tyk-ai token","env":{"ANTHROPIC_BASE_URL":"https://gw/main"}}`}},
		"notice":   "This setup is not enforced. Mind claude -p.",
		"warnings": []any{map[string]any{"code": "requires", "message": "Sign-in needs a Microgateway address."}, map[string]any{"code": "partial", "message": "For administrators."}},
	}
	for k, v := range over {
		s[k] = v
	}
	b, err := json.Marshal(s)
	require.NoError(t, err)
	return string(b)
}

// newSetupFixture has a project with one provider, and a home of its own.
func newSetupFixture(t *testing.T) (f *policyFixture, home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	f = newPolicyFixture(t)
	f.env = map[string]string{}
	f.setup = map[string]string{"/x/claude-code/setup?": setupBody(t, nil)}
	return f, home
}

func (f *policyFixture) sets(args ...string) string {
	f.t.Helper()
	code, out, errOut := f.run(append([]string{"setup", "claude-code"}, args...)...)
	require.Equal(f.t, 0, code, errOut)
	assert.Empty(f.t, out)
	return errOut
}

func (f *policyFixture) refuses(want string, args ...string) {
	f.t.Helper()
	code, out, errOut := f.run(append([]string{"setup"}, args...)...)
	assert.NotZero(f.t, code)
	assert.Empty(f.t, out)
	assert.Contains(f.t, errOut, want)
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func backups(t *testing.T, path string) []string {
	t.Helper()
	files, err := filepath.Glob(path + ".backup-*")
	require.NoError(t, err)
	return files
}

func TestSetup(t *testing.T) {
	f, home := newSetupFixture(t)
	path := filepath.Join(home, ".claude", "settings.json")
	f.refuses("--studio is needed", "claude-code")

	// It signs in first, and only when it has to.
	errOut := f.sets("--studio", f.studio.URL)
	assert.Contains(t, errOut, "BCDF-GHJK")
	assert.Contains(t, errOut, "The settings are in "+path+".\n")
	assert.Contains(t, errOut, "needs a Microgateway address")
	assert.NotContains(t, errOut, "For administrators")
	assert.True(t, strings.HasSuffix(errOut, "Warning: This setup is not enforced. Mind claude -p.\n"), errOut)
	assert.JSONEq(t, `{"apiKeyHelper":"tyk-ai token","env":{"ANTHROPIC_BASE_URL":"https://gw/main"}}`, read(t, path))
	first := read(t, path)

	errOut = f.sets()
	assert.NotContains(t, errOut, "BCDF-GHJK")
	assert.Contains(t, errOut, "already has these settings")
	assert.Equal(t, first, read(t, path))
	assert.Empty(t, backups(t, path))

	// The user's own settings stay, and so do the file's permissions.
	mine := `{"model":"mine","env":{"ANTHROPIC_BASE_URL":"https://old"}}`
	require.NoError(t, os.WriteFile(path, []byte(mine), 0o600))
	require.NoError(t, os.Chmod(path, 0o640))
	f.env["ANTHROPIC_API_KEY"] = "sk-secret"
	errOut = f.sets()
	assert.Contains(t, errOut, "ANTHROPIC_API_KEY is set")
	assert.NotContains(t, errOut, "sk-secret")
	assert.NotContains(t, errOut, "under env")
	assert.JSONEq(t, `{"model":"mine","apiKeyHelper":"tyk-ai token","env":{"ANTHROPIC_BASE_URL":"https://gw/main"}}`, read(t, path))
	saved := backups(t, path)
	require.Len(t, saved, 1)
	assert.Contains(t, errOut, saved[0])
	assert.Equal(t, mine, read(t, saved[0]))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o640), info.Mode().Perm())
	}

	delete(f.env, "ANTHROPIC_API_KEY")
	withKey := filepath.Join(t.TempDir(), "settings.json")
	f.env["CLAUDE_CONFIG_DIR"] = filepath.Dir(withKey)
	require.NoError(t, os.WriteFile(withKey, []byte(`{"env":{"ANTHROPIC_API_KEY":"sk-secret","ANTHROPIC_AUTH_TOKEN":""}}`), 0o600))
	errOut = f.sets()
	assert.Contains(t, errOut, withKey+" sets ANTHROPIC_API_KEY under env")
	assert.NotContains(t, errOut, "ANTHROPIC_AUTH_TOKEN")
	assert.NotContains(t, errOut, "sk-secret")
	f.env = map[string]string{}

	// A setup with a key of the user's: the sign-in helper goes again.
	f.setup["/x/claude-code/setup?"] = setupBody(t, map[string]any{"key_env": "ANTHROPIC_AUTH_TOKEN",
		"files":  []any{map[string]any{"path": "~/.claude/settings.json", "content": `{"env":{"ANTHROPIC_BASE_URL":"https://gw/other"}}`}},
		"policy": map[string]any{"pack_id": "eng", "pack_version": "3", "locked": []string{"models"}}})
	errOut = f.sets()
	assert.Contains(t, errOut, "set the environment variable ANTHROPIC_AUTH_TOKEN")
	assert.Contains(t, errOut, "policy eng, version 3. Do not change: models.")
	assert.NotContains(t, errOut, "ANTHROPIC_API_KEY is set")
	assert.JSONEq(t, `{"model":"mine","env":{"ANTHROPIC_BASE_URL":"https://gw/other"}}`, read(t, path))
}

// noStore is a keyring that does not work.
type noStore struct{ err error }

func (noStore) Name() string                                  { return "none" }
func (s noStore) Get(context.Context, string) (string, error) { return "", s.err }
func (s noStore) Set(context.Context, string, string) error   { return s.err }
func (s noStore) Delete(context.Context, string) error        { return s.err }

// workingStore is one that works.
type workingStore map[string]string

func (workingStore) Name() string { return "none" }
func (s workingStore) Get(_ context.Context, key string) (string, error) {
	if v, ok := s[key]; ok {
		return v, nil
	}
	return "", secret.ErrNotFound
}
func (s workingStore) Set(_ context.Context, key, v string) error { s[key] = v; return nil }
func (s workingStore) Delete(_ context.Context, key string) error { delete(s, key); return nil }

// Without a keyring that works setup stops before the user approves anything,
// and names the command that does without one.
func TestSetup_InFile(t *testing.T) {
	f, home := newSetupFixture(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	args := []string{"setup", "claude-code", "--studio", f.studio.URL, "--project", "alpha", "--provider", "Main"}
	command := `run: tyk-ai setup --agent claude-code --studio "` + f.studio.URL + `" --project "alpha" --provider "Main" --in-file` + "\n"
	stops := func(why string) {
		t.Helper()
		code, _, errOut := f.run(args...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, why)
		assert.True(t, strings.HasSuffix(errOut, command), errOut)
		assert.NotContains(t, errOut, "BCDF-GHJK")
		assert.NoFileExists(t, settings)
		files, err := filepath.Glob(filepath.Join(f.dir.Logins(), "*.secret"))
		require.NoError(t, err)
		assert.Empty(t, files)
	}
	f.store = noStore{errors.New("no D-Bus")}
	stops("the sign-in could not be saved (no D-Bus)")

	// The same with a sign-in from before in that keyring.
	f.store = workingStore{}
	f.signIn()
	f.store = noStore{errors.New("no D-Bus")}
	stops("could not read the saved token: no D-Bus")

	f.store = noStore{secret.ErrLocked}
	code, _, errOut := f.run(args...)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "the keyring is locked. Unlock it, or keep the sign-in in a file: tyk-ai setup --agent claude-code")

	// The command that it names.
	f.store = noStore{errors.New("no D-Bus")}
	code, _, errOut = f.run("setup", "--agent", "claude-code", "--studio", f.studio.URL, "--project", "alpha", "--provider", "Main", "--in-file")
	require.Zero(t, code, errOut)
	assert.Contains(t, errOut, "BCDF-GHJK")
	assert.Contains(t, errOut, "in a file that programs you run can read")
	assert.FileExists(t, settings)

	// Later commands need no flag, and there is no second sign-in.
	assert.NotContains(t, f.sets(), "BCDF-GHJK")
	assert.NotContains(t, f.sets("--in-file"), "BCDF-GHJK")
}

func TestSetup_Project(t *testing.T) {
	const url = "/x/claude-code/setup?"
	f, home := newSetupFixture(t)
	path := filepath.Join(home, ".claude", "settings.json")
	other := setupBody(t, map[string]any{"project": "BETA", "unavailable": "No provider fits.", "files": []any{}})

	// The wrong one chosen during the sign-in that setup starts.
	f.setup[url] = other
	args := []string{"claude-code", "--studio", f.studio.URL, "--project", "alpha"}
	code, _, errOut := f.run(append([]string{"setup"}, args...)...)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "BCDF-GHJK")
	assert.Contains(t, errOut, "signed in for the project BETA, not alpha")
	assert.NotContains(t, errOut, "No provider fits")

	// One from before.
	f.setup[url] = setupBody(t, map[string]any{"project": "BETA"})
	f.refuses("run: tyk-ai login --agent claude-code --studio \""+f.studio.URL+"\"\n", args...)
	f.setup[url] = setupBody(t, map[string]any{"project": ""})
	f.refuses("not alpha", args...)
	assert.NoDirExists(t, filepath.Dir(path))

	// Without --project, it is that of the sign-in.
	f.setup[url] = setupBody(t, map[string]any{"project": "BETA"})
	assert.Contains(t, f.sets(), "for the project BETA.\n")
	require.NoError(t, os.Remove(path))

	f.setup[url] = setupBody(t, nil)
	assert.Contains(t, f.sets("--project", "alpha"), "for the project ALPHA.\n")
	assert.FileExists(t, path)
}

func TestSetup_File(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs links and permissions")
	}
	f, home := newSetupFixture(t)
	f.signIn()
	dotfiles, dir := t.TempDir(), filepath.Join(home, "elsewhere")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	f.env["CLAUDE_CONFIG_DIR"] = dir
	path, real := filepath.Join(dir, "settings.json"), filepath.Join(dotfiles, "claude.json")

	require.NoError(t, os.Symlink(real, path))
	f.refuses("link to a file that does not exist", "claude-code")
	require.NoError(t, os.WriteFile(real, []byte(`{"model":"mine"}`), 0o644))
	f.sets()
	link, err := os.Readlink(path)
	require.NoError(t, err, "still a link")
	assert.Equal(t, real, link)
	assert.Contains(t, read(t, real), "https://gw/main")
	assert.Len(t, backups(t, path), 1)
	assert.Empty(t, backups(t, real), "no copy among the user's dotfiles")
	assert.NoDirExists(t, filepath.Join(home, ".claude"))

	for name, content := range map[string]string{"comment": "{\n// mine\n}", "cut off": `{"a":`, "a list": `[]`} {
		require.NoError(t, os.WriteFile(real, []byte(content), 0o644))
		f.refuses(path+" was not changed", "claude-code")
		assert.Equal(t, content, read(t, real), name)
	}
	if os.Getuid() != 0 {
		require.NoError(t, os.WriteFile(real, []byte(`{}`), 0o644))
		require.NoError(t, os.Chmod(real, 0o444))
		f.refuses("was not changed", "claude-code")
		assert.Equal(t, `{}`, read(t, real))
	}
}

func TestSetup_Codex(t *testing.T) {
	f, home := newSetupFixture(t)
	path := filepath.Join(home, ".codex", "config.toml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("# mine\nmodel = \"m\"\n"), 0o600))
	content := "model_provider = \"tyk\"\n\n[model_providers.tyk]\nbase_url = \"https://gw/v1\"\n"
	f.setup["/x/codex/setup?"] = setupBody(t, map[string]any{"files": []any{map[string]any{"path": "~/.codex/config.toml", "content": content}}})
	code, _, errOut := f.run("setup", "codex", "--studio", f.studio.URL)
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "# mine\nmodel = \"m\"\nmodel_provider = 'tyk'\n\n[model_providers.tyk]\nbase_url = 'https://gw/v1'\n", read(t, path))

	before := "model_providers = { a = { base_url = \"x\" } }\n"
	require.NoError(t, os.WriteFile(path, []byte(before), 0o600))
	f.refuses("Add these settings to it yourself:\n\n"+content, "codex")
	assert.Equal(t, before, read(t, path))

	// Nothing in it reaches the terminal's controls.
	f.setup["/x/codex/setup?"] = setupBody(t, map[string]any{"files": []any{map[string]any{"path": "~/.codex/config.toml", "content": "# a\u009bb\n" + content}}})
	f.refuses("yourself:\n\n# a b\n"+content, "codex")
}

func TestSetup_Provider(t *testing.T) {
	f, home := newSetupFixture(t)
	f.signIn()
	path := filepath.Join(home, ".claude", "settings.json")
	providers := []any{map[string]any{"id": 1, "name": "Main"}, map[string]any{"id": 2, "name": "Bedrock"}}
	f.setup["/x/claude-code/setup?"] = setupBody(t, map[string]any{"providers": providers, "provider_id": 0, "files": []any{}})
	f.setup["/x/claude-code/setup?provider_id=2"] = setupBody(t, map[string]any{"providers": providers, "provider_id": 2})
	f.refuses("add --provider with one of: Main, Bedrock", "claude-code")
	f.refuses(`no provider "nope"; use one of: Main, Bedrock`, "claude-code", "--provider", "nope")
	assert.NoFileExists(t, path)
	f.sets("--provider", "bedrock")
	f.sets("--provider", "2")
	assert.FileExists(t, path)
}

func TestSetup_Refused(t *testing.T) {
	f, home := newSetupFixture(t)
	f.signIn()
	const url = "/x/claude-code/setup?"
	for name, tc := range map[string]struct{ body, want string }{
		"unavailable":  {setupBody(t, map[string]any{"unavailable": "No provider fits.", "files": []any{}}), "No provider fits."},
		"another file": {setupBody(t, map[string]any{"files": []any{map[string]any{"path": "~/.bashrc", "content": "x"}}}), "update tyk-ai"},
		"no setup":     {`{"status":"ok"}`, "no setup"},
		"not settings": {setupBody(t, map[string]any{"files": []any{map[string]any{"path": "~/.claude/settings.json", "content": "x"}}}), "was not changed"},
	} {
		f.setup[url] = tc.body
		f.refuses(tc.want, "claude-code")
		assert.NoDirExists(t, filepath.Join(home, ".claude"), name)
	}
	delete(f.setup, url)
	f.refuses("Choose a project. To sign in, run: tyk-ai login --agent claude-code", "claude-code")
	f.refuses("name the agent", "opencode")
	f.refuses("name the agent", "--studio", f.studio.URL)
	f.refuses("unexpected argument", "claude-code", "codex")
	f.down = true
	f.refuses("unavailable", "claude-code")
}
