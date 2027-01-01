package claudecode

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/emittest"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/toolrule"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/vendorschema"
	"github.com/TykTechnologies/midsommar/v2/pkg/authidentity"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

func registry(t *testing.T) *emit.Registry {
	t.Helper()
	r, err := emit.NewRegistry(Emitter{})
	require.NoError(t, err)
	return r
}

func TestGolden(t *testing.T) { emittest.Golden(t, registry(t), "testdata") }

const (
	signIn = "https://studio.corp.internal/x/claude-code"
	helper = `tyk-ai token --agent claude-code --studio "https://studio.example.com"`
)

type result struct {
	files    map[string]map[string]any
	warnings map[emit.Field][]emit.WarningCode
	messages string
}

// compile compiles the policy sections for one delivery, signing in at a
// private address unless change says otherwise.
func compile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) (result, error) {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
	require.NoError(t, err)
	in := emit.Input{
		Policy: p, AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
		AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com",
		SignInURL: signIn, SignInAddrs: []netip.Addr{netip.MustParseAddr("10.1.2.3")},
	}
	for _, f := range change {
		f(&in)
	}
	res, err := registry(t).Compile(in)
	if err != nil {
		return result{}, err
	}
	out := result{files: map[string]map[string]any{}, warnings: map[emit.Field][]emit.WarningCode{}}
	for _, f := range res.Files {
		if f.Name == PlistFile {
			continue
		}
		var m map[string]any
		require.NoError(t, json.Unmarshal([]byte(f.Content), &m), f.Name)
		out.files[f.Name] = m
	}
	for _, w := range res.Warnings {
		out.warnings[w.Field] = append(out.warnings[w.Field], w.Code)
		out.messages += w.Message + "\n"
	}
	return out, nil
}

func mustCompile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) result {
	t.Helper()
	r, err := compile(t, d, sections, change...)
	require.NoError(t, err)
	return r
}

// Whatever the policy, nothing served may turn off the hooks of the machine file,
// or make Claude Code ignore that file.
func TestServed_LeavesTheMachinesHooks(t *testing.T) {
	in := emit.Input{
		AgentType: AgentType, Versions: Emitter{}.Versions(), Project: "ACME", AgentSlug: models.AgentTypeSlug(AgentType),
		StudioURL: "https://studio.example.com", SignInURL: signIn, SignInAddrs: []netip.Addr{netip.MustParseAddr("10.1.2.3")},
	}
	emittest.EachServed(t, registry(t), in, []string{`x","disableAllHooks":true,"y":"`}, func(t *testing.T, policy string, res *emit.Result) {
		served := false
		for _, f := range res.Files {
			if f.Name != ServedFile {
				continue
			}
			served = true
			var m map[string]any
			require.NoError(t, json.Unmarshal([]byte(f.Content), &m), policy)
			require.Equal(t, "merge", m["managedSourcesBehavior"], policy)
			require.NotContains(t, m, "disableAllHooks", policy)
			if only, ok := m["allowManagedHooksOnly"]; ok {
				require.Equal(t, true, only, policy)
			}
		}
		require.True(t, served, policy)
	})
}

func TestMachineFiles(t *testing.T) {
	in := emit.Input{
		AgentType: AgentType, Versions: Emitter{}.Versions(), AgentSlug: models.AgentTypeSlug(AgentType),
		StudioURL: "https://studio.example.com", SignInURL: signIn, SignInAddrs: []netip.Addr{netip.MustParseAddr("10.1.2.3")},
	}
	with, without := emittest.MachineFiles(t, registry(t), in, ManagedFile, PlistFile, RegistryFile)
	for name, content := range with {
		assert.Regexp(t, `/opt/tyk-ai/tyk-ai\b|tyk-ai\.exe`, content, name)
	}
	for name, content := range without {
		assert.NotRegexp(t, `/opt/tyk-ai/tyk-ai\b|tyk-ai\.exe`, content, name)
	}
}

func TestAgentType(t *testing.T) {
	assert.Equal(t, models.AgentTypeClaudeCode, AgentType)
	// The sign-in URL these tests use is one Studio serves.
	got, ok := models.AgentTypeFromSlug(signIn[strings.LastIndex(signIn, "/")+1:])
	assert.True(t, ok)
	assert.Equal(t, AgentType, got)
}

func TestHeaderProject(t *testing.T) { assert.Equal(t, projects.HeaderProject, headerProject) }

