//go:build signinlive

package signinconformance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const claudePath = "/x/claude-code"

// TestClaudeCode signs Claude Code in to its gateway URL, makes a call that
// is billed to the user who approved it, lets the access token expire and
// makes another, and signs out.
func TestClaudeCode(t *testing.T) {
	bin, err := exec.LookPath(env("CLAUDE_BIN", "claude"))
	require.NoError(t, err)
	const tokenTTL = 6 * time.Minute
	s := newStack(t, "claude-code", tokenTTL)
	term := startClaude(t, s, bin)
	describe(t, s, bin)

	// Sign in.
	term.signIn(s)
	issued := s.front.seen(tokenGrant("urn:ietf:params:oauth:grant-type:device_code", http.StatusOK))
	require.Len(t, issued, 1)

	// A call, on the edge, billed to the probe user.
	reply := s.reply()
	term.ask(prompt, reply, 1)
	first := s.front.seen(modelCall)
	require.NotEmpty(t, first)
	before := s.billed(t, 1)

	// The token expires; the next call goes through with a new one and the
	// user does nothing.
	wait := time.Until(issued[0].At.Add(tokenTTL + 5*time.Second))
	t.Logf("waiting %s for the access token to expire", wait.Round(time.Second))
	time.Sleep(wait)
	term.ask("Once more, please: the same word.", reply, 2)
	require.NotEmpty(t, s.front.seen(tokenGrant("refresh_token", http.StatusOK)), "no refresh")
	require.Len(t, s.front.seen(func(c call) bool { return strings.HasSuffix(c.Path, "/oauth/device_authorization") }), 1, "signed in again")
	all := s.front.seen(modelCall)
	require.NotEqual(t, first[0].Token, all[len(all)-1].Token, "still the first token")
	s.billed(t, before.Calls+1)

	// The new token works until /logout, and neither token after it.
	access, refresh := s.front.tokens()
	require.Equal(t, http.StatusOK, s.models(t, access))
	term.typeLine("/logout")
	out := time.Now()
	require.Eventually(t, func() bool {
		return len(s.front.seen(func(c call) bool {
			return c.Path == claudePath+"/oauth/revoke" && c.Status == http.StatusOK
		})) > 0
	}, 30*time.Second, 200*time.Millisecond, "/logout did not revoke")
	s.waitRefused(t, access)
	t.Logf("the edge refused the token %s after /logout", time.Since(out).Round(100*time.Millisecond))
	require.Equal(t, http.StatusBadRequest, s.refresh(t, refresh), "the refresh token still works after /logout")

	// Everything went where the routing rule says and nothing failed on the way.
	for _, c := range s.front.seen(modelCall) {
		assert.Equal(t, "edge", c.To, c.String())
		assert.Equal(t, http.StatusOK, c.Status, c.String())
	}
	if s.vendor != nil {
		assert.Empty(t, s.vendor.refused())
	}
}

