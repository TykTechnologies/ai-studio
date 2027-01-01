package copilot

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TykTechnologies/midsommar/v2/models"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/emit/emittest"
	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
	"github.com/TykTechnologies/midsommar/v2/services/projects"
)

func registry(t *testing.T) *emit.Registry {
	t.Helper()
	r, err := emit.NewRegistry(Emitter{})
	require.NoError(t, err)
	return r
}

func TestGolden(t *testing.T) { emittest.Golden(t, registry(t), "testdata") }

func TestEmptyLists(t *testing.T) {
	emittest.EmptyLists(t, registry(t), input(emit.Machine), input(emit.User))
}

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{Refusals: []string{emittest.Unenforced}}, input(emit.Machine), input(emit.User))
}

const gw = `"gateway":{"enforcement":"lock","base_urls":{"openai_responses":"https://gw/v1"}}`

type object = map[string]any

type result struct {
	raw      []emit.File
	files    map[string]object
	warnings map[emit.Field][]emit.WarningCode
	messages string
}

func input(d emit.Delivery) emit.Input {
	return emit.Input{
		AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
		AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com",
	}
}

func compile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) (result, error) {
	t.Helper()
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1,` + sections + `}`))
	require.NoError(t, err)
	in := input(d)
	in.Policy = p
	for _, f := range change {
		f(&in)
	}
	res, err := registry(t).Compile(in)
	if err != nil {
		return result{}, err
	}
	out := result{raw: res.Files, files: map[string]object{}, warnings: map[emit.Field][]emit.WarningCode{}}
	for _, f := range res.Files {
		var m object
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

// The copied constants are Studio's own.
func TestConstants(t *testing.T) {
	assert.Equal(t, models.AgentTypeCopilot, AgentType)
	assert.Equal(t, projects.HeaderProject, headerProject)
}

// Studio does not serve Copilot its settings.
func TestNotServed(t *testing.T) {
	_, err := compile(t, emit.Served, gw)
	assert.ErrorContains(t, err, "no delivery")
}

// The files say that their schema is ours, not GitHub's.
func TestSchemaIsOurs(t *testing.T) {
	for d, policy := range map[emit.Delivery]string{
		emit.Machine: `"mcp":{"allow":[]}`,
		emit.User:    gw + `,"models":{"default":"m"},"mcp":{"required":[{"name":"a","command":["b"]}]}`,
	} {
		r := mustCompile(t, d, policy)
		require.NotEmpty(t, r.raw)
		for _, f := range r.raw {
			assert.Contains(t, f.Unchecked, "GitHub publishes no schema", f.Name)
		}
	}
}

func TestFormatsHaveAProvider(t *testing.T) {
	var formats, want []string
	for _, p := range providers {
		formats = append(formats, string(p.field()))
	}
	for _, f := range emit.Fields() {
		if c := (Emitter{}).Capabilities(emit.User)[f]; strings.HasPrefix(string(f), "gateway.base_urls.") && c.Support != emit.Unsupported {
			want = append(want, string(f))
		}
	}
	require.NotEmpty(t, want)
	assert.ElementsMatch(t, want, formats)
}

// The two things about Copilot that every admin has to know.
func TestRequiredWarnings(t *testing.T) {
	for _, d := range []emit.Delivery{emit.Machine, emit.User} {
		r := mustCompile(t, d, gw+`,"models":{"enforcement":"lock","allow":["m"]}`)
		assert.Contains(t, r.messages, "Copilot has no list of allowed models")
		assert.Equal(t, emit.WarnNotEnforced, r.warnings["models.allow"][0], d)
	}
	for credential, plain := range map[string]bool{"": true, `,"credential":{"mode":"static"}`: true, `,"credential":{"mode":"oauth"}`: true, `,"credential":{"mode":"helper"}`: false} {
		r := mustCompile(t, emit.User, gw+credential+`,"models":{"default":"m"}`)
		assert.Equal(t, plain, strings.Contains(r.messages, "in plain text"), credential)
	}
	// Any managed setting has an effect on other agents in VS Code.
	for policy, want := range map[string]bool{
		`"telemetry":{"enabled":false}`: true, `"mcp":{"allow":[]}`: true, `"permissions":{"enforcement":"lock"}`: true,
		`"sandbox":{"mode":"off"}`: false, gw: false,
	} {
		r := mustCompile(t, emit.Machine, policy)
		assert.Equal(t, want, slices.Contains(r.warnings[""], emit.WarnMayFail), policy)
		assert.Equal(t, want, strings.Contains(r.messages, "vscode.allowedHarnesses"), policy)
		assert.Equal(t, want, strings.Contains(r.messages, "not checked"), policy)
	}
	assert.NotContains(t, mustCompile(t, emit.User, gw).messages, "vscode.allowedHarnesses")
	assert.Contains(t, mustCompile(t, emit.User, gw).messages, "macOS and Windows are not checked")
	r := mustCompile(t, emit.Machine, `"tool_rules":{"enforcement":"lock","rules":[{"id":"a","rule":"shell:rm *","outcome":"deny"}]}`)
	assert.Contains(t, r.warnings["tool_rules.rules"], emit.WarnNotEnforced)
	assert.Contains(t, r.messages, "Tool rules do not apply to Copilot yet")
}

func TestGateway(t *testing.T) {
	one := func(r result) object {
		list, _ := r.files[ProvidersFile]["providers"].([]any)
		require.Len(t, list, 1)
		return list[0].(object)
	}
	r := mustCompile(t, emit.User, gw+`,"credential":{"mode":"helper"},"headers":{"project":true,"agent_type":true},"models":{"default":"a/b"}`)
	assert.Equal(t, object{
		"name": "tyk", "type": "openai", "wireApi": "responses", "baseUrl": "https://gw/v1",
		"apiKeyCommand": `tyk-ai token --agent copilot --studio "https://studio.example.com"`,
		"headers":       object{"X-Tyk-Project": "ACME", "X-Tyk-Agent-Type": "copilot"},
	}, one(r))
	assert.Equal(t, []any{object{"id": "a/b", "provider": "tyk"}}, r.files[ProvidersFile]["models"])
	assert.Equal(t, object{"model": "tyk/a/b"}, r.files[SettingsFile])

	assert.Equal(t, "printenv TYK_API_KEY", one(mustCompile(t, emit.User, gw+`,"credential":{"mode":"static"}`))["apiKeyCommand"])
	for _, mode := range []string{"gateway_login", "oauth"} {
		r = mustCompile(t, emit.User, gw+`,"credential":{"mode":"`+mode+`"}`)
		assert.NotContains(t, one(r), "apiKeyCommand")
		assert.Contains(t, r.warnings["credential.mode"], emit.WarnNotWritten, mode)
	}

	// Without models, the user has to add them.
	assert.Contains(t, r.messages, "The policy names no model")
	assert.NotContains(t, r.files[ProvidersFile], "models")

	// Each model is at one provider.
	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"anthropic":"https://gw/a/","openai":"https://gw/o"}},"models":{"allow":["claude-x","gpt-y"],"default":"claude-x"}`)
	assert.Equal(t, []any{object{"id": "claude-x", "provider": "tyk-anthropic"}, object{"id": "gpt-y", "provider": "tyk-chat"}}, r.files[ProvidersFile]["models"])
	assert.Equal(t, object{"model": "tyk-anthropic/claude-x"}, r.files[SettingsFile])
	assert.Contains(t, r.messages, "names that start with claude use the Anthropic format, all others the Chat Completions format")

	// Copilot only knows a Claude model by a name that starts with claude.
	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"anthropic":"https://gw/a"}},"models":{"allow":["claude-x","acme"]}`)
	assert.Contains(t, r.messages, "does not recognize acme as a Claude model")
	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"anthropic":"https://gw/a"}},"models":{"allow":["claude-x"]}`)
	assert.NotContains(t, r.messages, "recognize")

	// The token helper works in the Anthropic format too.
	const helper = `,"credential":{"mode":"helper"}`
	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"anthropic":"https://gw/llm/call/c/"}},"models":{"default":"claude-x"}`+helper)
	assert.Equal(t, object{
		"name": "tyk-anthropic", "type": "anthropic", "baseUrl": "https://gw/llm/call/c",
		"apiKeyCommand": `tyk-ai token --agent copilot --studio "https://studio.example.com"`,
	}, one(r))
	assert.Contains(t, r.messages, claudeByHelper)
	assert.Contains(t, r.warnings["gateway.base_urls.anthropic"], emit.WarnRequires, "the Portal shows it first")
	r = mustCompile(t, emit.Machine, `"gateway":{"base_urls":{"anthropic":"https://gw/llm/call/c"}}`+helper)
	assert.Contains(t, r.messages, claudeByHelper, "the admin does not see the user's settings")
	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"anthropic":"https://gw/llm/call/c"}},"credential":{"mode":"static"}`)
	assert.NotContains(t, r.messages, claudeByHelper)

	r = mustCompile(t, emit.User, `"gateway":{"base_urls":{"openai":"https://gw/ai/c/v1"}},"models":{"default":"claude-x"}`+helper)
	assert.Equal(t, []any{object{"id": "claude-x", "provider": "tyk-chat", "maxOutputTokens": 32000.0}}, r.files[ProvidersFile]["models"])

	_, err := compile(t, emit.User, gw+`,"headers":{"project":true}`, func(in *emit.Input) { in.Project = "Ä" })
	assert.ErrorContains(t, err, "cannot be sent in a header")
}