// The token must never go to Anthropic, so there is no helper without a
// gateway URL, and a gateway login replaces both.
func TestCredentialModes(t *testing.T) {
	const gw = `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/x"}},`
	hasHelper := func(r result) bool { _, ok := r.files[ManagedFile]["apiKeyHelper"]; return ok }

	r := mustCompile(t, emit.Machine, gw+`"credential":{"mode":"helper"}`)
	assert.Equal(t, helper, r.files[ManagedFile]["apiKeyHelper"])
	assert.Equal(t, map[string]any{"ANTHROPIC_BASE_URL": "https://gw/x", "NODE_TLS_REJECT_UNAUTHORIZED": "1"}, r.files[ManagedFile]["env"])
	assert.Equal(t, []any{"customEndpoint"}, r.files[ManagedFile]["allowedProviders"])
	assert.NotContains(t, r.files[ManagedFile], "forceLoginMethod")
	assert.Equal(t, lockedGateway, r.warnings)

	_, err := compile(t, emit.Machine, gw+`"credential":{"mode":"helper"}`, func(in *emit.Input) { in.StudioURL = "https://a.com/$(id)" })
	assert.ErrorContains(t, err, "Studio's base URL")

	for _, sections := range []string{
		`"credential":{"mode":"helper"}`,
		`"gateway":{"base_urls":{"openai":"https://gw/o"}},"credential":{"mode":"helper"}`,
	} {
		r = mustCompile(t, emit.Machine, sections)
		assert.False(t, hasHelper(r))
		assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["credential.mode"])
	}

	r = mustCompile(t, emit.Machine, gw+`"credential":{"mode":"gateway_login"}`)
	assert.False(t, hasHelper(r))
	assert.Equal(t, map[string]any{"NODE_TLS_REJECT_UNAUTHORIZED": "1"}, r.files[ManagedFile]["env"])
	assert.Equal(t, signIn, r.files[ManagedFile]["forceLoginGatewayUrl"])
	assert.Equal(t, []emit.WarningCode{emit.WarnAlwaysLocked}, r.warnings["credential.mode"])

	// Served settings only reach a client that signed in to the gateway.
	r = mustCompile(t, emit.Served, gw+`"credential":{"mode":"helper"}`)
	assert.False(t, hasHelper(r))
	assert.Equal(t, "gateway", r.files[ManagedFile]["forceLoginMethod"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["credential.mode"])

	r = mustCompile(t, emit.Machine, gw+`"credential":{"mode":"oauth"}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["credential.mode"])
	r = mustCompile(t, emit.Machine, gw+`"credential":{"enforcement":"lock","mode":"static"}`)
	assert.Contains(t, r.messages, "ANTHROPIC_AUTH_TOKEN")
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnNotLockable}, r.warnings["credential.mode"])
}

// With a locked token helper, the user is offered no personal sign-in. Claude
// Code would not run the helper with a forced login method.
func TestLockedHelperTurnsOffLogin(t *testing.T) {
	const own = `"gateway":{"base_urls":{"anthropic":"https://gw/x"}},"credential":{"enforcement":"%s","mode":"%s"}`
	for _, tc := range []struct {
		delivery          emit.Delivery
		enforcement, mode string
		off               bool
	}{
		{emit.Machine, "lock", "helper", true},
		{emit.Machine, "default", "helper", false},
		{emit.Machine, "lock", "static", false},
		{emit.Machine, "lock", "gateway_login", false},
		{emit.Served, "lock", "helper", false}, // the gateway login replaces it
		{emit.User, "lock", "helper", false},
	} {
		r := mustCompile(t, tc.delivery, fmt.Sprintf(own, tc.enforcement, tc.mode))
		name := fmt.Sprint(tc)
		for file, settings := range r.files {
			env, _ := settings["env"].(map[string]any)
			assert.Equal(t, tc.off, env["DISABLE_LOGIN_COMMAND"] == "1", "%s: %s", name, file)
			if tc.mode == "helper" && tc.delivery != emit.Served {
				assert.NotContains(t, settings, "forceLoginMethod", name)
			}
		}
		assert.Equal(t, tc.off, strings.Contains(r.messages, "claude auth login"), name)
	}
}

// lockedGateway are the recommendations for a locked gateway: the company's
// proxy and certificate settings, and locked hooks.
var lockedGateway = map[emit.Field][]emit.WarningCode{"": {emit.WarnRecommended, emit.WarnRecommended}}

// A locked gateway pins the certificate check on the machine. Served settings
// never have it.
func TestLockedGateway(t *testing.T) {
	const pin = "NODE_TLS_REJECT_UNAUTHORIZED"
	env := func(r result, file string) map[string]any { e, _ := r.files[file]["env"].(map[string]any); return e }
	for _, cred := range []string{"gateway_login", "helper", "static"} {
		for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
			policy := func(gateway, hooks string) result {
				return mustCompile(t, d, `"gateway":{"enforcement":"`+gateway+`","base_urls":{"anthropic":"https://gw/x"}},
					"credential":{"mode":"`+cred+`"},"hooks":{"enforcement":"`+hooks+`","commands":[]},"headers":{"enforcement":"lock","hints":true}`)
			}
			name := cred + " " + string(d)
			r := policy("lock", "lock")
			assert.NotContains(t, env(r, ServedFile), pin, name)
			if d == emit.User {
				assert.NotContains(t, env(r, UserFile), pin, name)
				assert.NotContains(t, r.warnings[""], emit.WarnRecommended, name)
				continue
			}
			assert.Equal(t, "1", env(r, ManagedFile)[pin], name)
			assert.Equal(t, []emit.WarningCode{emit.WarnRecommended}, r.warnings[""], name)
			assert.Contains(t, r.messages, "NODE_EXTRA_CA_CERTS", name)
			assert.Contains(t, policy("lock", "default").messages, "Lock the hooks section", name)
			r = policy("default", "default")
			assert.NotContains(t, env(r, ManagedFile), pin, name)
			assert.NotContains(t, r.warnings[""], emit.WarnRecommended, name)
		}
	}
}

func TestSignInURL(t *testing.T) {
	const login = `"credential":{"enforcement":"lock","mode":"gateway_login"}`
	at := func(url string, addrs ...string) func(*emit.Input) {
		return func(in *emit.Input) {
			in.SignInURL, in.SignInAddrs = url, nil
			for _, a := range addrs {
				in.SignInAddrs = append(in.SignInAddrs, netip.MustParseAddr(a))
			}
		}
	}
	for _, bad := range []string{"", "studio", "http://studio.corp/x/claude-code", "https://u:p@studio.corp/x/claude-code", "https://studio.corp/x/claude-code?a=b",
		"https://studio.corp", "https://studio.corp/x/codex", "https://studio.corp/x/claude_code", "https://studio.corp/xclaude-code",
		"https://studio.corp/claude-code", "https://studio.corp/y/claude-code", "https://studio.corp/ax/claude-code", "https://studio.corp/x/a/claude-code"} {
		_, err := compile(t, emit.Machine, login, at(bad))
		assert.ErrorContains(t, err, "sign-in URL", bad)
	}
	assert.Equal(t, "https://studio.corp/ai/x/claude-code",
		mustCompile(t, emit.Machine, login, at("https://studio.corp/ai/x/claude-code/", "10.0.0.1")).files[ManagedFile]["forceLoginGatewayUrl"], "behind a base path")
	_, err := compile(t, emit.Machine, login, func(in *emit.Input) { in.SignInURL, in.AgentSlug = "https://studio.corp/x/codex", "codex" })
	assert.ErrorContains(t, err, "agent type", "another agent's slug")
	for _, private := range []func(*emit.Input){
		at("https://10.0.0.1/x/claude-code"), at("http://localhost:8080/x/claude-code"), at("http://127.0.0.1:8080/x/claude-code"), at("https://[fd00::1]/x/claude-code"),
		at("https://s.ts.net/x/claude-code", "100.100.1.1", "fd7a:115c:a1e0::1"), at("https://s/x/claude-code", "::ffff:10.0.0.1"),
	} {
		assert.Empty(t, mustCompile(t, emit.Machine, login, private).warnings)
	}
	for _, public := range []func(*emit.Input){at("https://9.9.9.9/x/claude-code"), at("https://s/x/claude-code", "10.0.0.1", "2001:db8::1"), at("https://s/x/claude-code")} {
		r := mustCompile(t, emit.Machine, login, public)
		assert.Equal(t, []emit.WarningCode{emit.WarnRequires}, r.warnings["credential.mode"])
		assert.Contains(t, r.messages, "private path")
	}
	// The warning needs no credential section when the delivery implies it.
	r := mustCompile(t, emit.Served, `"models":{"enforcement":"lock","allow":["m"]}`, at("https://9.9.9.9/x/claude-code"))
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires}, r.warnings[""])
	// The user's own settings cannot open a public block.
	const own = `"gateway":{"base_urls":{"anthropic":"https://s/x/claude-code"},"internal_networks":["11.0.0.0/8"]},`
	assert.NotContains(t, mustCompile(t, emit.Machine, own+login, at("https://s/x/claude-code", "11.0.0.1")).warnings, emit.Field("credential.mode"))
	assert.Contains(t, mustCompile(t, emit.User, own+login, at("https://s/x/claude-code", "11.0.0.1")).warnings["credential.mode"], emit.WarnRequires)
}

// With Served delivery, both files together have what the machine file alone
// would have. Nothing the client ignores is served, and nothing it asks the
// user about but the telemetry endpoint.
func TestServedSplit(t *testing.T) {
	const sections = `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"` + signIn + `"},"internal_networks":["11.0.0.0/8"]},
		"credential":{"enforcement":"lock","mode":"gateway_login"},
		"models":{"enforcement":"lock","allow":["m"]},
		"hooks":{"enforcement":"lock","commands":[{"event":"stop","command":"x"}]},
		"telemetry":{"enforcement":"lock","enabled":true,"endpoint":"https://otel"},
		"permissions":{"enforcement":"lock","deny":["read:x"]},
		"headers":{"enforcement":"lock","hints":true,"project":true}`
	whole := mustCompile(t, emit.Machine, sections).files[ManagedFile]
	r := mustCompile(t, emit.Served, sections)
	served, machine := r.files[ServedFile], r.files[ManagedFile]
	// The machine file alone has no telemetry (TestTelemetryAfterGatewayLogin).
	for name, value := range map[string]string{"CLAUDE_CODE_ENABLE_TELEMETRY": "1", "OTEL_METRICS_EXPORTER": "otlp", "OTEL_LOGS_EXPORTER": "otlp",
		"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf", "OTEL_EXPORTER_OTLP_ENDPOINT": "https://otel", "OTEL_LOG_USER_PROMPTS": "0"} {
		env := served["env"].(map[string]any)
		assert.Equal(t, value, env[name], name)
		delete(env, name)
	}
	assert.Equal(t, "merge", served["managedSourcesBehavior"])
	delete(served, "managedSourcesBehavior")
	for _, k := range []string{"forceLoginMethod", "forceLoginGatewayUrl", "gatewayInternalNetworks", "allowedProviders", "hooks", "allowManagedHooksOnly"} {
		assert.NotContains(t, served, k)
		assert.Contains(t, machine, k)
	}
	assert.Equal(t, map[string]any{"CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"}, served["env"])
	merged := map[string]any{"env": map[string]any{}}
	for _, m := range []map[string]any{served, machine} {
		for k, v := range m {
			if env, ok := v.(map[string]any); ok && k == "env" {
				for name, value := range env {
					merged["env"].(map[string]any)[name] = value
				}
				continue
			}
			assert.NotContains(t, merged, k)
			merged[k] = v
		}
	}
	assert.Equal(t, whole, merged)
}

func TestPermissions(t *testing.T) {
	for _, tc := range []struct {
		rule        string
		allow, deny []any
		// partial: the allow rule, and denyPartial: the deny rule, warns.
		partial, denyPartial bool
	}{
		{rule: "shell:*", allow: []any{"Bash", "PowerShell"}, deny: []any{"Bash", "PowerShell"}},
		{rule: "shell:git push *", allow: []any{"Bash(git push *)", "PowerShell(git push *)"}, deny: []any{"Bash(git push *)", "PowerShell(git push *)"}},
		{rule: "shell:npm run test:*", allow: []any{"Bash(npm run test:**)", "PowerShell(npm run test:**)"}, deny: []any{"Bash(npm run test:**)", "PowerShell(npm run test:**)"}},
		{rule: "shell:echo $(x)", deny: []any{`Bash(echo $(x*)`, `PowerShell(echo $(x*)`}, partial: true, denyPartial: true},
		{rule: `shell:find * \) *`, deny: []any{`Bash(find * \\\\* *)`, `PowerShell(find * \\\\* *)`}, partial: true, denyPartial: true},
		{rule: "shell:echo ))* x", deny: []any{`Bash(echo * x)`, `PowerShell(echo * x)`}, partial: true, denyPartial: true},
		{rule: "shell:* )", partial: true, denyPartial: true},
		{rule: `shell:a\*`, allow: []any{`Bash(a\\\\*)`, `PowerShell(a\\\\*)`}, deny: []any{`Bash(a\\\\*)`, `PowerShell(a\\\\*)`}},
		{rule: `shell:a\b`, allow: []any{`Bash(a\\b)`, `PowerShell(a\\b)`}, deny: []any{`Bash(a\\b)`, `PowerShell(a\\b)`}},
		{rule: "shell:command:rm *", partial: true, denyPartial: true},
		{rule: "read:**", allow: []any{"Read(**)"}, deny: []any{"Read(**)"}},
		{rule: "read:.env", deny: []any{"Read(.env)"}, partial: true},
		{rule: "read:/etc/passwd", allow: []any{"Read(//etc/passwd)"}, deny: []any{"Read(//etc/passwd)"}},
		{rule: "write:~/.ssh/**", allow: []any{"Edit(~/.ssh/**)"}, deny: []any{"Edit(~/.ssh/**)"}},
		{rule: "write:src/*", deny: []any{"Edit(src/*)"}, partial: true},
		{rule: "write:src/gen*", deny: []any{"Edit(src/gen*)"}, partial: true},
		{rule: "write:src/*.go", allow: []any{"Edit(src/*.go)"}, deny: []any{"Edit(src/*.go)"}},
		{rule: "write:**/Makefile", allow: []any{"Edit(**/Makefile)"}, deny: []any{"Edit(**/Makefile)"}},
		{rule: "read:a(b)/c", deny: []any{"Read(a(b?/c)"}, partial: true, denyPartial: true},
		{rule: "mcp:jira_eu/get_*", allow: []any{"mcp__jira_eu__get_*"}, deny: []any{"mcp__jira_eu__get_*"}},
		{rule: "mcp:jira.eu/*", deny: []any{"mcp__jira_eu__*"}, partial: true, denyPartial: true},
		{rule: "mcp:jira/get.*", deny: []any{"mcp__jira__get_*"}, partial: true, denyPartial: true},
		{rule: "mcp:*/get.x", deny: []any{"mcp__*__get_x"}, partial: true, denyPartial: true},
		{rule: "mcp:*/*", deny: []any{"mcp__*"}, partial: true},
		{rule: "mcp:*/delete_*", deny: []any{"mcp__*__delete_*"}, partial: true},
	} {
		t.Run(tc.rule, func(t *testing.T) {
			for list, want := range map[string][]any{"allow": tc.allow, "deny": tc.deny} {
				rule, _ := json.Marshal(tc.rule)
				r := mustCompile(t, emit.Machine, `"permissions":{"`+list+`":[`+string(rule)+`]}`)
				perms, _ := r.files[ManagedFile]["permissions"].(map[string]any)
				got, _ := perms[list].([]any)
				assert.Equal(t, want, got, list)
				warns := tc.partial
				if list == "deny" {
					warns = tc.denyPartial
				}
				code := emit.WarnPartial
				if want == nil {
					code = emit.WarnNotWritten
				}
				assert.Equal(t, warns, slices.Contains(r.warnings[emit.Field("permissions."+list)], code), "%s: %s", list, r.messages)
			}
		})
	}
}

var noMods = map[string]any{"cc-plugin-sec-default@builtin": map[string]any{"options": map[string]any{"allowManagedModsOnly": true}}}

// Locked MCP servers or permissions block the user's mods. Without a lock
// they stay, with a warning where the user cannot lift the policy's rules.
func TestMods(t *testing.T) {
	const blocked, open = "block every Claude Code mod", "can still install Claude Code mods"
	for sections, message := range map[string]string{
		`"mcp":{"enforcement":"lock","allow":[]}`:                                                          blocked,
		`"mcp":{"enforcement":"lock","deny":[{"name":"a"}]}`:                                               blocked,
		`"mcp":{"enforcement":"lock","required":[{"name":"a","url":"https://a/mcp"}]}`:                     blocked,
		`"permissions":{"enforcement":"lock","allow":["shell:ls"]}`:                                        blocked,
		`"mcp":{"deny":[{"name":"a"}]},"permissions":{"enforcement":"lock"}`:                               blocked,
		`"sandbox":{"enforcement":"lock","mode":"workspace_write"}`:                                        blocked,
		`"sandbox":{"enforcement":"lock","mode":"read_only"},"hooks":{"enforcement":"lock","commands":[]}`: blocked,
		`"sandbox":{"mode":"workspace_write"}`:                                                             open,
		`"sandbox":{"mode":"workspace_write"},"hooks":{"enforcement":"lock","commands":[]}`:                "",
		`"sandbox":{"enforcement":"lock","mode":"off"}`:                                                    "", // no sandbox
		`"mcp":{"deny":[{"name":"a"}]}`:                                                                    open,
		`"permissions":{"ask":["shell:a"]}`:                                                                open,
		`"permissions":{"deny":["shell:a"]},"hooks":{"commands":[{"event":"stop","command":"x"}]}`:         open,
		`"permissions":{"deny":["shell:a"]},"hooks":{"enforcement":"lock","commands":[]}`:                  "", // blocks them too
		`"permissions":{"deny":["shell:a"]},"tool_rules":{"enforcement":"lock","rules":[]}`:                "",
		`"mcp":{"allow":[{"url":"https://a/*"}],"deny":[]},"permissions":{"allow":["shell:ls"]}`:           "",
		`"mcp":{"enforcement":"lock"},"models":{"enforcement":"lock","allow":["m"]}`:                       "",
	} {
		for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
			r := mustCompile(t, d, sections)
			want := message
			if d == emit.User {
				want = "" // the client ignores the setting there
			}
			for _, m := range []string{blocked, open} {
				assert.Equal(t, m == want, strings.Contains(r.messages, m), "%s %s: %s", d, sections, m)
			}
			main := map[emit.Delivery]string{emit.Machine: ManagedFile, emit.Served: ServedFile, emit.User: UserFile}[d]
			for name, f := range r.files {
				if want == blocked && (name == main || d == emit.Machine) {
					assert.Equal(t, noMods, f["pluginConfigs"], "%s %s %s", d, sections, name)
				} else {
					assert.NotContains(t, f, "pluginConfigs", "%s %s %s", d, sections, name)
				}
			}
		}
	}
}

// Claude Code takes one of name, URL and command per entry, and any name in the
// denylist.
func TestMCPEntries(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[{"name":"a","url":"https://a.corp/mcp"},{"name":"b.c","command":["run","a"]}],"deny":[{"name":"claude.ai Slack"}]}`)
	assert.Equal(t, []any{
		map[string]any{"serverUrl": "https://a.corp/mcp"}, map[string]any{"serverCommand": []any{"run", "a"}},
	}, r.files[ManagedFile]["allowedMcpServers"])
	assert.Equal(t, []any{map[string]any{"serverName": "claude.ai Slack"}}, r.files[ManagedFile]["deniedMcpServers"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, r.warnings["mcp.allow"])
	assert.Contains(t, r.messages, "but not the name next to it")
	assert.Empty(t, r.warnings["mcp.deny"])
}

