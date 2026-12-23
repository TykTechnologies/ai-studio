package cliflags

import (
	"flag"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
)

func TestNormalizeStudio(t *testing.T) {
	for in, want := range map[string]string{
		"https://studio.example.com":         "https://studio.example.com",
		" HTTPS://Studio.Example.com:443/ ":  "https://studio.example.com",
		"https://studio.example.com:8443//":  "https://studio.example.com:8443",
		"https://example.com/ai-studio/":     "https://example.com/ai-studio",
		"https://example.com/a/../ai-studio": "https://example.com/ai-studio",
		"http://127.0.0.1:8080":              "http://127.0.0.1:8080",
		"http://LOCALHOST:80":                "http://localhost",
		"http://[::1]:8080/":                 "http://[::1]:8080",
		"https://[2001:db8::1]":              "https://[2001:db8::1]",
	} {
		got, err := NormalizeStudio(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got, in)
		again, err := NormalizeStudio(got)
		require.NoError(t, err)
		assert.Equal(t, got, again)
	}
	for _, in := range []string{"studio.example.com", "http://studio.example.com", "http://127.0.0.1.example.com", "ftp://x", "https://",
		"https://u:p@studio.example.com", "https://studio.example.com?x=1", "https://studio.example.com#x", "https://studio.example.com/x/claude-code",
		"https://example.com/ai/x/codex", "https:studio", "::"} {
		_, err := NormalizeStudio(in)
		assert.Error(t, err, in)
	}
}

func TestTarget(t *testing.T) {
	parse := func(args ...string) (Target, error) {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		f := Register(fs)
		require.NoError(t, fs.Parse(args))
		return f.Target()
	}
	got, err := parse()
	require.NoError(t, err)
	assert.Equal(t, Target{Agent: "generic"}, got)
	got, err = parse("--agent", "claude-code", "--studio", "https://Studio.example.com/")
	require.NoError(t, err)
	assert.Equal(t, `tyk-ai login --agent claude-code --studio "https://studio.example.com"`, got.Command("login"))
	_, err = parse("--agent", "claude_code")
	assert.ErrorContains(t, err, "claude-code, codex")
}

// The agents are Studio's.
func TestAgentsMatchStudio(t *testing.T) {
	var want []string
	for _, a := range models.SignInAgentTypes {
		want = append(want, models.AgentTypeSlug(a))
	}
	assert.ElementsMatch(t, want, Agents)
}
