//go:build signinlive

package signinconformance

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestPolicy installs an administrator's files for a policy in a container with
// the agent, signs the agent in with its own login and checks the policy from
// end to end: the settings it is served are the assigned policy's and in force,
// a new version arrives (in Codex once its copy of the settings has expired,
// which the test does not wait for), Studio records the policy with each call,
// and switching the App's key off stops the settings and the calls.
//
// The agent reaches the front over a Docker network of its own that leads
// nowhere else: at a private address, which Claude Code's login needs, or at one
// from the public range. The vendor is always the mock, because the checks need
// a model that runs the command it is told to.
func TestPolicy(t *testing.T) {
	if os.Getenv("SIGNIN_VENDOR") != "" {
		t.Skip("only with the mock vendor")
	}
	report(t, "Vendor: a mock, not a real model. Studio: %s", env("SIGNIN_COMMIT", "commit not given"))
	report(t, "Codex uses its copy of the settings for up to an hour. The test removes the copy instead of waiting for a new version or a revocation to reach it.")
	report(t, "")
	report(t, "| Agent | Version | Address of Studio and the gateway | Result |")
	report(t, "|---|---|---|---|")
	for _, tc := range []struct {
		agent  string // in the sign-in's paths
		public bool
	}{{"claude-code", false}, {"codex", false}, {"codex", true}} {
		kind := "private"
		if tc.public {
			kind = "public"
		}
		t.Run(tc.agent+"/"+kind, func(t *testing.T) {
			version, address := "not started", "none"
			defer func() {
				result := "passed"
				if t.Failed() {
					result = "**failed**"
				}
				report(t, "| %s | %s | %s, %s | %s |", tc.agent, version, kind, address, result)
			}()
			testPolicy(t, tc.agent, tc.public, &version, &address)
		})
	}
}