// TestClaudeCodeStudioDown stops Studio under a signed-in session. The
// Microgateway serves the tokens it holds until they expire, cannot check one
// it does not hold (503), and answers a request with an empty bearer at once. What the
// user sees is logged, not asserted: it is Claude Code's.
func TestClaudeCodeStudioDown(t *testing.T) {
	bin, err := exec.LookPath(env("CLAUDE_BIN", "claude"))
	require.NoError(t, err)
	const tokenTTL = 7 * time.Minute
	s := newStack(t, "claude-code", tokenTTL)
	term := startClaude(t, s, bin)
	describe(t, s, bin)
	term.signIn(s)
	issued := s.front.seen(tokenGrant("urn:ietf:params:oauth:grant-type:device_code", http.StatusOK))
	require.Len(t, issued, 1)
	expiry := issued[0].At.Add(tokenTTL)
	term.ask(prompt, s.reply(), 1)
	held, _ := s.front.tokens()
	require.True(t, s.edgeHolds(t, held))

	unseen := s.deviceToken(t)
	s.stopStudio()
	t.Logf("Studio stopped, %s before the session's token expires", time.Until(expiry).Round(time.Second))

	// A valid token the edge has never seen.
	require.False(t, s.edgeHolds(t, unseen))
	require.Equal(t, http.StatusServiceUnavailable, s.models(t, unseen), "a valid token the edge does not hold")
	t.Logf("claude -p with that token:\n%s", s.claudeWithToken(t, bin, unseen))

	// Claude Code sends an empty bearer when its key helper fails. A lookup
	// would answer 503 now, or late.
	for _, path := range []string{claudePath + "/v1/messages", "/llm/call/signin/v1/messages", "/anthropic/signin/v1/messages",
		"/ai/signin/v1/chat/completions", "/v1/chat/completions"} {
		start := time.Now()
		assert.Equal(t, http.StatusUnauthorized, s.emptyBearer(t, path), path)
		assert.Less(t, time.Since(start), time.Second, path)
	}

	// The open session, first with a token it does not want to refresh yet,
	// then with one it does.
	term.ask("Again, please.", s.reply(), 2)
	time.Sleep(time.Until(expiry.Add(-90 * time.Second)))
	term.ask("And again.", s.reply(), 3)
	last := s.front.seen(modelCall)
	t.Logf("still served %s before the token expires; failed refreshes so far: %d", time.Until(expiry).Round(time.Second),
		len(s.front.seen(tokenGrant("refresh_token", http.StatusBadGateway))))

	// After it expires.
	time.Sleep(time.Until(expiry.Add(5 * time.Second)))
	term.typeLine("One last time.")
	for _, after := range []time.Duration{15 * time.Second, 4 * time.Minute} {
		time.Sleep(after)
		t.Logf("screen %s after a prompt with an expired token:\n%s", after, term.screen())
	}
	require.NotEmpty(t, s.front.seen(tokenGrant("refresh_token", http.StatusBadGateway)), "no refresh was tried")
	for _, c := range s.front.seen(modelCall)[len(last):] {
		assert.NotEqual(t, http.StatusOK, c.Status, "served with an expired token: %s", c)
	}
	require.Equal(t, http.StatusUnauthorized, s.models(t, held))

	// Studio is back: does the session recover, or does it need /login?
	s.startStudio()
	term.typeLine("Studio is back, please try again.")
	recovered := term.waitReply(s.reply(), 4, 90*time.Second)
	t.Logf("recovered by itself: %t; refreshes that worked: %d; screen:\n%s", recovered,
		len(s.front.seen(tokenGrant("refresh_token", http.StatusOK))), term.screen())
}

const prompt = "Reply with the word pineapple in capital letters and nothing else."

// reply is what the vendor answers to prompt and its follow-ups.
func (s *stack) reply() string {
	if s.vendor == nil {
		return "PINEAPPLE"
	}
	return mockReply
}

// describe logs what is under test, and at the end every request the agent made.
func describe(t *testing.T, s *stack, bin string) {
	t.Helper()
	cmd := exec.Command(bin, "--version")
	cmd.Env = claudeEnv(s, filepath.Join(s.dir, "home"))
	version, err := cmd.Output()
	require.NoError(t, err)
	t.Logf("%s at %s, model %s, vendor mock %t", strings.TrimSpace(string(version)), s.front.url+claudePath, s.model, s.vendor != nil)
	t.Cleanup(func() {
		for _, c := range s.front.seen(func(c call) bool { return strings.HasPrefix(c.Path, "/x/") }) {
			t.Log(c)
		}
	})
}

// deviceToken signs the probe user in once more, without Claude Code, and
// returns the access token.
func (s *stack) deviceToken(t *testing.T) string {
	t.Helper()
	access, _ := s.deviceTokens(t)
	return access
}

func (s *stack) deviceTokens(t *testing.T) (access, refresh string) {
	t.Helper()
	post := func(path string, form url.Values, out any) {
		res, err := http.PostForm(s.studio+claudePath+path, form)
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode, path)
		require.NoError(t, json.NewDecoder(res.Body).Decode(out))
	}
	var start struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	post("/oauth/device_authorization", url.Values{}, &start)
	s.approve(t, start.UserCode)
	var tok struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	post("/oauth/token", url.Values{"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {start.DeviceCode}}, &tok)
	require.NotEmpty(t, tok.AccessToken)
	return tok.AccessToken, tok.RefreshToken
}

// claudeWithToken runs one prompt in a new Claude Code that is given the token
// instead of signing in, and returns what it printed.
func (s *stack) claudeWithToken(t *testing.T, bin, token string) string {
	t.Helper()
	home := filepath.Join(s.dir, "home-token")
	require.NoError(t, os.MkdirAll(filepath.Join(home, ".claude"), 0o700))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "-p", prompt, "--model", s.model)
	cmd.Dir = home
	cmd.Env = append(claudeEnv(s, home), "ANTHROPIC_BASE_URL="+s.front.url+claudePath, "ANTHROPIC_AUTH_TOKEN="+token)
	start := time.Now()
	out, err := cmd.CombinedOutput()
	require.Error(t, err, "it worked: %s", out)
	return strings.ReplaceAll(string(out), token, "[token]") + "(" + err.Error() + " after " + time.Since(start).Round(time.Second).String() + ")"
}

