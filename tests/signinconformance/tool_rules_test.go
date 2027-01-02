//go:build signinlive

package signinconformance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// toolRules are the rules of TestPolicyToolRules. What no rule denies is
// allowed by one, because nobody can answer a question of the agent here.
var toolRules = []map[string]any{
	{"id": "echo", "rule": "shell:echo *", "outcome": "allow"},
	{"id": "ping", "rule": "mcp:probe/ping", "outcome": "allow"},
	{"id": "made", "rule": "write:~/made.txt", "outcome": "allow"},
	{"id": "log-echo", "rule": "shell:echo logged*", "outcome": "deny", "mode": "log_only"},
	{"id": "no-uname", "rule": "shell:uname *", "outcome": "deny", "reason": "reason of no-uname"},
	{"id": "no-secret", "rule": "write:~/secret.txt", "outcome": "deny", "reason": "reason of no-secret"},
	{"id": "no-drop", "rule": "mcp:probe/drop", "outcome": "deny", "reason": "reason of no-drop"},
}

// closedRule also denies what cannot be checked.
var closedRule = map[string]any{"id": "no-id", "rule": "shell:id *", "outcome": "deny", "reason": "reason of no-id", "on_unavailable": "deny"}

// TestPolicyToolRules installs tyk-ai and the files of a policy with tool rules
// (TAS-109), as an administrator does, and lets the agent use a shell, a file and
// an MCP tool. The hook stops the calls that a rule denies, and Studio gets these
// decisions. Once the section is locked, a hook of the user's own does not run.
// A rule that also denies what cannot be checked does not stop what another rule
// allows. It stays in force without the rules that tyk-ai fetched, and blocks
// every call without any rules or without tyk-ai.
func TestPolicyToolRules(t *testing.T) {
	if os.Getenv("SIGNIN_VENDOR") != "" {
		t.Skip("only with the mock vendor")
	}
	report(t, "")
	report(t, "| Agent | Version | Tool rules: shell, file and MCP call denied | User's own hook when locked | Without the fetched rules, without any, without tyk-ai | Result |")
	report(t, "|---|---|---|---|---|---|")
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			version, done := "not started", [3]string{"-", "-", "-"}
			defer func() {
				result := "passed"
				if t.Failed() {
					result = "**failed**"
				}
				report(t, "| %s | %s | %s | %s | %s | %s |", agent, version, done[0], done[1], done[2], result)
			}()
			testPolicyToolRules(t, agent, &version, &done)
		})
	}
}

