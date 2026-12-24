package main

import (
	"bytes"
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