// emptyBearer is the edge's answer to a request whose bearer is empty.
func (s *stack) emptyBearer(t *testing.T, path string) int {
	t.Helper()
	body := `{"model":"signin/` + s.model + `","max_tokens":1,"messages":[{"role":"user","content":"hi"}]}`
	req, err := http.NewRequest(http.MethodPost, s.edge+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer ")
	res, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	res.Body.Close()
	return res.StatusCode
}

// claudeEnv is the whole environment of a Claude Code process.
func claudeEnv(s *stack, home string) []string {
	e := []string{"HOME=" + home, "CLAUDE_CONFIG_DIR=" + filepath.Join(home, ".claude"), "PATH=/usr/bin:/bin",
		"TERM=xterm-256color", "LANG=C.UTF-8", "DISABLE_AUTOUPDATER=1", "BROWSER=/bin/true", ownerEnv()}
	if s.front.caFile != "" {
		e = append(e, "NODE_EXTRA_CA_CERTS="+s.front.caFile)
	}
	return e
}

func modelCall(c call) bool {
	return c.Path == claudePath+"/v1/messages"
}

func tokenGrant(grant string, status int) func(call) bool {
	return func(c call) bool {
		return strings.HasSuffix(c.Path, "/oauth/token") && c.Grant == grant && c.Status == status
	}
}

// billed waits until Studio has at least so many calls, all of the probe's.
func (s *stack) billed(t *testing.T, calls int) usage {
	t.Helper()
	var got []usage
	waitFor(t, "usage in Studio", 60*time.Second, 500*time.Millisecond, func() (err error) {
		got, err = s.tryUsage()
		if err == nil && (len(got) != 1 || got[0].Calls < calls) {
			err = fmt.Errorf("not %d calls of one user and App: %+v", calls, got)
		}
		return err
	})
	require.Equal(t, s.userID, got[0].UserID)
	require.Equal(t, s.appID, got[0].AppID)
	require.Positive(t, got[0].Tokens)
	require.Positive(t, got[0].Cost)
	t.Logf("billed to user %d, App %d: %d calls, %d tokens, cost %.6f", got[0].UserID, got[0].AppID, got[0].Calls, got[0].Tokens, got[0].Cost)
	return got[0]
}

// models is the status of the edge's model list with a token: the cheapest
// request that needs one.
func (s *stack) models(t *testing.T, token string) int {
	t.Helper()
	status, err := s.tryModels(token)
	require.NoError(t, err)
	return status
}

func (s *stack) tryModels(token string) (int, error) {
	req, err := http.NewRequest(http.MethodGet, s.edge+"/x/"+s.agent+"/v1/models", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := quick.Do(req)
	if err != nil {
		return 0, err
	}
	res.Body.Close()
	return res.StatusCode, nil
}

// waitRefused waits until the edge refuses a token that has ended.
func (s *stack) waitRefused(t *testing.T, token string) {
	t.Helper()
	waitFor(t, "refusal of the token by the edge", 30*time.Second, 200*time.Millisecond, func() error {
		status, err := s.tryModels(token)
		if err == nil && status != http.StatusUnauthorized {
			err = fmt.Errorf("the edge answers %d", status)
		}
		return err
	})
}

func (s *stack) refresh(t *testing.T, token string) int {
	t.Helper()
	require.NotEmpty(t, token)
	res, err := http.PostForm(s.studio+"/x/"+s.agent+"/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {token}})
	require.NoError(t, err)
	res.Body.Close()
	return res.StatusCode
}

// terminal is a tmux session of its own server running an agent.
type terminal struct {
	t      *testing.T
	socket string
	dir    string
}

// startClaude runs Claude Code with a HOME of its own and the two settings an
// administrator puts on a developer's machine.
func startClaude(t *testing.T, s *stack, bin string) *terminal {
	t.Helper()
	home := filepath.Join(s.dir, "home")
	config, work := filepath.Join(home, ".claude"), filepath.Join(home, "work")
	require.NoError(t, os.MkdirAll(config, 0o700))
	require.NoError(t, os.MkdirAll(work, 0o700))
	settings, err := json.Marshal(map[string]any{
		"forceLoginMethod": "gateway", "forceLoginGatewayUrl": s.front.url + claudePath, "model": s.model})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(config, "settings.json"), settings, 0o600))
	return newTerminal(t, s, work, claudeEnv(s, home), bin)
}

// newTerminal runs a command, with only the environment given, in a terminal.
func newTerminal(t *testing.T, s *stack, work string, environ []string, argv ...string) *terminal {
	t.Helper()
	// A unix socket path is limited to about 100 characters.
	sock, err := os.MkdirTemp(tmpRoot, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(sock) })
	term := &terminal{t: t, socket: filepath.Join(sock, "tmux"), dir: s.dir}
	args := []string{"-f", "/dev/null", "new-session", "-d", "-x", "160", "-y", "60", "-c", work, "env", "-i"}
	term.tmux(append(append(args, environ...), argv...)...)
	t.Cleanup(func() {
		if t.Failed() {
			out, _ := term.command("capture-pane", "-p").Output()
			t.Logf("last screen:\n%s", out)
		}
		_ = term.command("kill-server").Run()
	})
	return term
}