// A locked section that sets nothing still locks what it can, and is in a
// warning where that is nothing.
func TestEmptyLockedSections(t *testing.T) {
	const sections = `"permissions":{"enforcement":"lock"},"mcp":{"enforcement":"lock"},"models":{"enforcement":"lock"},"headers":{"enforcement":"lock"}`
	r := mustCompile(t, emit.Machine, sections)
	nothing := []emit.WarningCode{emit.WarnNotWritten}
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"": {emit.WarnRequires}, "mcp": nothing, "models": nothing, "headers": nothing}, r.warnings)
	assert.Equal(t, map[string]any{
		"allowManagedPermissionRulesOnly": true,
		"permissions":                     map[string]any{"disableBypassPermissionsMode": "disable"},
		"pluginConfigs":                   noMods,
	}, r.files[ManagedFile])
	cannot := []emit.WarningCode{emit.WarnUnsupported}
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"permissions": cannot, "mcp": cannot, "models": cannot, "headers": cannot},
		mustCompile(t, emit.User, sections).warnings)
}

// Nothing in the user's own file claims to lock, or is a setting the client
// only reads from managed settings.
func TestUserDelivery(t *testing.T) {
	r := mustCompile(t, emit.User, `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/x"}},
		"credential":{"enforcement":"lock","mode":"helper"},
		"models":{"enforcement":"lock","allow":["m"],"deny":["n"]},
		"mcp":{"enforcement":"lock","allow":[],"required":[{"name":"a","url":"https://a"}]},
		"hooks":{"enforcement":"lock","commands":[]},
		"client_version":{"enforcement":"lock","min":"2.1.300"},
		"sandbox":{"enforcement":"lock","mode":"workspace_write"},
		"headers":{"enforcement":"lock","hints":true}`)
	assert.Equal(t, map[string]any{
		"env": map[string]any{"ANTHROPIC_BASE_URL": "https://gw/x", "CLAUDE_CODE_GATEWAY_HINT_HEADERS": "1"}, "apiKeyHelper": helper,
		"availableModels": []any{"m"}, "allowedMcpServers": []any{}, "sandbox": map[string]any{"enabled": true},
	}, r.files[UserFile])
	assert.Contains(t, r.warnings["credential.mode"], emit.WarnRequires)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, r.warnings["models.deny"])
	for _, f := range []emit.Field{"gateway.base_urls.anthropic", "credential.mode", "models.allow", "mcp.allow", "hooks.commands", "sandbox.mode", "headers.hints"} {
		assert.Contains(t, r.warnings[f], emit.WarnNotLockable, f)
	}
}