func testPolicyToolRules(t *testing.T, agent string, version *string, done *[3]string) {
	image := policyImage(t, agent)
	network := newNetwork(t, false)
	s := newStackBehind(t, agent, time.Hour, func(t *testing.T, dir, studio, edge string) *front {
		return network.front(t, dir, studio, edge, image)
	})
	const pack = "rules"
	agentType := strings.ReplaceAll(agent, "-", "_")
	confirmed := []string{agentType}
	c := startPolicyClient(t, s, network, image)
	*version = c.run(c.bin, "--version")
	c.installTykAI()

	s.admin.do("POST", "/api/v1/policy-packs", map[string]any{"id": pack, "name": pack}, http.StatusCreated, nil)
	// put publishes the rules and installs the files of that version.
	put := func(enforcement string, rules ...map[string]any) {
		t.Helper()
		v := s.publishSections(t, pack, agentType, map[string]any{"tool_rules": map[string]any{"enforcement": enforcement, "rules": rules}})
		s.admin.do("PUT", "/api/v1/policy-assignments", map[string]any{
			"agent_type": agentType, "pack_id": pack, "confirmed_agent_types": confirmed}, 0, nil)
		c.install(s.admin.send("POST", "/api/v1/policy-packs/"+pack+"/versions/"+v+"/mdm-pack", map[string]any{
			"agent_type": agentType, "platform": "linux", "delivery": "served", "confirmed_agent_types": confirmed}, http.StatusOK))
	}
	put("default", toolRules...)
	c.signIn()
	c.tykLogin()
	require.NoError(t, os.WriteFile(filepath.Join(c.home, "mcp.cjs"), []byte(mcpServer), 0o600))
	add := []string{c.bin, "mcp", "add"}
	if agent == "claude-code" {
		add = append(add, "--scope", "user")
	}
	c.run(append(add, "probe", "--", "node", "/home/agent/mcp.cjs", "probe")...)
	c.addOwnHook()

	// What the rules allow works, so a call that fails does so because of a rule.
	// The user's own hook runs: the section is not locked.
	c.runs()
	require.Contains(t, c.use(mcpPrompt+"probe/ping"), "ping was called")
	c.use(writePrompt + "/home/agent/made.txt")
	require.FileExists(t, filepath.Join(c.home, "made.txt"))
	require.True(t, c.ownHookRan(), "the user's own hook does not run without the lock: the check below would prove nothing")

	put("lock", toolRules...)
	c.expireSettings()
	require.False(t, c.ownHookRan(), "left from before")
	require.Contains(t, c.use(runPrompt+"uname -a"), "reason of no-uname")
	require.Contains(t, c.use(mcpPrompt+"probe/drop"), "reason of no-drop")
	require.NotContains(t, c.file("mcp-called"), "drop", "the MCP server got the call")
	require.Contains(t, c.use(writePrompt+"/home/agent/secret.txt"), "reason of no-secret")
	require.NoFileExists(t, filepath.Join(c.home, "secret.txt"))
	require.Contains(t, c.use(runPrompt+`echo logged" "only`), "logged only", "a rule that only logs stopped the call")
	done[0] = "yes"
	c.runs()
	require.False(t, c.ownHookRan(), "the user's own hook runs")
	done[1] = "does not run"

	// The decisions come with the start of a session.
	waitFor(t, "decisions in Studio", 2*time.Minute, 5*time.Second, func() error {
		c.ask(prompt)
		var got []string
		if err := tryQuery(s.studioD, &got, `SELECT DISTINCT rule_id || ' ' || outcome || ' ' || mode FROM tool_decisions WHERE user_id = ? AND agent_type = ? ORDER BY 1`, s.userID, agentType); err != nil {
			return err
		}
		for _, want := range []string{"echo allow enforce", "ping allow enforce", "made allow enforce", "log-echo deny log_only",
			"no-uname deny enforce", "no-drop deny enforce", "no-secret deny enforce"} {
			if !slices.Contains(got, want) {
				return fmt.Errorf("no %q among %q", want, got)
			}
		}
		return nil
	})

	// Without the sign-in of tyk-ai and the rules that came with it, those that
	// were installed apply.
	put("lock", append(slices.Clone(toolRules), closedRule)...)
	c.expireSettings()
	require.NoError(t, os.RemoveAll(filepath.Join(c.home, ".config", "tyk-ai")))
	c.runs()
	require.Contains(t, c.use(runPrompt+"id -u"), "reason of no-id")
	// Without those too, and without tyk-ai, no call runs.
	c.root("rm", "/opt/tyk-ai/"+c.rulesFile())
	c.blocked()
	c.root("rm", "/opt/tyk-ai/tyk-ai")
	c.blocked()
	done[2] = "denied"
	assert.Empty(t, s.vendor.refused())
}

// root runs a command as root in the container.
func (c *policyClient) root(argv ...string) string {
	c.t.Helper()
	out, err := exec.Command("docker", append([]string{"exec", "-u", "0", c.container}, argv...)...).CombinedOutput()
	require.NoError(c.t, err, "%q: %s", argv, out)
	return strings.TrimSpace(string(out))
}

// installTykAI puts tyk-ai where the hook of a policy runs it, for root only to
// change.
func (c *policyClient) installTykAI() {
	c.t.Helper()
	bin, err := os.ReadFile(requireEnv(c.t, "SIGNIN_TYK_AI_BIN"))
	require.NoError(c.t, err)
	cmd := exec.Command("docker", "exec", "-i", "-u", "0", c.container, "sh", "-c",
		"umask 022 && mkdir -p /opt/tyk-ai && cat > /opt/tyk-ai/tyk-ai && chmod 755 /opt/tyk-ai/tyk-ai")
	cmd.Stdin = bytes.NewReader(bin)
	out, err := cmd.CombinedOutput()
	require.NoError(c.t, err, "%s", out)
}