func (c *terminal) command(args ...string) *exec.Cmd {
	cmd := exec.Command("tmux", append([]string{"-S", c.socket}, args...)...)
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + c.dir, "TERM=xterm-256color", "LANG=C.UTF-8", ownerEnv()}
	return cmd
}

func (c *terminal) tmux(args ...string) string {
	c.t.Helper()
	out, err := c.try(args...)
	require.NoError(c.t, err)
	return out
}

func (c *terminal) try(args ...string) (string, error) {
	out, err := c.command(args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("tmux %s: %w: %s", args[0], err, out)
	}
	return string(out), nil
}

var capture = []string{"capture-pane", "-p", "-J"}

func (c *terminal) screen() string { c.t.Helper(); return c.tmux(capture...) }

// waitScreen waits until found is true for the screen.
func (c *terminal) waitScreen(what string, limit, every time.Duration, found func(screen string) bool) {
	c.t.Helper()
	waitFor(c.t, what, limit, every, func() error {
		screen, err := c.try(capture...)
		if err == nil && !found(screen) {
			err = errors.New("it is not on the screen")
		}
		return err
	})
}

// waitCode waits for the code of a sign-in.
func (c *terminal) waitCode() (code string) {
	c.t.Helper()
	c.waitScreen("sign-in code", time.Minute, time.Second, func(screen string) bool {
		code = userCode.FindString(screen)
		return code != ""
	})
	return code
}

func (c *terminal) key(k string) { c.t.Helper(); c.tmux("send-keys", k) }

func (c *terminal) typeLine(line string) {
	c.t.Helper()
	c.tmux("send-keys", "-l", line)
	time.Sleep(time.Second) // a fast Enter is taken as part of a paste
	c.key("Enter")
}

// atPrompt matches the line under Claude Code's prompt.
var atPrompt = regexp.MustCompile(`\? for shortcuts|shift\+tab to cycle`)

var userCode = regexp.MustCompile(`\b[BCDFGHJKLMNPQRSTVWXZ]{4}-[BCDFGHJKLMNPQRSTVWXZ]{4}\b`)

// signIn answers Claude Code's first-run screens up to its prompt, and
// approves the sign-in as the probe user when it shows the code.
func (c *terminal) signIn(s *stack) {
	c.t.Helper()
	approved := false
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(700 * time.Millisecond)
		scr := c.screen()
		code := userCode.FindString(scr)
		switch {
		case strings.Contains(scr, "Trust this folder?"):
			c.choose("Yes, I trust this folder")
		case strings.Contains(scr, "trust this gateway"):
			c.choose("Yes, trust this gateway")
		case code != "" && !approved:
			s.approve(c.t, code)
			approved = true
		case strings.Contains(scr, "enter to connect"), strings.Contains(scr, "Press Enter to continue"),
			strings.Contains(scr, "enter to continue"):
			c.key("Enter")
		case approved && atPrompt.MatchString(scr):
			return
		}
	}
	require.Fail(c.t, "Claude Code did not reach its prompt")
}

// choose moves to an option of a two-option question, whose default is no.
func (c *terminal) choose(option string) {
	c.t.Helper()
	for range 4 {
		if strings.Contains(c.screen(), "❯ "+option) {
			c.key("Enter")
			return
		}
		c.key("Down")
		time.Sleep(300 * time.Millisecond)
	}
	require.Fail(c.t, "could not select "+option)
}

// ask sends a prompt and waits until the reply is on the screen n times.
func (c *terminal) ask(prompt, reply string, n int) {
	c.t.Helper()
	c.typeLine(prompt)
	require.True(c.t, c.waitReply(reply, n, 90*time.Second), "no reply to %q", prompt)
}

func (c *terminal) waitReply(reply string, n int, limit time.Duration) bool {
	c.t.Helper()
	for deadline := time.Now().Add(limit); time.Now().Before(deadline); time.Sleep(500 * time.Millisecond) {
		if strings.Count(c.screen(), "● "+reply) >= n {
			return true
		}
	}
	return false
}