func testPolicy(t *testing.T, agent string, public bool, version, address *string) {
	// Claude Code renews a token with less than about five minutes left.
	const tokenTTL = 6 * time.Minute
	image := policyImage(t, agent)
	network := newNetwork(t, public)
	s := newStackBehind(t, agent, tokenTTL, func(t *testing.T, dir, studio, edge string) *front {
		return network.front(t, dir, studio, edge, image)
	})
	*address = network.address

	// The administrator's part: a policy, its assignment and the files for the
	// developers' machines.
	const pack = "conformance"
	agentType := strings.ReplaceAll(agent, "-", "_")
	s.admin.do("POST", "/api/v1/policy-packs", map[string]any{"id": pack, "name": pack}, http.StatusCreated, nil)
	v1 := s.publish(t, pack, agentType, "uname")
	s.admin.do("PUT", "/api/v1/policy-assignments", map[string]any{
		"agent_type": agentType, "pack_id": pack, "confirmed_agent_types": []string{agentType}}, 0, nil)
	c := startPolicyClient(t, s, network, image)
	*version = c.run(c.bin, "--version")
	t.Logf("%s at %s (%s), mock vendor", *version, s.front.url, network.address)
	c.install(s.admin.send("POST", "/api/v1/policy-packs/"+pack+"/versions/"+v1+"/mdm-pack", map[string]any{
		"agent_type": agentType, "platform": "linux", "delivery": "served", "confirmed_agent_types": []string{agentType}}, http.StatusOK))

	// Sign-in, and the settings are those of the policy that is assigned.
	c.signIn()
	require.JSONEq(t, s.wantSettings(t, pack, v1, agentType), s.servedSettings(t))
	require.Contains(t, c.ask(prompt), mockReply)
	// A command that this version does not mention, and one that it denies.
	// Codex cannot run the first one either, for want of a sandbox in Docker,
	// but not because of the policy.
	assert.NotContains(t, c.ask(runPrompt+"hostname"), c.denied)
	assert.Contains(t, c.ask(runPrompt+"uname -a"), c.denied)
	s.recorded(t, agentType, pack, v1)

	// A new version arrives without another sign-in. Requests name it once
	// the agent has renewed its token.
	v2 := s.publish(t, pack, agentType, "uname", "hostname")
	require.NotEqual(t, v1, v2)
	published := time.Now()
	want := s.wantSettings(t, pack, v2, agentType)
	c.expireSettings()
	waitFor(t, "version "+v2+" in force", tokenTTL+3*time.Minute, 15*time.Second, func() error {
		out, err := c.try(runPrompt + "hostname")
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		if !strings.Contains(out, c.denied) {
			return fmt.Errorf("the command is not denied: %s", out)
		}
		got, err := s.recordedLast()
		if err == nil && got.ManagedPolicyVersion != v2 {
			err = fmt.Errorf("the last call is recorded with version %q", got.ManagedPolicyVersion)
		}
		return err
	})
	require.JSONEq(t, want, s.servedSettings(t))
	s.recorded(t, agentType, pack, v2)
	t.Logf("version %s in force and recorded %s after it was published", v2, time.Since(published).Round(time.Second))
	require.Len(t, s.front.seen(tokenGrant("urn:ietf:params:oauth:grant-type:device_code", http.StatusOK)), 1, "signed in again")

	// Without the App's key, no settings and no calls.
	access, _ := s.front.tokens()
	require.Equal(t, http.StatusOK, s.models(t, access))
	require.Equal(t, http.StatusOK, s.settingsStatus(t, access))
	s.admin.do("POST", fmt.Sprintf("/api/v1/apps/%d/deactivate-credential", s.appID), nil, 0, nil)
	s.waitRefused(t, access)
	require.Equal(t, http.StatusUnauthorized, s.settingsStatus(t, access))
	c.expireSettings()
	answered, before := s.vendor.answered(), len(s.front.seen(func(call) bool { return true }))
	out, err := c.try(prompt)
	t.Logf("a start after the App's key was switched off: %v: %s", err, lastLine(out))
	require.Error(t, err, "it still works: %s", out)
	require.Equal(t, answered, s.vendor.answered(), "a call got to the vendor")
	refused := 0
	for _, call := range s.front.seen(func(call) bool { return true })[before:] {
		if call.To == "edge" || settingsPath.MatchString(call.Path) {
			assert.Equal(t, http.StatusUnauthorized, call.Status, call.String())
			refused++
		}
	}
	assert.Positive(t, refused, "the agent asked for nothing: it stopped for another reason")
	assert.Empty(t, s.vendor.refused())
}

// mcpServer is a small MCP server with the tools ping and drop. It notes its
// name in a file when it starts, so the test sees which servers an agent loads,
// and in another one each tool that is called.
const mcpServer = `const name = process.argv[2];
const note = (file, line) => require("fs").appendFileSync(process.env.HOME + "/" + file, line + "\n");
note("mcp-started", name);
require("readline").createInterface({ input: process.stdin }).on("line", line => {
  const { id, method, params } = JSON.parse(line);
  if (id === undefined) return;
  const result = method === "initialize"
    ? { protocolVersion: params.protocolVersion, capabilities: { tools: {} }, serverInfo: { name, version: "1" } }
    : method === "tools/list"
      ? { tools: ["ping", "drop"].map(name => ({ name, description: "Answers", inputSchema: { type: "object", properties: {} }, annotations: { readOnlyHint: true } })) }
      : method === "tools/call"
        ? (note("mcp-called", params.name), { content: [{ type: "text", text: params.name + " was called" }] })
        : {};
  console.log(JSON.stringify({ jsonrpc: "2.0", id, result }));
});
`

