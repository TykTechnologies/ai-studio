//go:build signinlive

package signinconformance

import (
	"bytes"
	"fmt"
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

// codexVersion is the Codex CLI these tests were last run with.
const codexVersion = "0.179.0"

// TestCodex signs Codex in to Studio in the three ways an administrator can
// choose: its own gateway sign-in with a device code, the same with a browser
// (authorization code with PKCE), and the tyk-ai helper. Each makes a call
// that is billed to the user, lets its access token expire and makes another.
//
// Codex keeps its sign-in in the OS keyring, so each runs in a container with
// a keyring of its own, set up by the machine file an administrator places.
func TestCodex(t *testing.T) {
	image := codexImage(t)
	const tokenTTL = 6 * time.Minute
	s := newStack(t, "codex", tokenTTL)
	const deviceGrant, codeGrant = "urn:ietf:params:oauth:grant-type:device_code", "authorization_code"
	oauth := fmt.Sprintf(`
[model_providers.tyk.gateway_oauth]
client_id = 'codex'
scopes = ['llm']
authorization_url = '%[1]s/x/codex/oauth/authorize'
token_url = '%[1]s/x/codex/oauth/token'
`, s.front.url)
	t.Cleanup(func() {
		for _, c := range s.front.seen(func(call) bool { return true }) {
			if strings.HasPrefix(c.Path, "/x/") || codexCall(c) {
				t.Log(c)
			}
		}
	})

	device := startCodex(t, s, image, "device", oauth+fmt.Sprintf("device_authorization_url = '%s/x/codex/oauth/device_authorization'\n", s.front.url))
	version, err := device.command("codex", "--version").Output()
	require.NoError(t, err)
	t.Logf("%s at %s, model %s, vendor mock %t", bytes.TrimSpace(version), s.front.url, s.model, s.vendor != nil)

	// codex exec does not start a sign-in.
	out, err := device.exec(prompt)
	require.Error(t, err)
	require.Contains(t, out, "sign-in required")

	term := device.terminal()
	code := ""
	require.Eventually(t, func() bool { code = userCode.FindString(term.screen()); return code != "" }, time.Minute, time.Second, "no code on the screen")
	s.approve(t, code)
	term.ready()
	require.Len(t, s.front.seen(tokenGrant(deviceGrant, http.StatusOK)), 1)
	term.close()

	browser := startCodex(t, s, image, "browser", oauth)
	term = browser.terminal()
	var page []byte
	require.Eventually(t, func() bool { page, err = os.ReadFile(filepath.Join(browser.home, "browser-url")); return err == nil }, time.Minute, time.Second, "no browser was opened")
	s.consent(t, string(page))
	term.ready()
	require.Len(t, s.front.seen(tokenGrant(codeGrant, http.StatusOK)), 1)
	term.close()

	auth := fmt.Sprintf(`
[model_providers.tyk.auth]
command = 'tyk-ai'
args = ['token', '--agent', 'codex', '--studio', '%s']
`, s.front.url)
	helper := startCodex(t, s, image, "helper", auth)
	helper.tykLogin(s)
	helper.answers(s, prompt)
	// 0: from here Codex runs the helper again only when the gateway refuses
	// its token, not also every five minutes.
	helper.configure(auth + "refresh_interval_ms = 0\n")

	// A call each. The helper's Codex stays open, to hold on to its token.
	agents := []*codex{device, browser}
	for _, c := range agents {
		c.answers(s, prompt)
	}
	held := helper.terminal()
	held.ready()
	held.askCodex(prompt, s.reply(), 1)
	s.billed(t, 4)
	issued := time.Now()

	first, _ := s.front.tokens()
	require.Equal(t, http.StatusOK, s.models(t, first))
	wait := time.Until(issued.Add(tokenTTL + 5*time.Second))
	t.Logf("waiting %s for the access tokens to expire", wait.Round(time.Second))
	time.Sleep(wait)
	require.Equal(t, http.StatusUnauthorized, s.models(t, first), "the token has not expired")

	// The next calls go through with new tokens and the user does nothing.
	for i, c := range agents {
		c.answers(s, prompt)
		require.Len(t, s.front.seen(tokenGrant("refresh_token", http.StatusOK)), i+1, c.name)
	}
	before := len(s.front.seen(codexCall))
	held.askCodex("Once more, please: the same word.", s.reply(), 2)
	calls := s.front.seen(codexCall)[before:]
	require.GreaterOrEqual(t, len(calls), 2, "the helper's token was not refused first")
	assert.Equal(t, http.StatusUnauthorized, calls[0].Status, calls[0].String())
	assert.Equal(t, http.StatusOK, calls[len(calls)-1].Status, calls[len(calls)-1].String())
	assert.NotEqual(t, calls[0].Token, calls[len(calls)-1].Token)
	require.Len(t, s.front.seen(tokenGrant("refresh_token", http.StatusOK)), 3)
	s.billed(t, 7)

	// tyk-ai's logout ends its sign-in, and only that. Codex's does not end
	// its own: logged, not asserted, since it is Codex's.
	access, _ := s.front.tokens()
	helper.run("tyk-ai", "logout", "--agent", "codex", "--studio", s.front.url)
	require.Eventually(t, func() bool { return s.models(t, access) == http.StatusUnauthorized },
		30*time.Second, 200*time.Millisecond, "the token still works on the edge after tyk-ai logout")
	t.Logf("codex logout: %s", device.run("codex", "logout"))
	out, err = device.exec(prompt)
	t.Logf("a call after codex logout works: %t", err == nil && strings.Contains(out, s.reply()))
	require.Len(t, s.front.seen(func(c call) bool { return strings.HasSuffix(c.Path, "/oauth/revoke") }), 1, "only tyk-ai revokes")

	// Switching the App's key off ends what is left. Codex goes on with its
	// refused token until it is time to renew it, and only then asks for a new
	// sign-in: codex exec stops, codex shows a new code. (Set up for a browser,
	// codex exec opens one itself and waits.)
	access, _ = s.front.tokens()
	s.admin.do("POST", fmt.Sprintf("/api/v1/apps/%d/deactivate-credential", s.appID), nil, 0, nil)
	require.Eventually(t, func() bool { return s.models(t, access) == http.StatusUnauthorized },
		30*time.Second, 200*time.Millisecond, "the token still works on the edge after the App's key was switched off")
	ended := time.Now()
	out, err = device.exec(prompt)
	require.Error(t, err)
	require.Contains(t, out, "401 Unauthorized")
	require.Eventually(t, func() bool {
		out, err = device.exec(prompt)
		return err != nil && strings.Contains(out, "sign-in required")
	}, tokenTTL+time.Minute, 5*time.Second, "codex exec does not ask for a new sign-in")
	t.Logf("codex exec asks for a new sign-in %s after its sign-in ended", time.Since(ended).Round(time.Second))
	term = device.terminal()
	require.Eventually(t, func() bool { return userCode.MatchString(term.screen()) }, time.Minute, time.Second, "codex does not offer a new sign-in")
	term.close()
	if s.vendor != nil {
		assert.Empty(t, s.vendor.refused())
	}
}

func codexCall(c call) bool {
	return strings.HasPrefix(c.Path, "/llm/") && strings.HasSuffix(c.Path, "/responses")
}

// codexImage builds the container image, or names the one to use.
func codexImage(t *testing.T) string {
	t.Helper()
	if image := os.Getenv("SIGNIN_CODEX_IMAGE"); image != "" {
		return image
	}
	return buildImage(t, "codex", env("SIGNIN_CODEX_VERSION", codexVersion))
}

// buildImage builds an agent's Dockerfile with that version of it.
func buildImage(t *testing.T, agent, version string) string {
	t.Helper()
	image := "signin-" + agent + ":" + version
	dockerfile, err := os.Open(agent + ".Dockerfile")
	require.NoError(t, err)
	defer dockerfile.Close()
	cmd := exec.Command("docker", "build", "-q", "--build-arg", strings.ToUpper(agent)+"_VERSION="+version, "-t", image, "-")
	cmd.Stdin = dockerfile
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "docker build: %s", out)
	return image
}