// Nothing locks the gateway for Copilot, so the administrator confirms it.
func TestLockedGateway(t *testing.T) {
	const field emit.Field = "gateway.base_urls.openai_responses"
	gateway := func(enforcement string) string {
		return `"gateway":{"enforcement":"` + enforcement + `","base_urls":{"openai_responses":"https://gw/v1"}}`
	}
	assert.Contains(t, mustCompile(t, emit.Machine, gateway("lock")).warnings[field], emit.WarnExposes)
	assert.NotContains(t, mustCompile(t, emit.Machine, gateway("default")).warnings[field], emit.WarnExposes)
	assert.NotContains(t, mustCompile(t, emit.User, gateway("lock")).warnings[field], emit.WarnExposes)
	assert.NotContains(t, mustCompile(t, emit.Machine, `"mcp":{"deny":[{"name":"a"}]}`).warnings, field)
}

// A managed default that is not in the user's providers.json stops the client.
func TestManagedModel(t *testing.T) {
	r := mustCompile(t, emit.Machine, gw+`,"models":{"default":"m"}`)
	assert.Empty(t, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["models.default"])
	r = mustCompile(t, emit.Machine, `"models":{"default":"m"}`)
	assert.Equal(t, object{"model": "m"}, r.files[ManagedFile])
}