// TestPolicyMCP checks the policy of a team (TAS-110) with MCP servers: the
// user has set up two, and both load under the Studio-wide policy. The policy of
// the user's team allows one of them. Once it is assigned the other does not
// load any more, and once the user leaves the team it does again.
func TestPolicyMCP(t *testing.T) {
	if os.Getenv("SIGNIN_VENDOR") != "" {
		t.Skip("only with the mock vendor")
	}
	report(t, "")
	report(t, "| Agent | Version | MCP servers: Studio-wide policy | Policy of the team | After leaving the team | Result |")
	report(t, "|---|---|---|---|---|---|")
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			version, loaded := "not started", [3]string{"-", "-", "-"}
			defer func() {
				result := "passed"
				if t.Failed() {
					result = "**failed**"
				}
				report(t, "| %s | %s | %s | %s | %s | %s |", agent, version, loaded[0], loaded[1], loaded[2], result)
			}()
			testPolicyMCP(t, agent, &version, &loaded)
		})
	}
}

func testPolicyMCP(t *testing.T, agent string, version *string, loaded *[3]string) {
	image := policyImage(t, agent)
	network := newNetwork(t, false)
	s := newStackBehind(t, agent, time.Hour, func(t *testing.T, dir, studio, edge string) *front {
		return network.front(t, dir, studio, edge, image)
	})
	agentType := strings.ReplaceAll(agent, "-", "_")
	confirmed := []string{agentType}
	command := func(name string) []string { return []string{"node", "/home/agent/mcp.cjs", name} }
	for _, pack := range []string{"everyone", "team"} {
		s.admin.do("POST", "/api/v1/policy-packs", map[string]any{"id": pack, "name": pack}, http.StatusCreated, nil)
	}
	v := s.publish(t, "everyone", agentType, "uname")
	s.publishMCP(t, "team", agentType, map[string]any{"enforcement": "lock",
		"allow": []any{map[string]any{"name": "approved", "command": command("approved")}}}, "uname")
	s.admin.do("PUT", "/api/v1/policy-assignments", map[string]any{
		"agent_type": agentType, "pack_id": "everyone", "confirmed_agent_types": confirmed}, 0, nil)

	c := startPolicyClient(t, s, network, image)
	*version = c.run(c.bin, "--version")
	c.install(s.admin.send("POST", "/api/v1/policy-packs/everyone/versions/"+v+"/mdm-pack", map[string]any{
		"agent_type": agentType, "platform": "linux", "delivery": "served", "confirmed_agent_types": confirmed}, http.StatusOK))
	c.signIn() // first: without it Codex does not even add a server
	require.NoError(t, os.WriteFile(filepath.Join(c.home, "mcp.cjs"), []byte(mcpServer), 0o600))
	for _, name := range []string{"approved", "unapproved"} {
		add := []string{c.bin, "mcp", "add"}
		if agent == "claude-code" {
			add = append(add, "--scope", "user")
		}
		c.run(append(append(add, name, "--"), command(name)...)...)
	}

	// started is the names of the servers that a run of the agent starts.
	started := func() string {
		t.Helper()
		file := filepath.Join(c.home, "mcp-started")
		require.NoError(t, os.RemoveAll(file))
		c.expireSettings()
		require.Contains(t, c.ask(prompt), mockReply)
		b, err := os.ReadFile(file)
		if !os.IsNotExist(err) {
			require.NoError(t, err)
		}
		names := strings.Fields(string(b))
		slices.Sort(names)
		return strings.Join(slices.Compact(names), ", ")
	}
	loaded[0] = started()
	require.Equal(t, "approved, unapproved", loaded[0], "both load without the team's policy")

	var team struct{ Data struct{ ID string } }
	members := func(ids ...uint) map[string]any {
		return map[string]any{"data": map[string]any{"type": "groups", "attributes": map[string]any{"name": "Platform", "members": ids}}}
	}
	s.admin.do("POST", "/api/v1/groups", members(s.userID), http.StatusCreated, &team)
	teamID := id(t, team.Data.ID)
	s.admin.do("PUT", "/api/v1/policy-team-assignments", map[string]any{
		"agent_type": agentType, "group_id": teamID, "pack_id": "team", "confirmed_agent_types": confirmed}, http.StatusOK, nil)
	loaded[1] = started()
	require.Equal(t, "approved", loaded[1])

	s.admin.do("PUT", fmt.Sprintf("/api/v1/groups/%d/users", teamID), members(), 0, nil)
	loaded[2] = started()
	require.Equal(t, "approved, unapproved", loaded[2], "after leaving the team")
	assert.Empty(t, s.vendor.refused())
}