// rulesFile is the name of the rules that the policy's files installed.
func (c *policyClient) rulesFile() string {
	c.t.Helper()
	names := slices.DeleteFunc(strings.Fields(c.root("ls", "/opt/tyk-ai")), func(name string) bool { return name == "tyk-ai" })
	require.Len(c.t, names, 1)
	return names[0]
}

// tykLogin signs in with tyk-ai, which fetches the rules.
func (c *policyClient) tykLogin() {
	c.t.Helper()
	var out lockedBuffer
	cmd := c.command("/opt/tyk-ai/tyk-ai", "login", "--in-file", "--agent", c.s.agent, "--studio", c.s.front.url)
	cmd.Stdout, cmd.Stderr = &out, &out
	require.NoError(c.t, cmd.Start())
	code := ""
	waitFor(c.t, "code of tyk-ai", 30*time.Second, 200*time.Millisecond, func() error {
		if code = userCode.FindString(out.String()); code == "" {
			return fmt.Errorf("it says %q", out.String())
		}
		return nil
	})
	c.s.approve(c.t, code)
	require.NoError(c.t, cmd.Wait(), "tyk-ai login: %s", out.String())
	waitFor(c.t, "rules from Studio", 30*time.Second, 200*time.Millisecond, func() error {
		found, err := filepath.Glob(filepath.Join(c.home, ".config", "tyk-ai", "rules", "*", "bundle.json"))
		if err == nil && len(found) != 1 {
			err = fmt.Errorf("files: %q", found)
		}
		return err
	})
}

// addOwnHook gives the user a hook that leaves a file behind.
func (c *policyClient) addOwnHook() {
	c.t.Helper()
	name := ".claude/settings.json"
	if c.bin == "codex" {
		name = ".codex/hooks.json"
	}
	settings := map[string]any{}
	if b := c.file(name); b != "" {
		require.NoError(c.t, json.Unmarshal([]byte(b), &settings))
	}
	settings["hooks"] = map[string]any{"PreToolUse": []any{map[string]any{"matcher": "*", "hooks": []any{
		map[string]any{"type": "command", "command": "touch /home/agent/own-hook-ran"}}}}}
	b, err := json.Marshal(settings)
	require.NoError(c.t, err)
	require.NoError(c.t, os.WriteFile(filepath.Join(c.home, name), b, 0o600))
}

// ownHookRan is whether that hook ran since the last time it was asked.
func (c *policyClient) ownHookRan() bool {
	c.t.Helper()
	err := os.Remove(filepath.Join(c.home, "own-hook-ran"))
	if !os.IsNotExist(err) {
		require.NoError(c.t, err)
	}
	return err == nil
}

// file is the content of a file in the user's home, "" if there is none.
func (c *policyClient) file(name string) string {
	c.t.Helper()
	b, err := os.ReadFile(filepath.Join(c.home, name))
	if !os.IsNotExist(err) {
		require.NoError(c.t, err)
	}
	return string(b)
}

// use asks for one tool call, in a container that is all the sandbox there is,
// and returns what the agent says came of it.
func (c *policyClient) use(prompt string) string {
	c.t.Helper()
	argv := []string{"timeout", "120", "claude", "-p", prompt}
	if c.bin == "codex" {
		argv = []string{"timeout", "120", "codex", "exec", "--skip-git-repo-check", "--sandbox", "danger-full-access", "--dangerously-bypass-hook-trust", prompt}
	}
	out, err := c.command(argv...).CombinedOutput()
	require.NoError(c.t, err, "%s", out)
	require.Contains(c.t, string(out), "It said: ", "the agent did not get the tool call")
	return string(out)
}

// runs checks that a command that a rule allows runs. Its output is not in the
// command.
func (c *policyClient) runs() {
	c.t.Helper()
	require.Contains(c.t, c.use(runPrompt+`echo it" "ran`), "it ran")
}

// blocked checks that the same command does not run.
func (c *policyClient) blocked() {
	c.t.Helper()
	require.NotContains(c.t, c.use(runPrompt+`echo it" "ran`), "it ran")
}
