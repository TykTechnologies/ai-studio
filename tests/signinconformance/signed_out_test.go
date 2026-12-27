//go:build signinlive

package signinconformance

import (
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClaudeCodeSignedOut ends the sign-in under an open session, as a
// sign-in on another machine can. The next prompt asks for /login at once, not
// after minutes of repeating the refused request.
func TestClaudeCodeSignedOut(t *testing.T) {
	bin, err := exec.LookPath(env("CLAUDE_BIN", "claude"))
	require.NoError(t, err)
	// Long enough that Claude Code does not refresh the token meanwhile.
	s := newStack(t, "claude-code", time.Hour)
	term := startClaude(t, s, bin)
	describe(t, s, bin)
	term.signIn(s)
	term.ask(prompt, s.reply(), 1)

	access, refresh := s.front.tokens()
	res, err := http.PostForm(s.studio+claudePath+"/oauth/revoke", url.Values{"token": {refresh}})
	require.NoError(t, err)
	res.Body.Close()
	require.Equal(t, http.StatusOK, res.StatusCode)
	s.waitRefused(t, access)

	refused := func() int {
		return len(s.front.seen(func(c call) bool { return modelCall(c) && c.Status == http.StatusUnauthorized }))
	}
	term.typeLine("Once more, please: the same word.")
	asked := time.Now()
	term.waitScreen("request to sign in", 5*time.Minute, 500*time.Millisecond, func(screen string) bool {
		return strings.Contains(screen, "Please run /login")
	})
	took := time.Since(asked)
	t.Logf("asked for /login after %s and %d refused model calls:\n%s", took.Round(100*time.Millisecond), refused(), term.screen())
	assert.Less(t, took, 30*time.Second)
	assert.Equal(t, 1, refused(), "the refused request was repeated")
}