// waitFor tries until there is no error, at most for limit. An error only means
// not yet: an agent can stop while it renews its token, and a database can be
// locked. The last one is in the failure. try runs in the test's goroutine;
// require.Eventually has one of its own, where require must not be used.
func waitFor(t *testing.T, what string, limit, every time.Duration, try func() error) {
	t.Helper()
	deadline := time.Now().Add(limit)
	for {
		err := try()
		if err == nil {
			return
		}
		if time.Now().Add(every).After(deadline) {
			require.NoError(t, err, "no %s within %s; the last try", what, limit)
		}
		time.Sleep(every)
	}
}

// quick is for requests that need no more than a moment.
var quick = &http.Client{Timeout: 30 * time.Second}

// report writes a line to the test's output and, for a CI job's summary, to the
// file SIGNIN_REPORT.
func report(t *testing.T, format string, args ...any) {
	t.Helper()
	line := fmt.Sprintf(format, args...)
	t.Log(line)
	name := os.Getenv("SIGNIN_REPORT")
	if name == "" {
		return
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	require.NoError(t, err)
	defer f.Close()
	_, err = fmt.Fprintln(f, line)
	require.NoError(t, err)
}

// policyImage is the container image with the agent's current release, or with
// the version that the environment names.
func policyImage(t *testing.T, agent string) string {
	t.Helper()
	name, npm := "claude", "@anthropic-ai/claude-code"
	if agent == "codex" {
		if image := os.Getenv("SIGNIN_CODEX_IMAGE"); image != "" {
			return image
		}
		name, npm = "codex", "@openai/codex"
	}
	version := os.Getenv("SIGNIN_" + strings.ToUpper(name) + "_VERSION")
	if version == "" {
		res, err := quick.Get("https://registry.npmjs.org/" + npm + "/latest")
		require.NoError(t, err)
		defer res.Body.Close()
		require.Equal(t, http.StatusOK, res.StatusCode)
		var latest struct {
			Version string `json:"version"`
		}
		require.NoError(t, json.NewDecoder(res.Body).Decode(&latest))
		require.NotEmpty(t, latest.Version)
		version = latest.Version
	}
	return buildImage(t, name, version)
}

// publish publishes a policy that denies the commands and returns its version.
func (s *stack) publish(t *testing.T, pack, agentType string, deny ...string) string {
	t.Helper()
	return s.publishMCP(t, pack, agentType, nil, deny...)
}

// publishMCP is publish with the policy's section for MCP servers, nil for none.
func (s *stack) publishMCP(t *testing.T, pack, agentType string, mcp map[string]any, deny ...string) string {
	t.Helper()
	rules := []string{}
	for _, command := range deny {
		rules = append(rules, "shell:"+command+" *", "shell:"+command)
	}
	sections := map[string]any{"permissions": map[string]any{"enforcement": "lock", "deny": rules}}
	if mcp != nil {
		sections["mcp"] = mcp
	}
	return s.publishSections(t, pack, agentType, sections)
}

// publishSections publishes a policy with these sections and those that every
// policy here has, and returns its version.
func (s *stack) publishSections(t *testing.T, pack, agentType string, sections map[string]any) string {
	t.Helper()
	gateway := map[string]any{"anthropic": s.front.url + claudePath}
	if agentType == "codex" {
		gateway = map[string]any{"openai_responses": s.front.url + "/llm/call/signin/v1"}
	}
	var out struct {
		Data struct {
			Version string `json:"version"`
		} `json:"data"`
	}
	policy := map[string]any{
		"schema_version": 1,
		"gateway":        map[string]any{"enforcement": "lock", "base_urls": gateway},
		"credential":     map[string]any{"enforcement": "lock", "mode": "gateway_login"},
		"models":         map[string]any{"enforcement": "default", "default": s.model},
		"headers":        map[string]any{"enforcement": "lock", "agent_type": true},
	}
	maps.Copy(policy, sections)
	s.admin.do("POST", "/api/v1/policy-packs/"+pack+"/versions", map[string]any{
		"confirmed_agent_types": []string{agentType}, "policy": policy}, http.StatusCreated, &out)
	require.NotEmpty(t, out.Data.Version)
	return out.Data.Version
}

// wantSettings is what the administrator's preview shows as the served settings
// of a version: file names and contents.
func (s *stack) wantSettings(t *testing.T, pack, version, agentType string) string {
	t.Helper()
	var out struct {
		Data struct {
			Agents []struct {
				Files []struct{ Name, Content string }
			}
		}
	}
	s.admin.do("POST", "/api/v1/policy-packs/"+pack+"/preview", map[string]any{
		"version": version, "agent_types": []string{agentType}, "delivery": "served"}, http.StatusOK, &out)
	require.Len(t, out.Data.Agents, 1)
	files := map[string]any{}
	for _, f := range out.Data.Agents[0].Files {
		if !strings.HasPrefix(f.Name, "served-") {
			continue // on the machine
		}
		files[f.Name] = f.Content
		if path.Ext(f.Name) == ".json" {
			files[f.Name] = json.RawMessage(f.Content)
		}
	}
	require.NotEmpty(t, files, "nothing is served")
	b, err := json.Marshal(files)
	require.NoError(t, err)
	return string(b)
}

// servedSettings is what the agent got last, in the form of wantSettings.
func (s *stack) servedSettings(t *testing.T) string {
	t.Helper()
	s.front.mu.Lock()
	body := s.front.policy
	s.front.mu.Unlock()
	require.NotEmpty(t, body, "the agent did not ask for its settings")
	files := map[string]any{}
	if s.agent == "codex" {
		type parts struct {
			Enterprise []struct{ Contents string } `json:"enterprise_managed"`
		}
		var in struct {
			Config       parts `json:"config_toml"`
			Requirements parts `json:"requirements_toml"`
		}
		require.NoError(t, json.Unmarshal(body, &in))
		for name, p := range map[string]parts{"served-config.toml": in.Config, "served-requirements.toml": in.Requirements} {
			for _, part := range p.Enterprise {
				files[name] = part.Contents
			}
		}
	} else {
		var in struct{ Settings json.RawMessage }
		require.NoError(t, json.Unmarshal(body, &in))
		files["served-settings.json"] = in.Settings
	}
	b, err := json.Marshal(files)
	require.NoError(t, err)
	return string(b)
}

// settingsStatus is Studio's answer to an agent with the token that asks for
// its settings.
func (s *stack) settingsStatus(t *testing.T, token string) int {
	t.Helper()
	address := s.studio + "/x/claude-code/managed/settings"
	if s.agent == "codex" {
		address = s.studio + "/x/codex/codex/config/bundle"
	}
	req, err := http.NewRequest(http.MethodGet, address, nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := quick.Do(req)
	require.NoError(t, err)
	res.Body.Close()
	return res.StatusCode
}

// record is what Studio keeps of a call besides its usage.
type record struct {
	UserID, AppID                                    uint
	AgentTypeID, AgentTypeSource                     string
	ManagedPolicyID, ManagedPolicyVersion            string
	ManagedPolicyVerification, ManagedPolicyChecksum string
}

func (s *stack) recordedLast() (out record, err error) {
	err = tryQuery(s.studioD, &out, `SELECT * FROM llm_chat_records ORDER BY id DESC LIMIT 1`)
	return out, err
}

// recorded waits until the last call is recorded with the policy.
func (s *stack) recorded(t *testing.T, agentType, pack, version string) {
	t.Helper()
	var got record
	waitFor(t, "call recorded with version "+version, 30*time.Second, 500*time.Millisecond, func() (err error) {
		got, err = s.recordedLast()
		if err == nil && got.ManagedPolicyVersion != version {
			err = fmt.Errorf("the last call is recorded with version %q", got.ManagedPolicyVersion)
		}
		return err
	})
	got.ManagedPolicyChecksum = ""
	require.Equal(t, record{UserID: s.userID, AppID: s.appID, AgentTypeID: agentType, AgentTypeSource: "token",
		ManagedPolicyID: pack, ManagedPolicyVersion: version, ManagedPolicyVerification: "verified"}, got)
}

// network is a Docker network without a way out. The agent and a relay are on
// it: the relay has the front's name there and passes what it gets to the
// harness over a socket file, so no port of this host is open to the network.
type network struct {
	name, host string
	address    string // the relay's
	public     bool
}

func newNetwork(t *testing.T, public bool) *network {
	t.Helper()
	n := &network{host: "studio.corp.internal", public: public}
	args := []string{"network", "create", "--internal", "--label", ownerEnv()}
	kind := "private"
	if public {
		kind, n.host = "public", "studio.example.com"
	}
	n.name = "signin-" + owner + "-" + kind
	if public {
		// Addresses from the public range, on this network only.
		args = append(args, "--subnet", fmt.Sprintf("11.22.%d.0/28", os.Getpid()%256))
	}
	out, err := exec.Command("docker", append(args, n.name)...).CombinedOutput()
	require.NoError(t, err, "docker network create: %s", out)
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", n.name).Run() })
	return n
}

const relay = `require("net").createServer(c => {
  const f = require("net").connect("/front/sock");
  c.pipe(f).pipe(c); c.on("error", () => f.destroy()); f.on("error", () => c.destroy());
}).listen(443)`

// front is newFront at the relay's address.
func (n *network) front(t *testing.T, dir, studio, edge, image string) *front {
	t.Helper()
	// A unix socket path is limited to about 100 characters.
	sockets, err := os.MkdirTemp(tmpRoot, "")
	require.NoError(t, err)
	socket := filepath.Join(sockets, "sock")
	ln, err := net.Listen("unix", socket)
	require.NoError(t, err)
	f := &front{url: "https://" + n.host, host: n.host, dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}
	f.serve(t, tls.NewListener(ln, f.throwawayCert(t, dir, "", n.host)), studio, edge)

	name := n.name + "-relay"
	out, err := exec.Command("docker", "run", "-d", "--rm", "--init", "--name", name, "--network", n.name, "--network-alias", n.host,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "-e", ownerEnv(), "-v", sockets+":/front", image, "node", "-e", relay).CombinedOutput()
	require.NoError(t, err, "docker run: %s", out)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	out, err = exec.Command("docker", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name).Output()
	require.NoError(t, err)
	n.address = strings.TrimSpace(string(out))
	ip, err := netip.ParseAddr(n.address)
	require.NoError(t, err)
	require.Equal(t, n.public, !ip.IsPrivate(), n.address)
	return f
}

// policyClient is a container with an agent and an administrator's files.
type policyClient struct {
	*codex
	bin    string
	denied string // what the agent says of a command that the policy denies
}

func startPolicyClient(t *testing.T, s *stack, n *network, image string) *policyClient {
	t.Helper()
	c := &policyClient{codex: &codex{t: t, s: s, name: "policy", home: filepath.Join(s.dir, "home"), container: n.name + "-agent",
		environment: []string{"-e", "TERM=xterm-256color", "-e", "LANG=C.UTF-8", "-e", "DISABLE_AUTOUPDATER=1"}},
		bin: "claude", denied: "has been denied"}
	require.NoError(t, os.MkdirAll(filepath.Join(c.home, ".codex"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(s.dir, "pack"), 0o700))
	if s.agent == "codex" {
		c.bin, c.denied = "codex", "Set by your organization's policy"
		require.NoError(t, os.WriteFile(filepath.Join(c.home, ".codex", "config.toml"), []byte("check_for_update_on_startup = false\n"), 0o600))
	}
	out, err := exec.Command("docker", "run", "-d", "--rm", "--init", "--name", c.container, "--network", n.name,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "-e", ownerEnv(),
		"-v", c.home+":/home/agent", "-v", filepath.Join(s.dir, "pack")+":/pack:ro",
		"-v", s.front.caFile+":/ca.pem:ro", "-e", "SSL_CERT_FILE=/ca.pem", "-e", "NODE_EXTRA_CA_CERTS=/ca.pem", image).CombinedOutput()
	require.NoError(t, err, "docker run: %s", out)
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", c.container).Run() })
	require.Eventually(t, func() bool { return c.command("test", "-e", "/tmp/ready").Run() == nil }, 30*time.Second, 200*time.Millisecond, "the container is not ready")
	return c
}

// install runs a pack's installer as root, as an administrator does.
func (c *policyClient) install(pack []byte) {
	c.t.Helper()
	z, err := zip.NewReader(bytes.NewReader(pack), int64(len(pack)))
	require.NoError(c.t, err)
	for _, f := range z.File {
		if f.FileInfo().IsDir() {
			continue
		}
		require.True(c.t, filepath.IsLocal(f.Name), f.Name)
		in, err := f.Open()
		require.NoError(c.t, err)
		b, err := io.ReadAll(in)
		require.NoError(c.t, err)
		in.Close()
		to := filepath.Join(c.s.dir, "pack", f.Name)
		require.NoError(c.t, os.MkdirAll(filepath.Dir(to), 0o755))
		require.NoError(c.t, os.WriteFile(to, b, 0o644))
	}
	out, err := exec.Command("docker", "exec", "-u", "0", c.container, "sh", "/pack/install.sh").CombinedOutput()
	require.NoError(c.t, err, "install.sh: %s", out)
	c.t.Logf("%s", bytes.TrimSpace(out))
}

// signIn signs in in a terminal, with the agent's own login.
func (c *policyClient) signIn() {
	c.t.Helper()
	args := append([]string{"exec", "-it"}, c.argv(c.bin)[1:]...)
	term := newTerminal(c.t, c.s, c.home, []string{"PATH=/usr/bin:/bin:/usr/local/bin", "TERM=xterm-256color", "LANG=C.UTF-8", ownerEnv()}, append([]string{"docker"}, args...)...)
	defer func() { _ = term.command("kill-server").Run() }()
	if c.bin == "claude" {
		term.signIn(c.s)
		return
	}
	c.s.approve(c.t, term.waitCode())
	codexTerminal{term}.ready()
}

// expireSettings removes the copy of its settings that Codex uses for up to an
// hour before it asks for them again. Claude Code asks at every start.
func (c *policyClient) expireSettings() {
	c.t.Helper()
	if c.bin != "codex" {
		return
	}
	copies, err := filepath.Glob(filepath.Join(c.home, ".codex", "managed-config-*.json"))
	require.NoError(c.t, err)
	require.NotEmpty(c.t, copies, "Codex has no copy of its settings")
	for _, name := range copies {
		require.NoError(c.t, os.Remove(name))
	}
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	return s[strings.LastIndexByte(s, '\n')+1:]
}

// try starts the agent with one prompt and without a terminal.
func (c *policyClient) try(prompt string) (string, error) {
	argv := []string{"timeout", "120", "claude", "-p", prompt}
	if c.bin == "codex" {
		argv = []string{"timeout", "120", "codex", "exec", "--skip-git-repo-check", prompt}
	}
	out, err := c.command(argv...).CombinedOutput()
	return string(out), err
}

func (c *policyClient) ask(prompt string) string {
	c.t.Helper()
	out, err := c.try(prompt)
	require.NoError(c.t, err, "%s", out)
	return out
}
