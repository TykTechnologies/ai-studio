package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/httpx"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/login"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/secret"
	"github.com/TykTechnologies/midsommar/v2/cmd/tyk-ai/internal/userdir"
)

// Only results go to standard output, and a failure exits non-zero.
func TestCommands(t *testing.T) {
	down := false
	studio := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if down {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"device_code": "d", "user_code": "BCDF-GHJK", "verification_uri": "http://127.0.0.1/oauth/device", "interval": 1,
			"access_token": "mcpat_1", "refresh_token": "mcprt_1", "expires_in": 3600})
	}))
	defer studio.Close()
	now := time.Now()
	dir := userdir.Dir(filepath.Join(t.TempDir(), "tyk-ai"))
	tyk := func(args ...string) (code int, stdout, stderr string) {
		var out, errOut bytes.Buffer
		a := &app{stdout: &out, stderr: &errOut, getenv: func(string) string { return "300000" },
			logins: &login.Manager{Dir: dir, HTTP: httpx.New(), Now: func() time.Time { return now },
				Message: func(s string) { errOut.WriteString(s + "\n") }}}
		code = run(t.Context(), a, args)
		return code, out.String(), errOut.String()
	}
	flags := []string{"--agent", "claude-code", "--studio", studio.URL + "/"}

	code, out, errOut := tyk(append([]string{"token"}, flags...)...)
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.True(t, strings.HasSuffix(errOut, `Run: tyk-ai login --agent claude-code --studio "`+studio.URL+`"`+"\n"), errOut)

	code, out, errOut = tyk(append([]string{"login"}, flags...)...)
	assert.Equal(t, 0, code, errOut)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "BCDF-GHJK")
	assert.NotContains(t, errOut, "mcpat_1")

	code, out, errOut = tyk(append([]string{"token"}, flags...)...)
	assert.Equal(t, 0, code)
	assert.Equal(t, "mcpat_1\n", out)
	assert.Empty(t, errOut)

	down = true
	now = now.Add(2 * time.Hour)
	code, out, errOut = tyk(append([]string{"token"}, flags...)...)
	assert.Equal(t, 1, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "unavailable")
	down = false

	code, out, errOut = tyk("logout", "--agent", "claude-code")
	assert.Equal(t, 0, code, errOut)
	assert.Empty(t, out)

	for _, args := range [][]string{{}, {"nope"}, {"token", "--nope"}} {
		code, out, errOut = tyk(args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out)
		assert.NotEmpty(t, errOut)
	}
	for _, args := range [][]string{{"login"}, {"token", "--agent", "nope"}, {"token", "extra"}, {"login", "--studio", "http://studio.example.com"}} {
		code, out, _ = tyk(args...)
		assert.Equal(t, 1, code, args)
		assert.Empty(t, out)
	}
	for _, arg := range []string{"version", "--version", "-version"} {
		code, out, _ = tyk(arg)
		assert.Equal(t, 0, code, arg)
		assert.Equal(t, "dev\n", out, arg)
	}
	require.Equal(t, 0, func() int { c, _, _ := tyk("token", "-h"); return c }())
}

// unusedStore is a keychain that login --in-file must not write to.
type unusedStore struct{ t *testing.T }

func (unusedStore) Name() string { return "unused" }
func (unusedStore) Get(context.Context, string) (string, error) {
	return "", secret.ErrNotFound
}
func (s unusedStore) Set(context.Context, string, string) error {
	s.t.Error("the token went to the keychain")
	return nil
}
func (unusedStore) Delete(context.Context, string) error { return nil }

// The command, up to a token of the agent it was run for.
func TestLogin_GrokBuild(t *testing.T) {
	f := newPolicyFixture(t)
	f.store = unusedStore{t}
	code, _, errOut := f.run("login", "--agent", "grok-build", "--studio", f.studio.URL, "--in-file")
	require.Zero(t, code, errOut)
	files, err := filepath.Glob(filepath.Join(f.dir.Logins(), "grok-build-*.secret"))
	require.NoError(t, err)
	assert.Len(t, files, 1)
	code, out, errOut := f.run("token", "--agent", "grok-build")
	require.Zero(t, code, errOut)
	assert.Equal(t, "mcpat_1\n", out)
	code, out, _ = f.run("token", "--agent", "codex")
	assert.NotZero(t, code, "another agent has no login")
	assert.Empty(t, out)
}

func TestLogin_InFile(t *testing.T) {
	f := newPolicyFixture(t)
	var errOut bytes.Buffer
	a := &app{stdout: &errOut, stderr: &errOut, logins: &login.Manager{Dir: f.dir, System: unusedStore{t}, HTTP: httpx.New(), Now: time.Now,
		Message: func(s string) { errOut.WriteString(s + "\n") }}}
	require.Zero(t, run(t.Context(), a, []string{"login", "--agent", "codex", "--studio", f.studio.URL, "--in-file"}), errOut.String())
	assert.Contains(t, errOut.String(), "in a file that programs you run can read")
	files, err := filepath.Glob(filepath.Join(f.dir.Logins(), "codex-*.secret"))
	require.NoError(t, err)
	assert.Len(t, files, 1)
}