// managedOnly matches how the vendor's schema says that a setting does
// nothing in the user's own file.
var managedOnly = regexp.MustCompile(`(?i)\((admin/|windows )?managed settings?\b|(only honored|honored only) (from|at) (the )?(managed|mdm)\b`)

// Nothing the vendor's schema calls a managed setting is in the user's file,
// whatever the policy sets.
func TestUserFileHasNoManagedSettings(t *testing.T) {
	type schema struct {
		Description string
		Properties  map[string]json.RawMessage
	}
	var only []string
	var walk func(prefix string, raw json.RawMessage)
	walk = func(prefix string, raw json.RawMessage) {
		var s schema
		if json.Unmarshal(raw, &s) != nil {
			return // true or false
		}
		if prefix != "" && managedOnly.MatchString(s.Description) {
			only = append(only, prefix)
			return
		}
		for name, p := range s.Properties {
			walk(strings.TrimPrefix(prefix+"."+name, "."), p)
		}
	}
	raw, err := os.ReadFile("../../vendorschema/claude-code/schema.json")
	require.NoError(t, err)
	walk("", raw)
	require.Contains(t, only, "requiredMinimumVersion")
	require.Contains(t, only, "sandbox.network.allowManagedDomainsOnly")
	// The schema is older than the vendor's documentation here, which has it
	// in user settings since 2.1.295:
	// https://code.claude.com/docs/en/claude-apps-gateway#set-the-gateway-url-in-user-settings
	const login = "forceLoginGatewayUrl"
	require.Contains(t, only, login, "the schema has caught up: remove the exception")
	for _, u := range uncovered {
		only = append(only, u.Setting) // none of them is for the user
	}

	raw, err = os.ReadFile("testdata/claude-code-2/full-machine/policy.json")
	require.NoError(t, err)
	for _, mode := range []string{"gateway_login", "helper", "oauth", "static"} {
		var policy map[string]any
		require.NoError(t, json.Unmarshal(raw, &policy))
		delete(policy, "schema_version")
		policy["credential"] = map[string]any{"mode": mode}
		for _, section := range policy {
			section.(map[string]any)["enforcement"] = "lock"
		}
		sections, err := json.Marshal(policy)
		require.NoError(t, err)
		user := mustCompile(t, emit.User, strings.Trim(string(sections), "{}")+"}").files[UserFile]
		for _, setting := range only {
			if _, ok := vendorschema.Lookup(user, setting); ok && setting != login {
				t.Errorf("%s: the user's file has %s", mode, setting)
			}
		}
	}
}

// The user's own file can hold the gateway login, and the result says where
// that works.
func TestUserGatewayLogin(t *testing.T) {
	r := mustCompile(t, emit.User, `"credential":{"mode":"gateway_login"}`)
	assert.Equal(t, map[string]any{"forceLoginMethod": "gateway", "forceLoginGatewayUrl": signIn}, r.files[UserFile])
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"credential.mode": {emit.WarnRequires}}, r.warnings)
	assert.Contains(t, r.messages, "without managed settings")
}

