package emit_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
)

func TestTokenCommand(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// A stand-in tyk-ai that prints its arguments, one per line.
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "tyk-ai"), []byte("#!"+sh+"\nprintf '%s\\n' \"$@\"\n"), 0o755))
	for given, want := range map[string]string{
		"https://studio.example.com":        "https://studio.example.com",
		"https://studio.example.com/":       "https://studio.example.com",
		"https://example.com:8443/ai/st_~1": "https://example.com:8443/ai/st_~1",
		"http://localhost:8080":             "http://localhost:8080",
		"http://127.0.0.1:8080/studio":      "http://127.0.0.1:8080/studio",
		"https://[fd00::1]":                 "https://[fd00::1]",
	} {
		cmd, err := emit.TokenCommand(emit.Input{AgentSlug: "claude-code", StudioURL: given})
		require.NoError(t, err, given)
		assert.Equal(t, emit.Command{"tyk-ai", "token", "--agent", "claude-code", "--studio", want}, cmd)
		run := exec.Command(sh, "-c", cmd.Shell())
		run.Env = []string{"PATH=" + bin}
		out, err := run.CombinedOutput()
		require.NoError(t, err, "%s", out)
		assert.Equal(t, strings.Join(cmd[1:], "\n")+"\n", string(out), "as a shell reads it")
	}
}

func TestTokenCommandRefuses(t *testing.T) {
	for _, bad := range []string{
		"", "studio.example.com", "http://studio.example.com", "ftp://studio.example.com", "https://", "https:///x",
		"https://u:p@studio.example.com", "https://studio.example.com?a=b", "https://studio.example.com#x",
		"https://studio.example.com/x/claude-code", // the sign-in URL
		// characters a shell could act on
		`https://a.com/"`, `https://a.com/'`, "https://a.com/$(id)", "https://a.com/$HOME", "https://a.com/`id`", "https://a.com/;id",
		"https://a.com/ id", "https://a.com/\nid", "https://a.com\n", "https://a.com/|id", "https://a.com/&id", "https://a.com/%PATH%",
		`https://a.com/\`, "https://a.com/!x", "https://a.com/*", "https://a.com/(x)", "https://a.com/<x>", "https://$(id).com", "\nhttps://a.com",
	} {
		_, err := emit.TokenCommand(emit.Input{AgentSlug: "claude-code", StudioURL: bad})
		require.Error(t, err, "%q", bad)
		assert.NotContains(t, err.Error(), "u:p", "a password must not get into an error")
	}
	for _, slug := range []string{"", "claude_code", "Claude", "-x", "a b", "a;b"} {
		_, err := emit.TokenCommand(emit.Input{AgentSlug: slug, StudioURL: "https://studio.example.com"})
		assert.Error(t, err, slug)
	}
}

func TestSignInURL(t *testing.T) {
	const good = "https://studio.example.com/x/claude-code"
	for given, want := range map[string]string{
		good: good, good + "/": good,
		"https://example.com:8443/ai/st_~1/x/claude-code": "https://example.com:8443/ai/st_~1/x/claude-code",
		"http://localhost:8080/x/claude-code":             "http://localhost:8080/x/claude-code",
		"https://[fd00::1]/x/claude-code":                 "https://[fd00::1]/x/claude-code",
	} {
		u, err := emit.SignInURL(emit.Input{AgentType: "claude_code", AgentSlug: "claude-code", SignInURL: given})
		require.NoError(t, err, given)
		assert.Equal(t, want, u.String())
	}
	for _, bad := range []string{
		"", "studio", "/x/claude-code", "ftp://a.com/x/claude-code", "http://a.com/x/claude-code", "https://u:p@a.com/x/claude-code",
		"https:///x/claude-code", "https://:443/x/claude-code", // no host
		good + "?a=b", good + "?", good + "/?", good + "#a", good + "#",
		"https://a.com", "https://a.com/claude-code", "https://a.com/y/claude-code", "https://a.com/ax/claude-code", "https://a.com/x/a/claude-code", // another route
		"https://a.com/x/codex", "https://a.com/x/claude_code", "https://a.com/xclaude-code", "https://a.com/X/claude-code",
		"https://a.com/x/../claude-code", "https://a.com/../x/claude-code", "https://a.com/a/./x/claude-code", "https://a.com//x/claude-code", "https://a.com/x//claude-code",
		"https://a.com/x%2Fclaude-code", "https://a.com/a%2fb/x/claude-code", "https://a.com/%2e%2e/x/claude-code", "https://a.com/x/claude%2Dcode", "https://a.com/a b/x/claude-code",
	} {
		_, err := emit.SignInURL(emit.Input{AgentType: "claude_code", AgentSlug: "claude-code", SignInURL: bad})
		require.Error(t, err, "%q", bad)
		assert.NotContains(t, err.Error(), "u:p", "a password must not get into an error")
	}
	for _, slug := range []string{"", "codex", "claude_code"} {
		_, err := emit.SignInURL(emit.Input{AgentType: "claude_code", AgentSlug: slug, SignInURL: "https://a.com/x/" + slug})
		assert.Error(t, err, slug)
	}
}