func TestMCP(t *testing.T) {
	lists := func(policy string) (allow, deny any, r result) {
		r = mustCompile(t, emit.Machine, `"mcp":{`+policy+`}`)
		return r.files[ManagedFile]["allowedMcpServers"], r.files[ManagedFile]["deniedMcpServers"], r
	}
	allow, deny, _ := lists(`"allow":[]`)
	assert.Equal(t, []any{}, allow)
	assert.Nil(t, deny)

	allow, _, r := lists(`"allow":[{"name":"a","url":"https://*.example.com/mcp"},{"command":["npx","b"]},{"url":"https://a/${X}"},{"command":["${X}"]}]`)
	assert.Equal(t, []any{object{"serverUrl": "https://*.example.com/mcp"}, object{"serverCommand": []any{"npx", "b"}}}, allow, "one key each")
	assert.Contains(t, r.warnings["mcp.allow"], emit.WarnPartial)
	assert.Contains(t, r.warnings["mcp.allow"], emit.WarnNotEnforced)

	_, deny, _ = lists(`"deny":[{"name":"claude.ai Slack"},{"url":"https://*.evil.com/mcp"}]`)
	assert.Equal(t, []any{
		object{"serverName": "claude.ai Slack"}, object{"serverUrl": "https://*.evil.com/mcp"}, object{"serverUrl": "https://*/*.evil.com/mcp"},
	}, deny)

	const github = 1 // GitHub's own server is in no list
	for policy, count := range map[string]int{
		`"allow":[{"name":"a"}]`:                                                github + 1,
		`"allow":[{"name":"a"},{"url":"https://b"}]`:                            github + 1,
		`"allow":[{"name":"a"},{"command":["b"]}]`:                              github + 1,
		`"allow":[{"name":"a"},{"url":"https://b"},{"command":["b"]}]`:          github,
		`"allow":[{"url":"https://b"},{"command":["b"]}],"deny":[{"name":"a"}]`: github,
	} {
		_, _, r := lists(policy)
		got := slices.DeleteFunc(r.warnings["mcp.allow"], func(c emit.WarningCode) bool { return c != emit.WarnNotEnforced })
		assert.Len(t, got, count, policy)
	}
	allow, deny, r = lists(`"mode":"log_only","allow":[{"name":"a"}],"deny":[{"name":"b"}]`)
	assert.Nil(t, allow, "nothing is enforced")
	assert.Nil(t, deny)
	assert.Equal(t, []emit.WarningCode{emit.WarnUnsupported}, r.warnings["mcp.mode"])
}