func TestPartialValues(t *testing.T) {
	for _, tc := range []struct {
		name, sections, message string
		field                   emit.Field
		nothing                 bool // nothing of the value is written
	}{
		{"alias the client ignores", `"models":{"enforcement":"lock","allow":["best","m"]}`, `"best"`, "models.allow", false},
		{"default the client would choose", `"models":{"default":"best"}`, `"best"`, "models.default", true},
		{"denied prefix of an allowed model", `"models":{"enforcement":"lock","allow":["claude-opus-5-6"],"deny":["claude-opus-5"]}`, "claude-opus-5-6", "models.deny", false},
		{"shortest denied prefix only", `"models":{"enforcement":"lock","allow":["a-b-c"],"deny":["a-b","a"]}`, `"a"`, "models.deny", false},
		{"model URL that the login replaces", `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/x"}},"credential":{"enforcement":"lock","mode":"gateway_login"}`, "not to this one", "gateway.base_urls.anthropic", true},
		{"dotted name", `"mcp":{"enforcement":"lock","allow":[{"name":"a.b"},{"url":"https://a"},{"command":["x"]}]}`, "no dot", "mcp.allow", false},
		{"variable in a URL", `"mcp":{"enforcement":"lock","allow":[],"deny":[{"url":"https://a/${HOME}"}]}`, "expand", "mcp.deny", true},
		{"required command", `"mcp":{"required":[{"name":"a","command":["x"]}]}`, "https URL", "mcp.required", true},
		{"required http", `"mcp":{"required":[{"name":"a","url":"http://localhost"}]}`, "https URL", "mcp.required", true},
		{"no key to write", `"credential":{"enforcement":"lock","mode":"static"}`, "the user sets the key", "credential.mode", true},
		{"no hooks", `"hooks":{"commands":[]}`, "no command to write", "hooks.commands", true},
		{"no sandbox", `"sandbox":{"mode":"off"}`, "default", "sandbox.mode", true},
		{"networks without login", `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://a"},"internal_networks":["11.0.0.0/8"]}`, "gateway login", "gateway.internal_networks", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := mustCompile(t, emit.Machine, tc.sections)
			code := emit.WarnPartial
			if tc.nothing {
				code = emit.WarnNotWritten
			}
			delete(r.warnings, "") // those of a locked gateway
			assert.Equal(t, map[emit.Field][]emit.WarningCode{tc.field: {code}}, r.warnings)
			assert.Contains(t, r.messages, tc.message)
		})
	}
	// One usable entry is enough for a partial result.
	for f, section := range map[emit.Field]string{
		"mcp.deny":         `"mcp":{"deny":[{"url":"https://a/${HOME}"},{"name":"a"}]}`,
		"mcp.required":     `"mcp":{"required":[{"name":"a","command":["x"]},{"name":"b","url":"https://b"}]}`,
		"permissions.deny": `"permissions":{"deny":["shell:command:rm *","shell:rm *"]}`,
	} {
		assert.Contains(t, mustCompile(t, emit.Machine, section).warnings[f], emit.WarnPartial, f)
	}
	const gateway = `"gateway":{"base_urls":{"anthropic":"https://gw/x"}}`
	r := mustCompile(t, emit.Machine, gateway+`,"headers":{"enforcement":"lock","project":true}`, func(in *emit.Input) { in.Project = "" })
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["headers.project"])
	assert.Contains(t, r.messages, "not for one project")
	assert.NotContains(t, r.files[ManagedFile]["env"], "ANTHROPIC_CUSTOM_HEADERS")
	_, err := compile(t, emit.Machine, gateway+`,"headers":{"project":true}`, func(in *emit.Input) { in.Project = "A\nX-Evil: 1" })
	assert.ErrorContains(t, err, "header")
}

// The lists leave out a URL or command with ${...}, with a warning. A policy that
// enforces the deny list is refused.
func TestMCP_Variables(t *testing.T) {
	for _, entry := range []string{`{"url":"https://a/${X}/*"}`, `{"url":"https://a/${X:-b}"}`, `{"command":["npx","${X}"]}`, `{"command":["npx","--a=${X:-b}"]}`} {
		r := mustCompile(t, emit.Machine, `"mcp":{"allow":[`+entry+`,{"url":"https://b/*"}]}`)
		assert.Equal(t, []any{map[string]any{"serverUrl": "https://b/*"}}, r.files[ManagedFile]["allowedMcpServers"], entry)
		assert.Contains(t, r.warnings["mcp.allow"], emit.WarnPartial, entry)

		r = mustCompile(t, emit.Machine, `"mcp":{"deny":[`+entry+`,{"url":"https://b/*"}]}`)
		assert.Equal(t, []any{map[string]any{"serverUrl": "https://b/*"}}, r.files[ManagedFile]["deniedMcpServers"], entry)
		assert.Contains(t, r.warnings["mcp.deny"], emit.WarnPartial, entry)
		_, err := compile(t, emit.Machine, `"mcp":{"enforcement":"lock","deny":[`+entry+`]}`)
		assert.ErrorContains(t, err, emittest.Unenforced, entry)
	}
	r := mustCompile(t, emit.Machine, `"mcp":{"deny":[{"url":"https://a/$X"},{"command":["npx","$X"]},{"name":"${X}"}]}`)
	assert.Equal(t, []any{map[string]any{"serverUrl": "https://a/$X"}, map[string]any{"serverCommand": []any{"npx", "$X"}}, map[string]any{"serverName": "${X}"}},
		r.files[ManagedFile]["deniedMcpServers"], "these are taken as they are")
}

// A name in the allowlist holds nobody back, unless the list also has both
// URLs and commands.
func TestAllowedNames(t *testing.T) {
	for more, want := range map[string]struct {
		code    emit.WarningCode
		message string
	}{
		``:                                       {emit.WarnNotEnforced, "can give any server an allowed name"},
		`,{"url":"https://a"}`:                   {emit.WarnNotEnforced, "can give any local server an allowed name"},
		`,{"command":["x"]}`:                     {emit.WarnNotEnforced, "can give any remote server an allowed name"},
		`,{"url":"https://a"},{"command":["x"]}`: {emit.WarnPartial, "ignores the names"},
	} {
		r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","allow":[{"name":"a"}`+more+`]}`)
		assert.Equal(t, []emit.WarningCode{want.code}, r.warnings["mcp.allow"], more)
		assert.Contains(t, r.messages, want.message, more)
	}
}

// A locked list or gateway that Claude Code could not enforce is refused.
func TestRefusesWhatWouldNotLock(t *testing.T) {
	const openAI = `"gateway":{"enforcement":"%s","base_urls":{"openai":"https://gw/o"}}`
	unsupported := map[emit.Field][]emit.WarningCode{"gateway.base_urls.openai": {emit.WarnUnsupported}}
	for _, tc := range []struct {
		sections, message string
		served            bool                              // refused as served settings too
		warnings          map[emit.Field][]emit.WarningCode // of that field, when nothing is locked
	}{
		{`"models":{"enforcement":"%s","allow":["best","opusplan"]}`, "models.allow: Claude Code ignores every name in it (best, opusplan)", true,
			map[emit.Field][]emit.WarningCode{"models.allow": {emit.WarnNotWritten, emit.WarnNotWritten, emit.WarnNotWritten, emit.WarnAlwaysLocked}}},
		{`"models":{"enforcement":"%s","deny":["best","m"]}`, `models.deny: Claude Code ignores the entry "best"`, true,
			map[emit.Field][]emit.WarningCode{"models.deny": {emit.WarnPartial, emit.WarnAlwaysLocked}}},
		{`"mcp":{"enforcement":"%s","deny":[{"url":"https://a/${HOME}"},{"name":"a"}]}`, "mcp.deny: https://a/${HOME} is left out", true,
			map[emit.Field][]emit.WarningCode{"mcp.deny": {emit.WarnPartial, emit.WarnNotEnforced, emit.WarnAlwaysLocked}}},
		{`"permissions":{"enforcement":"%s","deny":["shell:rm *","shell:a:b"]}`, "permissions.deny: shell:a:b: left out", true,
			map[emit.Field][]emit.WarningCode{"permissions.deny": {emit.WarnPartial, emit.WarnAlwaysLocked}}},
		{`"permissions":{"enforcement":"%s","ask":["shell:)"]}`, "permissions.ask: shell:): left out", true,
			map[emit.Field][]emit.WarningCode{"permissions.ask": {emit.WarnNotWritten}}},
		// Served settings always use the gateway login.
		{openAI, "no Anthropic base URL", false, unsupported},
		{openAI + `,"credential":{"mode":"static"}`, "no Anthropic base URL", false, unsupported},
		{openAI + `,"credential":{"mode":"helper"}`, "no Anthropic base URL", false, unsupported},
	} {
		locked := fmt.Sprintf(tc.sections, "lock")
		_, err := compile(t, emit.Machine, locked)
		assert.ErrorContains(t, err, tc.message, locked)
		if tc.served {
			_, err = compile(t, emit.Served, locked)
			assert.ErrorContains(t, err, tc.message, locked)
		} else {
			// Served settings work, but a policy helper gets the machine's.
			assert.Contains(t, mustCompile(t, emit.Served, locked).warnings[""], emit.WarnRequires, locked)
			assert.NotContains(t, mustCompile(t, emit.Served, fmt.Sprintf(tc.sections, "default")).warnings[""], emit.WarnRequires, tc.sections)
		}
		r := mustCompile(t, emit.Machine, fmt.Sprintf(tc.sections, "default"))
		for f, codes := range tc.warnings {
			assert.Equal(t, codes, r.warnings[f], tc.sections)
		}
		mustCompile(t, emit.User, locked) // which locks nothing
	}
	// With the gateway login, the sign-in URL is the gateway's.
	r := mustCompile(t, emit.Machine, `"gateway":{"enforcement":"lock","base_urls":{"openai":"https://gw/o"}},"credential":{"mode":"gateway_login"}`)
	assert.Equal(t, []any{"gateway"}, r.files[ManagedFile]["allowedProviders"])
	r = mustCompile(t, emit.Served, `"gateway":{"enforcement":"lock","base_urls":{"openai":"https://gw/o"}},"credential":{"mode":"gateway_login"}`)
	assert.NotContains(t, r.warnings[""], emit.WarnRequires)
	// What an allowlist blocks anyway need not be denied.
	for f, sections := range map[emit.Field]string{
		"models.deny": `"models":{"enforcement":"lock","allow":["m"],"deny":["best"]}`,
		"mcp.deny":    `"mcp":{"enforcement":"lock","allow":[],"deny":[{"url":"https://a/${HOME}"}]}`,
	} {
		assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, mustCompile(t, emit.Machine, sections).warnings[f], f)
	}
}

