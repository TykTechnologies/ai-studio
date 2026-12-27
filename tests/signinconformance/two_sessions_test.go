//go:build signinlive

package signinconformance

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClaudeCodeTwoSessions runs two sessions of Claude Code, and claude -p, on
// one sign-in (d5wx.450). Each holds its tokens in memory, so one presents a
// refresh token that another has used, and is refused. All go on without
// another sign-in. A sign-in of the same user soon after such a refusal ends
// this one, and the next one replaces it and ends nothing.
func TestClaudeCodeTwoSessions(t *testing.T) {
	servers := map[string]string{"one Studio": ""}
	if url := os.Getenv("SIGNIN_POSTGRES_URL"); url != "" {
		servers["two replicas on Postgres"] = url
	}
	for name, server := range servers {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testTwoSessions(t, server)
		})
	}
}

func testTwoSessions(t *testing.T, server string) {
	bin, err := exec.LookPath(env("CLAUDE_BIN", "claude"))
	require.NoError(t, err)
	// Claude Code refreshes a token with less than about 5 minutes left.
	const tokenTTL, stale = 6 * time.Minute, 80 * time.Second
	s := newStackOn(t, server, "claude-code", tokenTTL, newFront)
	a := startClaude(t, s, bin)
	describe(t, s, bin)
	a.signIn(s)
	home := filepath.Join(s.dir, "home")
	work := filepath.Join(home, "work")
	b := newTerminal(t, s, work, claudeEnv(s, home), bin)
	b.waitScreen("prompt of the second session", time.Minute, time.Second, atPrompt.MatchString)

	turns := map[*terminal]int{}
	ask := func(terms ...*terminal) {
		t.Helper()
		for _, term := range terms {
			term.tmux("send-keys", "-l", prompt)
		}
		time.Sleep(time.Second) // see typeLine
		for _, term := range terms {
			term.key("Enter")
		}
		for _, term := range terms {
			turns[term]++
			require.True(t, term.waitReply(s.reply(), turns[term], 90*time.Second), "no reply")
		}
	}
	refreshes := func(status int) int { return len(s.front.seen(tokenGrant("refresh_token", status))) }

	ask(a, b)
	time.Sleep(stale)
	ask(a, b)
	t.Logf("both at once: %d refreshes, %d refused", refreshes(http.StatusOK), refreshes(http.StatusBadRequest))

	time.Sleep(stale)
	cmd := exec.Command(bin, "-p", prompt)
	cmd.Dir, cmd.Env = work, claudeEnv(s, home)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "claude -p: %s", out)
	require.Contains(t, string(out), s.reply())
	ask(a)
	t.Logf("claude -p, then a session: %d refreshes, %d refused", refreshes(http.StatusOK), refreshes(http.StatusBadRequest))

	// The second session stays idle while the first refreshes several times.
	for range 3 {
		time.Sleep(stale)
		ask(a)
	}
	ask(b)
	ask(a)
	t.Logf("after an idle time: %d refreshes, %d refused", refreshes(http.StatusOK), refreshes(http.StatusBadRequest))

	require.GreaterOrEqual(t, refreshes(http.StatusOK), 5)
	require.Positive(t, refreshes(http.StatusBadRequest), "no session presented a used token: nothing was tested")
	assert.Len(t, s.front.seen(func(c call) bool { return strings.HasSuffix(c.Path, "/oauth/device_authorization") }), 1, "signed in again")

	// The user signs in once more, as on another machine.
	access, refresh := s.front.tokens()
	require.Equal(t, http.StatusOK, s.models(t, access))
	other, otherRefresh := s.deviceTokens(t)
	s.waitRefused(t, access)
	require.Equal(t, http.StatusBadRequest, s.refresh(t, refresh), "the first sign-in goes on")
	require.Equal(t, http.StatusOK, s.models(t, other))

	// Then again on the first machine, after a refusal on the other one, which
	// stays signed in.
	require.Equal(t, http.StatusOK, s.refresh(t, otherRefresh))
	require.Equal(t, http.StatusBadRequest, s.refresh(t, otherRefresh))
	replacement, replacementRefresh := s.deviceTokens(t)
	require.Equal(t, http.StatusOK, s.models(t, replacement))
	time.Sleep(5 * time.Second) // a revocation reaches the edge within a second or two
	require.Equal(t, http.StatusOK, s.models(t, other), "the replacement ended the other sign-in")

	// That replacement is used up: the next sign-in ends both.
	require.Equal(t, http.StatusOK, s.refresh(t, replacementRefresh))
	require.Equal(t, http.StatusBadRequest, s.refresh(t, replacementRefresh))
	s.deviceToken(t)
	s.waitRefused(t, other)
	s.waitRefused(t, replacement)
}