// The client puts variables of the user's environment into the URLs and commands
// of the lists, so such an entry would not match what the policy names.
func TestMCP_Variables(t *testing.T) {
	for _, entry := range []string{`{"url":"https://a/$X"}`, `{"url":"https://a/${X}/*"}`, `{"command":["npx","$X"]}`, `{"command":["npx","--a=${X}"]}`} {
		r := mustCompile(t, emit.Machine, `"mcp":{"allow":[`+entry+`,{"url":"https://b/*"}]}`)
		assert.Equal(t, []any{object{"serverUrl": "https://b/*"}}, r.files[ManagedFile]["allowedMcpServers"], entry)
		assert.Contains(t, r.warnings["mcp.allow"], emit.WarnPartial, entry)

		r = mustCompile(t, emit.Machine, `"mcp":{"deny":[`+entry+`,{"url":"https://b/*"}]}`)
		assert.Equal(t, []any{object{"serverUrl": "https://b/*"}}, r.files[ManagedFile]["deniedMcpServers"], entry)
		assert.NotEmpty(t, r.warnings["mcp.deny"], entry)
		_, err := compile(t, emit.Machine, `"mcp":{"enforcement":"lock","deny":[`+entry+`]}`)
		assert.ErrorContains(t, err, emittest.Unenforced, entry)
	}
	r := mustCompile(t, emit.Machine, `"mcp":{"deny":[{"name":"$X"}]}`)
	assert.Equal(t, []any{object{"serverName": "$X"}}, r.files[ManagedFile]["deniedMcpServers"], "a name is taken as it is")
}

func TestAnyPath(t *testing.T) {
	for pattern, want := range map[string][]string{
		"https://a.com/*":      {"https://a.com/*"},
		"https://*":            {"https://*"},
		"https://*/*":          {"https://*/*"},
		"https://*.a.com/*":    {"https://*.a.com/*", "https://*/*.a.com/*"},
		"https://a.*.b.*/mcp":  {"https://a.*.b.*/mcp", "https://a.*/*.b.*/mcp", "https://a.*.b.*/*/mcp"},
		"https://a.com/*/x/*y": {"https://a.com/*/x/*y"},
	} {
		assert.Equal(t, want, anyPath(pattern), pattern)
	}
}