// The headers only go to a gateway.
func TestHeadersNeedAGateway(t *testing.T) {
	const headers = `,"headers":{"enforcement":"lock","project":true,"agent_type":true}`
	for sections, sent := range map[string]bool{
		`"gateway":{"base_urls":{"anthropic":"https://gw/x"}}`: true,
		`"credential":{"mode":"gateway_login"}`:                true,
		`"gateway":{"base_urls":{"openai":"https://gw/o"}}`:    false,
		`"credential":{"mode":"static"}`:                       false,
	} {
		r := mustCompile(t, emit.Machine, sections+headers)
		env, _ := r.files[ManagedFile]["env"].(map[string]any)
		if sent {
			assert.Equal(t, headerProject+": ACME\n"+authidentity.HeaderAgentType+": "+AgentType, env["ANTHROPIC_CUSTOM_HEADERS"], sections)
			for _, f := range []emit.Field{"headers.project", "headers.agent_type"} {
				assert.NotContains(t, r.warnings, f, sections)
			}
			continue
		}
		assert.NotContains(t, env, "ANTHROPIC_CUSTOM_HEADERS", sections)
		for _, f := range []emit.Field{"headers.project", "headers.agent_type"} {
			assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings[f], sections)
		}
	}
}

// The gateway login fixes the URL, also where the policy only sets a default.
func TestLoginFixesTheURL(t *testing.T) {
	const field = "gateway.base_urls.anthropic"
	const sections = `"gateway":{"enforcement":"%s","base_urls":{"anthropic":"` + signIn + `"}},"credential":{"enforcement":"lock","mode":"gateway_login"}`
	for _, d := range []emit.Delivery{emit.Machine, emit.Served} {
		assert.Equal(t, []emit.WarningCode{emit.WarnAlwaysLocked}, mustCompile(t, d, fmt.Sprintf(sections, "default")).warnings[field], d)
		assert.NotContains(t, mustCompile(t, d, fmt.Sprintf(sections, "lock")).warnings, emit.Field(field), d)
	}
	assert.NotContains(t, mustCompile(t, emit.User, fmt.Sprintf(sections, "default")).warnings, emit.Field(field))
}

// A server that is also denied would look set up and never load.
func TestRequiredAndDenied(t *testing.T) {
	const required = `"required":[{"name":"a","url":"https://a.corp/mcp"},{"name":"b","url":"https://b.corp/mcp"}]`
	servers := func(r result) any { return r.files[ManagedFile]["managedMcpServers"] }
	b := map[string]any{"b": map[string]any{"type": "http", "url": "https://b.corp/mcp"}}
	for _, deny := range []string{`{"name":"a"}`, `{"url":"https://a.corp/*"}`, `{"url":"https://a.corp"}`} {
		r := mustCompile(t, emit.Machine, `"mcp":{"deny":[`+deny+`],`+required+`}`)
		assert.Equal(t, b, servers(r), deny)
		assert.Equal(t, []emit.WarningCode{emit.WarnPartial}, r.warnings["mcp.required"], deny)
		assert.Contains(t, r.messages, "The server a is left out", deny)
	}
	r := mustCompile(t, emit.Machine, `"mcp":{"deny":[{"url":"https://*"}],`+required+`}`)
	assert.Nil(t, servers(r))
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten, emit.WarnNotWritten}, r.warnings["mcp.required"])
}

func TestDeniedNames(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock","deny":[{"name":"claude.ai"},{"name":"a"},{"url":"https://a/*"},{"command":["x","y"]}]}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, r.warnings["mcp.deny"], "the user picks the name")
	assert.Equal(t, []any{
		map[string]any{"serverName": "claude.ai"}, map[string]any{"serverName": "a"},
		map[string]any{"serverUrl": "https://a/*"}, map[string]any{"serverCommand": []any{"x", "y"}},
	}, r.files[ManagedFile]["deniedMcpServers"])
	for _, bad := range []string{`{}`, `["a"]`, `[{}]`, `[{"serverName":"a","serverUrl":"b"}]`, `[{"serverName":" a"}]`, `[{"serverName":""}]`, `[{"serverCommand":[]}]`, `[{"name":"a"}]`} {
		var v any
		require.NoError(t, json.Unmarshal([]byte(bad), &v))
		assert.Error(t, checkDenied(v), bad)
	}
}

// A locked sandbox sets every setting the user could otherwise loosen it
// with, and says what stays open.
func TestLockedSandbox(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"workspace_write"}`)
	assert.Equal(t, map[string]any{
		"enabled": true, "failIfUnavailable": true, "allowUnsandboxedCommands": false,
		"enableWeakerNestedSandbox": false, "enableWeakerNetworkIsolation": false, "allowAppleEvents": false,
		"allowNestedUserNamespaces": false, "allowNewRepositories": false,
		"filesystem": map[string]any{"disabled": false},
		"network":    map[string]any{"allowAllUnixSockets": false, "allowLocalBinding": false},
	}, r.files[ManagedFile]["sandbox"])
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"": {emit.WarnRequires}, "sandbox.mode": {emit.WarnNotLockable, emit.WarnRequires}}, r.warnings)

	r = mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"off"}`)
	assert.Empty(t, r.files[ManagedFile])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable, emit.WarnNotWritten}, r.warnings["sandbox.mode"])
	r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"off"}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["sandbox.mode"])
	r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"off","network":{"allow":[]}}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, r.warnings["sandbox.network.allow"])
	assert.Contains(t, r.messages, "sandbox is off")
	r = mustCompile(t, emit.Machine, `"sandbox":{"mode":"workspace_write"}`)
	assert.Equal(t, map[string]any{"enabled": true}, r.files[ManagedFile]["sandbox"])
	assert.Equal(t, []emit.WarningCode{emit.WarnAlwaysLocked}, r.warnings["sandbox.mode"])
	r = mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"read_only"}`)
	assert.Contains(t, r.warnings["sandbox.mode"], emit.WarnNotEnforced)

	r = mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"workspace_write","network":{"deny":["a.com"]}}`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["sandbox.network.deny"])
	r = mustCompile(t, emit.Machine, `"sandbox":{"enforcement":"lock","mode":"workspace_write","network":{"allow":[],"deny":["a.com"]}}`)
	assert.NotContains(t, r.warnings, emit.Field("sandbox.network.deny"))
}