// codex is a container that Codex runs in.
type codex struct {
	t           *testing.T
	s           *stack
	name, home  string
	container   string
	machine     string // the machine file
	environment []string
}

// startCodex starts a container whose /etc/codex/requirements.toml, the file an
// administrator places on a machine, sends Codex to the gateway with the given
// credential.
func startCodex(t *testing.T, s *stack, image, name, credential string) *codex {
	t.Helper()
	c := &codex{t: t, s: s, name: name, home: filepath.Join(s.dir, "codex-"+name), container: "signin-" + owner + "-" + name}
	require.NoError(t, os.MkdirAll(filepath.Join(c.home, ".codex"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(c.home, ".codex", "config.toml"), []byte("check_for_update_on_startup = false\n"), 0o600))
	c.machine = filepath.Join(s.dir, name+"-requirements.toml")
	c.configure(credential)
	args := []string{"run", "-d", "--rm", "--init", "--name", c.container, "--network", "host",
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "-e", ownerEnv(),
		"-v", c.home + ":/home/agent", "-v", c.machine + ":/etc/codex/requirements.toml:ro",
		"-v", requireEnv(t, "SIGNIN_TYK_AI_BIN") + ":/usr/local/bin/tyk-ai:ro"}
	c.environment = []string{"-e", "TERM=xterm-256color", "-e", "BROWSER=xdg-open"}
	if s.front.caFile != "" {
		args = append(args, "-v", s.front.caFile+":/ca.pem:ro", "-e", "SSL_CERT_FILE=/ca.pem")
	}
	out, err := exec.Command("docker", append(args, image)...).CombinedOutput()
	require.NoError(t, err, "docker run: %s", out)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", c.container).Run() })
	require.Eventually(t, func() bool { return c.command("test", "-e", "/tmp/ready").Run() == nil }, 30*time.Second, 200*time.Millisecond, "no keyring")
	return c
}

// configure writes the machine file.
func (c *codex) configure(credential string) {
	c.t.Helper()
	require.NoError(c.t, os.WriteFile(c.machine, []byte(fmt.Sprintf(`model_provider = 'tyk'
allowed_model_providers = ['tyk']

[model_providers.tyk]
name = 'Tyk AI Studio'
base_url = '%s/llm/call/signin/v1'
wire_api = 'responses'
%s`, c.s.front.url, credential)), 0o600))
}

func (c *codex) argv(argv ...string) []string {
	return append(append(append([]string{"exec", "-w", "/home/agent"}, c.environment...), c.container), argv...)
}

func (c *codex) command(argv ...string) *exec.Cmd {
	return exec.Command("docker", c.argv(argv...)...)
}

func (c *codex) run(argv ...string) string {
	c.t.Helper()
	out, err := c.command(argv...).CombinedOutput()
	require.NoError(c.t, err, "%s: %s: %s", c.name, argv[0], out)
	return strings.TrimSpace(string(out))
}

// exec runs one prompt without a terminal.
func (c *codex) exec(prompt string) (string, error) {
	out, err := c.command("timeout", "120", "codex", "exec", "--skip-git-repo-check", "-m", c.s.model, prompt).CombinedOutput()
	return string(out), err
}

func (c *codex) answers(s *stack, prompt string) {
	c.t.Helper()
	out, err := c.exec(prompt)
	require.NoError(c.t, err, "%s: %s", c.name, out)
	require.Contains(c.t, out, s.reply(), c.name)
}

// tykLogin signs in with tyk-ai's device code.
func (c *codex) tykLogin(s *stack) {
	c.t.Helper()
	var out lockedBuffer
	cmd := c.command("tyk-ai", "login", "--agent", "codex", "--studio", s.front.url)
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(c.t, cmd.Start())
	code := ""
	require.Eventually(c.t, func() bool { code = userCode.FindString(out.String()); return code != "" }, 30*time.Second, 200*time.Millisecond, "tyk-ai shows no code")
	s.approve(c.t, code)
	require.NoError(c.t, cmd.Wait(), "tyk-ai login: %s", out.String())
}

// codexTerminal is Codex in a terminal.
type codexTerminal struct{ *terminal }

func (c *codex) terminal() codexTerminal {
	c.t.Helper()
	args := c.argv("codex", "-m", c.s.model)
	args = append([]string{"exec", "-it"}, args[1:]...)
	return codexTerminal{newTerminal(c.t, c.s, c.home, []string{"PATH=/usr/bin:/bin:/usr/local/bin", "TERM=xterm-256color", "LANG=C.UTF-8", ownerEnv()}, append([]string{"docker"}, args...)...)}
}

// ready waits for the prompt, which Codex shows below its greeting once it is
// signed in. It turns down the new model Codex may offer first.
func (c codexTerminal) ready() {
	c.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for time.Now().Before(deadline) {
		time.Sleep(700 * time.Millisecond)
		scr := c.screen()
		switch {
		case strings.Contains(scr, "› 1. Try new model"):
			c.key("Down")
		case strings.Contains(scr, "› 2. Use existing model"):
			c.key("Enter")
		case strings.Contains(scr, "To get started"):
			return
		}
	}
	require.Fail(c.t, "Codex did not reach its prompt")
}

func (c codexTerminal) askCodex(prompt, reply string, n int) {
	c.t.Helper()
	c.typeLine(prompt)
	require.Eventually(c.t, func() bool { return strings.Count(c.screen(), "• "+reply) >= n }, 90*time.Second, 500*time.Millisecond, "no reply to %q", prompt)
}

func (c codexTerminal) close() { _ = c.command("kill-server").Run() }