func TestRequiredServers(t *testing.T) {
	r := mustCompile(t, emit.User, `"mcp":{"deny":[{"name":"bad"}],"required":[
		{"name":"a","url":"https://a/mcp"},{"name":"b","command":["b","-x"]},{"name":"c","command":["c"]},{"name":"bad","command":["d"]},{"name":"e","command":["e","$HOME"]}]}`)
	assert.Equal(t, map[string]object{MCPFile: {"mcpServers": object{
		"a": object{"type": "http", "url": "https://a/mcp", "tools": []any{"*"}},
		"b": object{"type": "local", "command": "b", "args": []any{"-x"}, "tools": []any{"*"}},
		"c": object{"type": "local", "command": "c", "args": []any{}, "tools": []any{"*"}},
	}}}, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnPartial, emit.WarnPartial}, r.warnings["mcp.required"])
}

func TestPermissions(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"permissions":{"deny":["shell:rm *","read:.env","mcp:a/b"]}`)
	assert.Equal(t, object{
		"permissions":                   object{"deny": []any{"Shell(rm *)", "PowerShell(rm *)", "Read(/.env)"}},
		"strictPluginOnlyCustomization": []any{"extensions"},
	}, r.files[ManagedFile])
	assert.Contains(t, r.messages, "can no longer use extensions of their own")
	assert.ElementsMatch(t, []emit.WarningCode{
		emit.WarnAlwaysLocked, emit.WarnNotEnforced, emit.WarnMayFail, emit.WarnMayFail, emit.WarnRequires, emit.WarnRequires, emit.WarnRequires,
	}, r.warnings["permissions.deny"])

	r = mustCompile(t, emit.Machine, `"permissions":{"allow":["read:**"]}`)
	assert.Contains(t, r.messages, "still asks about files outside it")

	locked := object{"disableBypassPermissionsMode": "disable", "disableAssistedPermissionsMode": true}
	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock"}`)
	assert.Equal(t, object{"permissions": locked}, r.files[ManagedFile])
	assert.Empty(t, r.warnings["permissions"])

	// No rule at all: the client keeps its own questions.
	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock","deny":["mcp:a/b"]}`)
	assert.Equal(t, object{"permissions": locked}, r.files[ManagedFile])
	assert.NotContains(t, r.warnings["permissions.deny"], emit.WarnMayFail)
}

func TestTranslate(t *testing.T) {
	for _, tc := range []struct{ rule, deny, allow string }{ // "" is left out
		{"shell:*", "Shell(*) PowerShell(*)", "Shell(*)"},
		{"shell:npm run a:*", "Shell(npm run a:**) PowerShell(npm run a:**)", "Shell(npm run a:**)"},
		{"shell:curl * | sh", "Shell(curl * | sh) PowerShell(curl * | sh)", "Shell(curl * | sh)"},
		{`shell:del C:\*`, `Shell(del C:\*) PowerShell(del C:\*)`, `Shell(del C:\*)`}, // measured with 1.0.129: it takes a backslash as it is
		{"shell:echo (a) *b", "Shell(echo *a* *b) PowerShell(echo *a* *b)", ""},
		{"shell:(*)", "", ""},
		{"read:**", "Read(**)", "Read(/**)"},
		{"read:**/.env", "Read(**/.env)", "Read(/**/.env)"},
		{"read:src/*.go", "Read(/src/*.go)", "Read(/src/*.go)"},
		{"read:/etc/**", "Read(//etc/**)", "Read(//etc/**)"},
		{"read:/**/id_rsa", "Read(//**/id_rsa)", "Read(//**/id_rsa)"},
		{"read:~", "Read(~)", "Read(~)"},
		{"write:~/.ssh/**", "Edit(~/.ssh/**)", "Edit(~/.ssh/**)"},
		{"write:a (1)/b", "Edit(/a *1*/b)", ""},
	} {
		r, err := permission.Parse(tc.rule)
		require.NoError(t, err)
		for want, allow := range map[string]bool{"d" + tc.deny: false, "a" + tc.allow: true} {
			got, problem := translate(r, allow)
			assert.Equal(t, want[1:], strings.Join(got, " "), "%s allow=%v", tc.rule, allow)
			if got == nil || strings.ContainsAny(tc.rule, "()") {
				assert.NotEmpty(t, problem, tc.rule)
			} else {
				assert.Empty(t, problem, tc.rule)
			}
		}
	}
}