// What managed settings always enforce, even if the policy only wants a
// default.
func TestDefaultsTheUserCannotChange(t *testing.T) {
	const sections = `"hooks":{"commands":[{"event":"stop","command":"x"}]},"permissions":{"allow":["shell:ls"],"ask":["shell:a"],"deny":["shell:b"]}`
	always := []emit.WarningCode{emit.WarnAlwaysLocked}
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"": {emit.WarnRequires}, "hooks.commands": always, "permissions.ask": always, "permissions.deny": always},
		mustCompile(t, emit.Machine, sections).warnings)
	assert.Empty(t, mustCompile(t, emit.User, sections).warnings)

	// Locked tool rules keep the user's own hooks out too.
	const both = `"hooks":{"enforcement":%q,"commands":[{"event":"stop","command":"x"}]},"tool_rules":{"enforcement":%q,"rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]}`
	const own, none = "only add their own", "nor add their own"
	for _, tt := range []struct{ hooks, rules, want string }{{"default", "default", own}, {"default", "lock", none}, {"lock", "default", ""}, {"lock", "lock", ""}} {
		r := mustCompile(t, emit.Machine, fmt.Sprintf(both, tt.hooks, tt.rules))
		var codes []emit.WarningCode
		if tt.want != "" {
			codes = always
		}
		assert.Equal(t, codes, r.warnings["hooks.commands"], tt)
		for _, text := range []string{own, none} {
			assert.Equal(t, text == tt.want, strings.Contains(r.messages, text), "%s: %s", tt, text)
		}
	}
}

// Telemetry that is off, or logs no prompts, says so: the user's environment
// must not turn it on.
func TestTelemetry(t *testing.T) {
	env := func(sections string) any {
		return mustCompile(t, emit.Machine, `"telemetry":{"enforcement":"lock",`+sections+`}`).files[ManagedFile]["env"]
	}
	assert.Equal(t, map[string]any{"CLAUDE_CODE_ENABLE_TELEMETRY": "0"}, env(`"enabled":false`))
	r := mustCompile(t, emit.Machine, `"telemetry":{"enforcement":"lock","enabled":false,"endpoint":"https://o","log_prompts":true}`)
	assert.Equal(t, map[string]any{"env": map[string]any{"CLAUDE_CODE_ENABLE_TELEMETRY": "0"}}, r.files[ManagedFile])
	notWritten := []emit.WarningCode{emit.WarnNotWritten}
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"telemetry.endpoint": notWritten, "telemetry.log_prompts": notWritten}, r.warnings)
	r = mustCompile(t, emit.Machine, `"telemetry":{"enforcement":"lock","enabled":true}`)
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"telemetry.enabled": {emit.WarnRequires}}, r.warnings)
	assert.NotContains(t, r.files[ManagedFile]["env"], "OTEL_EXPORTER_OTLP_ENDPOINT")
	assert.Equal(t, "0", env(`"enabled":true,"endpoint":"https://o"`).(map[string]any)["OTEL_LOG_USER_PROMPTS"])
	assert.Equal(t, "1", env(`"enabled":true,"endpoint":"https://o","log_prompts":true`).(map[string]any)["OTEL_LOG_USER_PROMPTS"])
}

// After the gateway login, telemetry only leaves the client for an endpoint
// that Studio serves and that the client accepts. Anything else is left out,
// with a warning.
func TestTelemetryAfterGatewayLogin(t *testing.T) {
	const login = `"credential":{"enforcement":"lock","mode":"gateway_login"},"telemetry":{"enforcement":"lock","log_prompts":true,`
	own := strings.TrimSuffix(signIn, "/x/claude-code")
	for _, tc := range []struct {
		delivery        emit.Delivery
		telemetry, says string
	}{
		{emit.Served, `"enabled":true,"endpoint":"https://otel:4318"`, ""},
		{emit.Served, `"enabled":true,"endpoint":"https://otel/a/b"`, ""},
		{emit.Served, `"enabled":true,"endpoint":"http://localhost:4318"`, ""},
		{emit.Served, `"enabled":true,"endpoint":"http://127.0.0.1:4318"`, ""},
		{emit.Served, `"enabled":true,"endpoint":"http://otel:4318"`, "has to use https"},
		{emit.Served, `"enabled":true,"endpoint":"` + own + `/otel"`, "on another host than the gateway"},
		{emit.Served, `"enabled":true,"endpoint":"` + own + `:4318"`, "on another host than the gateway"},
		{emit.Served, `"enabled":true`, "Add an endpoint"},
		{emit.Machine, `"enabled":true,"endpoint":"https://otel:4318"`, "where the policy is assigned"},
		{emit.User, `"enabled":true,"endpoint":"https://otel:4318"`, "where the policy is assigned"},
		{emit.Machine, `"enabled":true,"endpoint":"http://otel:4318"`, "has to use https"},
	} {
		t.Run(string(tc.delivery)+" "+tc.telemetry, func(t *testing.T) {
			r := mustCompile(t, tc.delivery, login+tc.telemetry+`}`)
			var with []string
			for name, file := range r.files {
				if env, _ := file["env"].(map[string]any); env["CLAUDE_CODE_ENABLE_TELEMETRY"] != nil || env["OTEL_EXPORTER_OTLP_ENDPOINT"] != nil {
					with = append(with, name)
				}
			}
			if tc.says == "" {
				assert.Equal(t, []string{ServedFile}, with)
				assert.Contains(t, r.warnings["telemetry.endpoint"], emit.WarnRequires, "the developer's approval")
				assert.NotContains(t, r.warnings, emit.Field("telemetry.enabled"))
				return
			}
			assert.Empty(t, with)
			assert.Contains(t, r.messages, tc.says)
			for _, f := range []emit.Field{"telemetry.enabled", "telemetry.log_prompts"} {
				assert.Contains(t, r.warnings[f], emit.WarnNotWritten, f)
			}
		})
	}
	r := mustCompile(t, emit.Served, `"telemetry":{"enforcement":"lock","enabled":false}`)
	assert.Equal(t, "0", r.files[ServedFile]["env"].(map[string]any)["CLAUDE_CODE_ENABLE_TELEMETRY"])
}