func TestTelemetry(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"telemetry":{"enabled":true,"endpoint":"http://otel.example.com"}`)
	assert.Equal(t, object{"enabled": true, "endpoint": "http://otel.example.com", "protocol": "http/protobuf", "lockCaptureContent": true}, r.files[ManagedFile]["telemetry"])
	assert.Contains(t, r.warnings["telemetry.endpoint"], emit.WarnMayFail)
	r = mustCompile(t, emit.Machine, `"telemetry":{"enabled":false}`)
	assert.Equal(t, object{"enabled": false}, r.files[ManagedFile]["telemetry"])
	assert.Empty(t, mustCompile(t, emit.User, `"telemetry":{"enabled":true}`).files)
}

func TestSandbox(t *testing.T) {
	box := func(d emit.Delivery, sandbox string) any {
		file := ManagedFile
		if d == emit.User {
			file = SettingsFile
		}
		return mustCompile(t, d, `"sandbox":{`+sandbox+`}`).files[file]["sandbox"]
	}
	assert.Equal(t, object{"enabled": true}, box(emit.Machine, `"mode":"workspace_write"`))
	assert.Equal(t, object{"enabled": true, "failIfUnavailable": true, "allowBypass": false}, box(emit.Machine, `"enforcement":"lock","mode":"workspace_write"`))
	assert.Nil(t, box(emit.Machine, `"mode":"off"`))
	// An empty list of hosts would allow all of them.
	for _, d := range []emit.Delivery{emit.Machine, emit.User} {
		assert.Equal(t, object{"enabled": true, "userPolicy": object{"network": object{"allowOutbound": false, "allowLocalNetwork": false}}}, box(d, `"mode":"workspace_write","network":{"allow":[]}`))
		assert.Equal(t, object{"enabled": true, "userPolicy": object{"network": object{"allowedHosts": []any{"a.com"}, "blockedHosts": []any{"b.com"}}}},
			box(d, `"mode":"workspace_write","network":{"allow":["a.com"],"deny":["b.com"]}`))
	}
}

// With this setting, Copilot refuses a gateway's models.
func TestNoLoginPin(t *testing.T) {
	r := mustCompile(t, emit.Machine, `"credential":{"enforcement":"lock","mode":"helper"},"mcp":{"enforcement":"lock","allow":[]}`)
	assert.False(t, slices.ContainsFunc(r.raw, func(f emit.File) bool { return strings.Contains(f.Content, "forceLogin") }))
}

// The user's own settings lock nothing.
func TestUserHasNoLocks(t *testing.T) {
	r := mustCompile(t, emit.User, gw+`,"credential":{"enforcement":"lock","mode":"helper"},"models":{"enforcement":"lock","default":"m"},
		"sandbox":{"enforcement":"lock","mode":"workspace_write"},"permissions":{"enforcement":"lock","deny":["shell:a"]},"mcp":{"enforcement":"lock","allow":[]}`)
	assert.Equal(t, object{"model": "tyk/m", "sandbox": object{"enabled": true}}, r.files[SettingsFile])
	for _, f := range []emit.Field{"permissions.deny", "mcp.allow"} {
		assert.Contains(t, r.warnings[f], emit.WarnNotEnforced, f)
	}
}