// Our own checks of the settings the vendor's schema does not cover.
func TestUncoveredChecks(t *testing.T) {
	check := map[string]func(any) error{}
	for _, u := range uncovered {
		check[u.Setting] = u.Check
	}
	for setting, values := range map[string]struct{ good, bad []string }{
		"allowedProviders":       {[]string{`["gateway"]`, `["customEndpoint","bedrock"]`}, []string{`[]`, `"gateway"`, `["Gateway"]`, `[1]`, `null`}},
		"managedSourcesBehavior": {[]string{`"merge"`}, []string{`"Merge"`, `true`}},
		"deniedModels":           {[]string{`["m"]`}, []string{`[]`, `[""]`, `"m"`}},
		"availableModelsMatch":   {[]string{`"exact"`}, []string{`"glob"`}},
		"gatewayInternalNetworks": {[]string{`["11.0.0.0/8"]`, `["11.0.0.0/8","12.0.0.0/8","13.1.0.0/16","14.1.1.1/32"]`}, []string{
			`[]`, `"11.0.0.0/8"`, `["11.0.0.0/8","12.0.0.0/8","13.0.0.0/8","14.0.0.0/8","15.0.0.0/8"]`, `["11.0.0.1/8"]`, `["11.0.0.0/7"]`,
			`["2001:db8::/32"]`, `["11.0.0.0/8","11.1.0.0/16"]`, `["10.1.0.0/16"]`, `["100.64.0.0/10"]`, `["203.0.113.0/24"]`, `["224.0.0.0/8"]`, `["198.18.0.0/16"]`,
		}},
		"sandbox.allowNestedUserNamespaces": {[]string{`false`}, []string{`true`, `"false"`, `null`}},
		"sandbox.allowNewRepositories":      {[]string{`false`}, []string{`true`}},
		"managedMcpServers": {[]string{`{"a":{"type":"http","url":"https://a"}}`}, []string{
			`{}`, `[]`, `{"a":{"type":"http","url":"http://a"}}`, `{"a.b":{"type":"http","url":"https://a"}}`, `{"a":{"type":"stdio","url":"https://a"}}`,
			`{"a":{"type":"http","url":"https://a/${X}"}}`, `{"a":{"type":"http","url":"https://a","headers":{}}}`,
		}},
	} {
		run := func(doc string) error {
			var v any
			require.NoError(t, json.Unmarshal([]byte(doc), &v))
			return check[setting](v)
		}
		for _, v := range values.good {
			assert.NoError(t, run(v), "%s %s", setting, v)
		}
		for _, v := range values.bad {
			assert.Error(t, run(v), "%s %s", setting, v)
		}
		delete(check, setting)
	}
	assert.Empty(t, check, "settings without a test")
	_, err := compile(t, emit.Machine, `"gateway":{"base_urls":{"anthropic":"https://a"},"internal_networks":["10.0.0.0/8"]},"credential":{"mode":"gateway_login"}`)
	assert.ErrorContains(t, err, "gatewayInternalNetworks", "refused when compiling, not on the developer's machine")
}

// inputs has one input per delivery, without a policy.
func inputs() []emit.Input {
	var inputs []emit.Input
	for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
		inputs = append(inputs, emit.Input{
			AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
			AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com",
			SignInURL: signIn, SignInAddrs: []netip.Addr{netip.MustParseAddr("10.1.2.3")},
		})
	}
	return inputs
}

func TestEmptyLists(t *testing.T) { emittest.EmptyLists(t, registry(t), inputs()...) }

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{
		Refusals: []string{"no Anthropic base URL", emittest.Unenforced},
		// Served settings always need the gateway login.
		Always: map[emit.Delivery][]emit.Field{emit.Served: {"credential.mode"}},
	}, inputs()...)
}

// The hook for tool rules is in the machine's files only, for every tool, and
// stops calls on a failure only if a rule says so.
func TestToolHook(t *testing.T) {
	const allow, deny = `{"id":"a","rule":"shell:rm *","outcome":"deny"}`, `{"id":"b","rule":"shell:rm *","outcome":"deny","on_unavailable":"deny"}`
	rules := func(enforcement, rules string) string {
		return `"tool_rules":{"enforcement":"` + enforcement + `","rules":[` + rules + `]}`
	}
	hook := func(program, onFailure string) []any {
		h := map[string]any{"type": "command", "command": program, "args": []any{"hook", "claude-code"}, "timeout": 10.0}
		if onFailure != "" {
			h["onFailure"] = onFailure
		}
		return []any{map[string]any{"hooks": []any{h}}}
	}
	unix, windows := toolrule.ProgramPath("linux"), toolrule.ProgramPath("windows")
	for sections, want := range map[string]string{
		rules("lock", deny): "block", rules("default", allow+","+deny): "block", rules("lock", allow): "continue", rules("default", ""): "continue",
		`"mcp":{"allow":[],"mode":"log_only"}`: "continue",
		`"mcp":{"allow":[]}`:                   "", `"permissions":{"deny":["shell:a"]}`: "",
	} {
		for _, platform := range []string{"", "linux", "macos", "windows"} {
			for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
				r := mustCompile(t, d, sections, func(in *emit.Input) { in.Platform = platform })
				assert.Equal(t, want == "block" && d != emit.User, strings.Contains(r.messages, emit.FailsClosedLater), sections, d)
				assert.Equal(t, want != "" && d != emit.User, strings.Contains(r.messages, emit.NewPackForHook), sections, d)
				for name, f := range r.files {
					at := fmt.Sprint(sections, platform, d, name)
					if want == "" || name == ServedFile || name == UserFile {
						assert.NotContains(t, f, "hooks", at)
						continue
					}
					program := unix
					if name == RegistryFile || name == ManagedFile && platform == "windows" {
						program = windows
					}
					assert.Equal(t, map[string]any{"PreToolUse": hook(program, want), "SessionStart": hook(program, "")}, f["hooks"], at)
				}
			}
		}
	}
	for _, d := range []emit.Delivery{emit.Machine, emit.Served} {
		r := mustCompile(t, d, rules("lock", allow))
		assert.Equal(t, true, r.files[ManagedFile]["allowManagedHooksOnly"], "another hook could change an allowed call")
		assert.NotContains(t, mustCompile(t, d, rules("default", allow)).files[ManagedFile], "allowManagedHooksOnly")
	}
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, mustCompile(t, emit.User, rules("lock", allow)).warnings[emit.ToolRules])
	// The policy's own commands run too.
	r := mustCompile(t, emit.Machine, rules("default", allow)+`,"hooks":{"commands":[{"event":"pre_tool_use","command":"audit"}]}`)
	for name, program := range map[string]string{ManagedFile: unix, RegistryFile: windows} {
		assert.Equal(t, append([]any{map[string]any{"hooks": []any{map[string]any{"type": "command", "command": "audit"}}}}, hook(program, "continue")...),
			r.files[name]["hooks"].(map[string]any)["PreToolUse"], name)
	}
}

func TestHookEvents(t *testing.T) { emittest.HookEvents(t, hookEvents) }

// The warning about calls that the hook cannot decide is there exactly if there
// is a server that its rules cannot tell about.
func TestLogOnlyMCP_NotEvaluable(t *testing.T) {
	const required = `,"required":[{"name":"wiki","url":"https://wiki.example.com/mcp"}]`
	for lists, want := range map[string]bool{
		`"allow":[]`:                false,
		`"allow":[{"name":"wiki"}]`: false,
		`"allow":[{"url":"https://wiki.example.com/mcp"}]`:                                       true,
		`"allow":[{"url":"https://wiki.example.com/mcp"}]` + required:                            true,
		`"allow":[{"name":"wiki","url":"https://wiki.example.com/mcp"}]`:                         true,
		`"allow":[{"name":"wiki","url":"https://wiki.example.com/mcp"}]` + required:              false,
		`"allow":[{"name":"wiki","url":"https://other.example.com/mcp"}]` + required:             false,
		`"allow":[{"name":"wiki","command":["wiki"]}]`:                                           true,
		`"deny":[{"command":["files"]}]` + required:                                              true,
		`"deny":[{"url":"https://wiki.example.com/*"}]` + required:                               true,
		`"allow":[{"name":"wiki","url":"https://wiki.example.com/mcp"},{"name":"b"}]` + required: false,
	} {
		p, err := agentpolicy.Parse([]byte(`{"schema_version":1,"mcp":{"mode":"log_only",` + lists + `}}`))
		require.NoError(t, err, lists)
		res, err := registry(t).Compile(emit.Input{Policy: p, AgentType: AgentType, Delivery: emit.Machine})
		require.NoError(t, err, lists)
		warned := slices.ContainsFunc(res.Warnings, func(w emit.Warning) bool {
			return w.Field == emit.MCPMode && w.Code == emit.WarnPartial && strings.Contains(w.Message, "not evaluable")
		})

		raw, err := json.Marshal(p.MCP)
		require.NoError(t, err)
		var hook toolrule.MCPRules
		require.NoError(t, json.Unmarshal(raw, &hook))
		open := hook.Server("wiki") == toolrule.MCPNotEvaluable || hook.Server("rogue") == toolrule.MCPNotEvaluable
		assert.Equal(t, want, open, "the hook: %s", lists)
		assert.Equal(t, want, warned, "the warning: %s", lists)
	}
}
