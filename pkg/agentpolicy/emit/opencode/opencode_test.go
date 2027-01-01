package opencode

import (
	"encoding/json"
	"fmt"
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

const (
	signIn = "https://studio.example.com/x/opencode"
	gw     = `"gateway":{"enforcement":"lock","base_urls":{"openai_responses":"https://gw/v1"}}`
)

type object = map[string]any

type result struct {
	files    map[string]object
	warnings map[emit.Field][]emit.WarningCode
	messages string
}

func compile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) (result, error) {
	t.Helper()
	if sections != "" {
		sections = "," + sections
	}
	p, err := agentpolicy.Parse([]byte(`{"schema_version":1` + sections + `}`))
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
	out := result{files: map[string]object{}, warnings: map[emit.Field][]emit.WarningCode{}}
	for _, f := range res.Files {
		var m object
		require.NoError(t, json.Unmarshal([]byte(f.Content), &m), f.Name)
		assert.Equal(t, schemaURL, m["$schema"])
		out.files[f.Name] = m
	}
	for _, w := range res.Warnings {
		out.warnings[w.Field] = append(out.warnings[w.Field], w.Code)
		out.messages += w.Message + "\n"
	}
	return out, nil
}

func input(d emit.Delivery) emit.Input {
	return emit.Input{
		AgentType: AgentType, Delivery: d, Versions: Emitter{}.Versions(), Project: "ACME",
		AgentSlug: models.AgentTypeSlug(AgentType), StudioURL: "https://studio.example.com", SignInURL: signIn,
	}
}

func mustCompile(t *testing.T, d emit.Delivery, sections string, change ...func(*emit.Input)) result {
	t.Helper()
	r, err := compile(t, d, sections, change...)
	require.NoError(t, err)
	return r
}

func (r result) provider(id string) object {
	all, _ := r.files[SettingsFile]["providers"].(object)
	p, _ := all[id].(object)
	return p
}

// rules lists the policies or permissions of a file as "effect action resource".
func (r result) rules(file, key string) []string {
	out := []string{}
	list, _ := r.files[file][key].([]any)
	for _, e := range list {
		m := e.(object)
		out = append(out, m["effect"].(string)+" "+m["action"].(string)+" "+m["resource"].(string))
	}
	return out
}

// The copied constants are Studio's own.
func TestConstants(t *testing.T) {
	assert.Equal(t, models.AgentTypeOpenCode, AgentType)
	assert.Equal(t, models.SignInScope, signInScope)
	assert.Equal(t, models.SignInClientID(AgentType), models.AgentTypeSlug(AgentType), "the client id is the slug")
	assert.Equal(t, projects.HeaderProject, headerProject)
}

func TestCredentialModes(t *testing.T) {
	identity := func(mode string) (any, result) {
		r := mustCompile(t, emit.Machine, gw+`,"credential":{"mode":"`+mode+`"}`)
		all, _ := r.files[SettingsFile]["identities"].(object)
		return all[IdentityID], r
	}
	got, r := identity("helper")
	assert.Equal(t, object{
		"type": "command", "name": providerName,
		"command": []any{"tyk-ai", "token", "--agent", "opencode", "--studio", "https://studio.example.com"},
	}, got)
	assert.Equal(t, IdentityID, r.provider("tyk")["identity"])
	for _, mode := range []string{"gateway_login", "oauth"} {
		got, r = identity(mode)
		assert.Equal(t, []emit.WarningCode{emit.WarnExposes}, r.warnings["credential.mode"])
		assert.Equal(t, object{"type": "oidc", "name": providerName, "issuer": signIn, "client_id": "opencode", "scope": "llm"}, got)
	}
	got, r = identity("static")
	assert.Nil(t, got)
	assert.Equal(t, []any{StaticKeyEnv}, r.provider("tyk")["env"])
	assert.ElementsMatch(t, []emit.WarningCode{emit.WarnExposes, emit.WarnRequires}, r.warnings["credential.mode"])

	// Without the gateway there is nowhere to send a credential.
	r = mustCompile(t, emit.Machine, `"credential":{"mode":"helper"},"models":{"default":"m"},"headers":{"project":true,"agent_type":true}`)
	assert.Empty(t, r.files)
	for _, f := range []emit.Field{"credential.mode", "models.default", "headers.project", "headers.agent_type"} {
		assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings[f], f)
	}
}

func TestSignInURL(t *testing.T) {
	for url, ok := range map[string]bool{
		signIn: true, signIn + "/": true, "https://a.example.com/studio/x/opencode": true,
		"": false, "http://studio.example.com/x/opencode": false, "https://studio.example.com": false,
		"https://studio.example.com/x/codex": false, "https://u:secret@studio.example.com/x/opencode": false,
		signIn + "?a=b": false, "http://localhost:8080/x/opencode": false, "https://studio.example.com/opencode": false,
	} {
		_, err := compile(t, emit.Machine, gw+`,"credential":{"mode":"oauth"}`, func(in *emit.Input) { in.SignInURL = url })
		if ok {
			assert.NoError(t, err, url)
			continue
		}
		require.Error(t, err, url)
		assert.NotContains(t, err.Error(), "secret")
	}
}

// Every wire format that the matrix says is written has a provider.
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

// A policy whose gateway only has an address that OpenCode cannot use is like
// one without a gateway, unless the gateway is locked.
func TestNoUsableGateway(t *testing.T) {
	const rest = `,"credential":{"mode":"helper"},"headers":{"project":true},"models":{"allow":["m"],"default":"m"}`
	r := mustCompile(t, emit.Machine, `"gateway":{"base_urls":{"google_ai":"https://gw/g"}}`+rest)
	assert.NotContains(t, r.files, SettingsFile, "no other setting looks like a gateway")
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["credential.mode"])
	assert.Equal(t, []emit.WarningCode{emit.WarnUnsupported}, r.warnings["gateway.base_urls.google_ai"])
	_, err := compile(t, emit.Machine, `"gateway":{"enforcement":"lock","base_urls":{"google_ai":"https://gw/g"}}`+rest)
	assert.ErrorContains(t, err, "has no base URL in a format that OpenCode uses")
}

// A lock on the gateway blocks other providers. It never passes for a lock
// on the gateway's address or credential.
func TestGatewayIsNotLockable(t *testing.T) {
	const field = "gateway.base_urls.openai_responses"
	const section = `"credential":{"enforcement":"lock","mode":"helper"},"headers":{"enforcement":"lock","project":true},"models":{"allow":["m"]}`
	for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
		r := mustCompile(t, d, gw+","+section)
		assert.Equal(t, []string{"deny provider.use *", "allow provider.use tyk"}, r.rules(SettingsFile, "policies"), d)
		for _, f := range []emit.Field{field, "credential.mode"} {
			assert.ElementsMatch(t, []emit.WarningCode{emit.WarnExposes, emit.WarnNotLockable}, r.warnings[f], "%s %s", d, f)
		}
		assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["headers.project"], d)
		assert.Contains(t, r.messages, exposedGateway)
		assert.Contains(t, r.messages, exposedCredential)

		r = mustCompile(t, d, `"gateway":{"base_urls":{"openai_responses":"https://gw/v1"}},`+section)
		assert.Empty(t, r.rules(SettingsFile, "policies"), d)
		assert.Equal(t, []emit.WarningCode{emit.WarnExposes}, r.warnings[field], d)
		assert.Contains(t, r.messages, exposedGateway, "%s: also where nothing is locked", d)
		assert.Contains(t, r.messages, exposedCredential, d)
	}
}

func TestProviders(t *testing.T) {
	const all = `"gateway":{"enforcement":"lock","base_urls":{"anthropic":"https://gw/a/","openai":"https://gw/o/v1","openai_responses":"https://gw/r/v1/"}}`
	r := mustCompile(t, emit.Machine, all+`,"credential":{"mode":"helper"},"models":{"allow":["claude-x","gpt-x"],"default":"claude-x"}`)
	assert.Equal(t, object{"baseURL": "https://gw/a/v1"}, r.provider("tyk-anthropic")["settings"])
	assert.Equal(t, object{"baseURL": "https://gw/o/v1"}, r.provider("tyk-chat")["settings"])
	assert.Equal(t, object{"baseURL": "https://gw/r/v1", "transport": "http"}, r.provider("tyk")["settings"])
	assert.Equal(t, object{"claude-x": object{}}, r.provider("tyk-anthropic")["models"])
	assert.Equal(t, object{"gpt-x": object{}}, r.provider("tyk")["models"])
	assert.Equal(t, "tyk-anthropic/claude-x", r.files[SettingsFile]["model"])
	assert.Equal(t, []string{"deny provider.use *", "allow provider.use tyk", "allow provider.use tyk-chat", "allow provider.use tyk-anthropic"}, r.rules(SettingsFile, "policies"))
	assert.Contains(t, r.warnings["models.allow"], emit.WarnPartial)
	for _, p := range providers {
		assert.NotContains(t, r.provider(p.id), "discovery")
	}

	// What is said about the choice of a format is what is done.
	const responses, chat, anthropic = `"openai_responses":"https://gw/r"`, `"openai":"https://gw/o"`, `"anthropic":"https://gw/a"`
	for _, c := range []struct{ urls, claude, other, message string }{
		{responses + "," + chat + "," + anthropic, "tyk-anthropic", "tyk", "claude use the Anthropic format, all others the OpenAI Responses format."},
		{chat + "," + anthropic, "tyk-anthropic", "tyk-chat", "claude use the Anthropic format, all others the Chat Completions format."},
		{responses + "," + chat, "tyk", "tyk", "every model uses the OpenAI Responses format."},
		{anthropic, "tyk-anthropic", "tyk-anthropic", ""},
	} {
		for model, id := range map[string]string{"claude-x": c.claude, "gpt-x": c.other} {
			for field, body := range map[emit.Field]string{"models.default": `"default":"` + model + `"`, "models.allow": `"allow":["` + model + `"],"default":"` + model + `"`} {
				r := mustCompile(t, emit.Machine, `"gateway":{"base_urls":{`+c.urls+`}},"models":{`+body+`}`)
				assert.Equal(t, id+"/"+model, r.files[SettingsFile]["model"], c.urls)
				assert.Contains(t, r.provider(id)["models"], model, c.urls)
				assert.Equal(t, c.message != "", strings.Contains(r.messages, "which wire format"), "%s %s", c.urls, body)
				if c.message != "" {
					assert.Contains(t, r.messages, c.message)
					assert.Contains(t, r.warnings[field], emit.WarnPartial, c.urls)
				}
			}
		}
	}

	// Without a list the gateway is asked, and the default is offered anyway.
	r = mustCompile(t, emit.Machine, gw+`,"credential":{"mode":"helper"},"models":{"default":"claude-x"}`)
	assert.Equal(t, object{"format": "openai"}, r.provider("tyk")["discovery"])
	assert.Equal(t, object{"claude-x": object{}}, r.provider("tyk")["models"], "the only provider")
	assert.Equal(t, "tyk/claude-x", r.files[SettingsFile]["model"])
	assert.Contains(t, r.messages, "at https://gw/v1/models.")

	r = mustCompile(t, emit.Machine, gw+`,"models":{"allow":["a#b"],"default":"a#b"}`)
	assert.NotContains(t, r.files[SettingsFile], "model")
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["models.default"])
	assert.Contains(t, r.messages, "sends the gateway no credential")
}

func TestHeaders(t *testing.T) {
	const headers = `,"headers":{"project":true,"agent_type":true}`
	r := mustCompile(t, emit.Machine, gw+headers)
	assert.Equal(t, object{"X-Tyk-Project": "ACME", "X-Tyk-Agent-Type": "opencode"}, r.provider("tyk")["headers"])
	r = mustCompile(t, emit.Machine, gw+headers, func(in *emit.Input) { in.Project = "" })
	assert.Equal(t, object{"X-Tyk-Agent-Type": "opencode"}, r.provider("tyk")["headers"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["headers.project"])
	_, err := compile(t, emit.Machine, gw+headers, func(in *emit.Input) { in.Project = "a\nb" })
	assert.Error(t, err)
}

// OpenCode replaces its variables wherever they are.
func TestPlaceholders(t *testing.T) {
	for _, sections := range []string{
		`"mcp":{"required":[{"name":"a","command":["x","{file:~/.ssh/id}"]}]}`,
		gw + `,"models":{"allow":["{identity:tyk}"]}`,
	} {
		for _, d := range []emit.Delivery{emit.Machine, emit.Served, emit.User} {
			_, err := compile(t, d, sections)
			assert.ErrorContains(t, err, "would replace", "%s %s", d, sections)
		}
	}

	// Whatever type a list or an object has.
	for _, v := range []any{
		"{env:A}", []string{"a", "{env:A}"}, []any{"{env:A}"}, map[string]any{"a": []any{"{env:A}"}}, map[string]string{"{env:A}": "b"},
		settings{"a": []settings{{"b": map[string][]string{"c": {"{env:A}"}}}}}, struct{ A string }{"{env:A}"},
	} {
		text, err := placeholder(v)
		assert.NoError(t, err)
		assert.Equal(t, "{env:A}", text, "%#v", v)
	}
	text, err := placeholder(settings{"a": []any{"{x}", 1, nil}})
	assert.NoError(t, err)
	assert.Empty(t, text)
	_, err = placeholder(settings{"a": func() {}})
	assert.Error(t, err, "a type that cannot be checked")

	// A permission rule is left out, and the rest stays. Locked, it is refused.
	const deny = `"permissions":{"enforcement":"%s","deny":["shell:echo {env:HOME}","shell:cat {file:x}","shell:echo {x}"]}`
	r := mustCompile(t, emit.Machine, fmt.Sprintf(deny, "default"))
	_, err = compile(t, emit.Machine, fmt.Sprintf(deny, "lock"))
	for _, rule := range []string{"shell:echo {env:HOME}", "shell:cat {file:x}"} {
		assert.Contains(t, r.messages, rule+" is left out")
		assert.ErrorContains(t, err, "permissions.deny: "+rule+" is left out")
	}
	assert.Equal(t, []string{"deny shell echo {x}"}, r.rules(SettingsFile, "permissions"))
}

// The provider is on the machine, and what is served cannot be locked: it is
// gone when the user signs out.
func TestServed(t *testing.T) {
	r := mustCompile(t, emit.Served, gw+`,"credential":{"mode":"helper"},"models":{"allow":["m"],"default":"m"},"permissions":{"enforcement":"lock","deny":["shell:rm *"]},"mcp":{"enforcement":"lock","allow":[]}`)
	assert.Equal(t, object{
		"$schema": schemaURL, "model": "tyk/m",
		"policies": []any{
			object{"action": "mcp.use", "resource": "*", "effect": "deny"},
			object{"action": "tool.use", "resource": "shell:rm *", "effect": "deny"},
		},
	}, r.files[ServedSettingsFile])
	assert.Equal(t, []string{"deny provider.use *", "allow provider.use tyk"}, r.rules(SettingsFile, "policies"))
	assert.NotNil(t, r.provider("tyk"))
	assert.NotContains(t, r.files[SettingsFile], "model")
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnRequires}, r.warnings[""], "the sign-in and the plugins")
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnNotLockable}, r.warnings["permissions.deny"])
	assert.Equal(t, []emit.WarningCode{emit.WarnNotLockable}, r.warnings["mcp.allow"])
	assert.Empty(t, mustCompile(t, emit.Served, "").files)
}

func TestManifest(t *testing.T) {
	const settingsURL = "https://studio.example.com/x/opencode/settings"
	got, err := Manifest(input(emit.Served), settingsURL)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"auth": {"command": ["tyk-ai","token","--agent","opencode","--studio","https://studio.example.com"], "env": "TYK_AI_TOKEN"},
		"remote_config": {"url": "`+settingsURL+`", "headers": {"Authorization": "Bearer {env:TYK_AI_TOKEN}"}}
	}`, string(got))
	for studio, url := range map[string]string{"http://localhost:8080": "http://localhost:8080/x", "https://example.com/studio/": "https://example.com/studio/x"} {
		in := input(emit.Served)
		in.StudioURL = studio
		_, err = Manifest(in, url)
		assert.NoError(t, err, url)
		_, err = Manifest(in, settingsURL)
		assert.Error(t, err, "not on %s", studio)
	}
	for _, bad := range []string{
		"", "/settings", "http://studio.example.com/x", "https://u:p@studio.example.com/x", "https://studio.example.com",
		"https://studio.example.com.evil.example/x", "https://studio.example.com@evil.example/x", "https://studio.example.com/../x",
		settingsURL + "?t=1", settingsURL + "?", settingsURL + "#a", settingsURL + "#",
		"https://studio.example.com/{env:HOME}", "https://studio.example.com/%7Benv:HOME%7D",
	} {
		_, err = Manifest(input(emit.Served), bad)
		assert.Error(t, err, bad)
	}
	_, err = Manifest(emit.Input{}, settingsURL)
	assert.Error(t, err)
}

func TestMCP(t *testing.T) {
	section := func(d emit.Delivery, s string) (result, []string) {
		r := mustCompile(t, d, `"mcp":{"enforcement":"lock",`+s+`}`)
		return r, r.rules(SettingsFile, "policies")
	}
	r, rules := section(emit.Machine, `"allow":[]`)
	assert.Equal(t, []string{"deny mcp.use *", "deny plugin.use *"}, rules)
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"": {emit.WarnRequires}}, r.warnings, "the plugins")

	r, rules = section(emit.Machine, `"allow":[{"name":"wiki"},{"name":"a"},{"name":"bad"},{"url":"https://x/mcp"},{"url":"https://b.corp/*"}],
		"deny":[{"name":"bad"},{"url":"https://evil*"}],
		"required":[{"name":"a","command":["run","a"]},{"name":"b","url":"https://b.corp/mcp"},{"name":"e","url":"https://evil/mcp"}]`)
	assert.Equal(t, []string{
		"deny mcp.use *", "allow mcp.use wiki", "allow mcp.use bad", "allow mcp.use a", "allow mcp.use b", "deny mcp.use bad", "deny plugin.use *",
	}, rules)
	assert.Equal(t, object{"servers": object{
		"a": object{"type": "local", "command": []any{"run", "a"}},
		"b": object{"type": "remote", "url": "https://b.corp/mcp"},
	}}, r.files[SettingsFile]["mcp"])
	assert.Contains(t, r.messages, "The server wiki is allowed with any URL or command")
	assert.NotContains(t, r.messages, "The server a is allowed", "the policy's own definition wins")
	assert.Contains(t, r.messages, "The URL https://x/mcp is left out")
	assert.NotContains(t, r.messages, "https://b.corp/*", "covered by b")
	assert.Contains(t, r.messages, "The server e is left out")
	assert.Contains(t, r.messages, "The URL https://evil* is only denied for the servers")
	r, _ = section(emit.User, `"allow":[{"name":"a"}],"required":[{"name":"a","command":["run"]}]`)
	assert.Contains(t, r.messages, "The server a is allowed with any URL or command", "the user can replace it")

	r, rules = section(emit.Machine, `"deny":[{"name":"bad"}]`)
	assert.Equal(t, []string{"deny mcp.use bad", "deny plugin.use *"}, rules)
	assert.Contains(t, r.messages, "under another name")
	r, _ = section(emit.Machine, `"deny":[{"command":["x"]}]`)
	assert.Empty(t, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotEnforced}, r.warnings["mcp.deny"])
	r, _ = section(emit.Machine, `"allow":[],"deny":[{"command":["x"]}]`)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["mcp.deny"], "the user can add no server")
	// The user can set up a server of that name themselves, but not where the
	// policy is on the machine.
	for d, code := range map[emit.Delivery]emit.WarningCode{emit.Machine: emit.WarnNotWritten, emit.Served: emit.WarnNotEnforced} {
		for _, allow := range []string{`[]`, `[{"name":"wiki"}]`, `[{"url":"https://wiki.corp/*"}]`} {
			r, _ = section(d, `"allow":`+allow+`,"required":[{"name":"wiki","url":"https://wiki.corp/mcp"}],"deny":[{"url":"https://evil/*"}]`)
			assert.Contains(t, r.warnings["mcp.deny"], code, "%s %s", d, allow)
		}
	}

	r = mustCompile(t, emit.Machine, `"mcp":{"enforcement":"lock"}`)
	assert.Empty(t, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["mcp"])
	r = mustCompile(t, emit.Machine, `"mcp":{"allow":[]}`)
	assert.Equal(t, map[emit.Field][]emit.WarningCode{"": {emit.WarnRequires}, "mcp.allow": {emit.WarnAlwaysLocked}}, r.warnings, "the plugins")
}

func TestPermissions(t *testing.T) {
	const lists = `"allow":["shell:make *","read:docs/**"],"ask":["shell:git push *","mcp:jira.eu/delete_*"],"deny":["shell:rm *","read:**/.env","write:/etc/**"]`
	r := mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock",`+lists+`}`)
	assert.Equal(t, []string{
		"deny experimental.tool.auto shell:git push *", "deny experimental.tool.auto jira_eu_delete_*:*",
		"deny tool.use shell:rm *", "deny tool.use read:.env", "deny tool.use read:*/.env", "deny tool.use edit:/etc/*", "deny tool.use edit:/etc",
		"deny plugin.use *",
	}, r.rules(SettingsFile, "policies"))
	assert.Equal(t, []string{"allow shell make *", "allow read docs/*", "allow read docs"}, r.rules(SettingsFile, "permissions"))
	assert.Contains(t, r.warnings["permissions.allow"], emit.WarnNotLockable)
	assert.Equal(t, []emit.WarningCode{emit.WarnPartial, emit.WarnRequires, emit.WarnPartial}, r.warnings["permissions.ask"], "the dot, the text of a command, and joined names")
	assert.Contains(t, r.messages, "mcp:jira.eu/delete_* applies to more than it says.")
	assert.Contains(t, r.messages, "starts with jira_")
	assert.Equal(t, []emit.WarningCode{emit.WarnPartial}, mustCompile(t, emit.Machine, `"permissions":{"allow":["mcp:jira/*"]}`).warnings["permissions.allow"])
	assert.Equal(t, []emit.WarningCode{emit.WarnRequires, emit.WarnNotEnforced, emit.WarnRequires}, r.warnings["permissions.deny"], "commands, file tools only, and where it starts")

	// The last match wins, so the order is from the weakest to the strongest.
	r = mustCompile(t, emit.Machine, `"permissions":{`+lists+`}`)
	assert.Empty(t, r.rules(SettingsFile, "policies"))
	assert.Equal(t, []string{
		"allow shell make *", "allow read docs/*", "allow read docs",
		"ask shell git push *", "ask jira_eu_delete_* *",
		"deny shell rm *", "deny read .env", "deny read */.env", "deny edit /etc/*", "deny edit /etc",
	}, r.rules(SettingsFile, "permissions"))

	r = mustCompile(t, emit.Machine, `"permissions":{"enforcement":"lock"}`)
	assert.Empty(t, r.files)
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten}, r.warnings["permissions"])

	// A rule that matches more is written, unless it allows.
	r = mustCompile(t, emit.Machine, `"permissions":{"allow":["read:src/*.go","shell:ls ?","mcp:jira.eu/get"],"deny":["read:src/*.go","shell:ls ?"]}`)
	assert.Equal(t, []string{"deny read src/*.go", "deny shell ls ?"}, r.rules(SettingsFile, "permissions"))
	assert.Equal(t, []emit.WarningCode{emit.WarnNotWritten, emit.WarnNotWritten, emit.WarnNotWritten}, r.warnings["permissions.allow"])
	assert.Contains(t, r.messages, "read:src/*.go applies to more than it says.")

	// The names of a server and its tool can make up one of OpenCode's own.
	const own = `["mcp:external/directory","mcp:external/*","mcp:generate/image","mcp:opencode/*","mcp:open.code/x"]`
	r = mustCompile(t, emit.Machine, `"permissions":{"allow":`+own+`}`)
	assert.Empty(t, r.files, "an allow rule never allows OpenCode's own tool")
	assert.Contains(t, r.messages, "mcp:external/directory is left out: in OpenCode it would allow more. It also matches OpenCode's own external_directory.")
	r = mustCompile(t, emit.Machine, `"permissions":{"deny":`+own+`}`)
	assert.Contains(t, r.rules(SettingsFile, "permissions"), "deny external_* *")
	assert.Contains(t, r.messages, "mcp:external/* applies to more than it says. It also matches OpenCode's own external_directory.")
	assert.Contains(t, r.messages, "It also matches OpenCode's own opencode_list_mcp_resources and opencode_read_mcp_resource.")

	// So can those of another server. An allow rule is only left out if the
	// policy has that server.
	const pair = `{"name":"jira","url":"https://a"},{"name":"jira_admin","url":"https://b"}`
	const both = "It also matches tools of the server jira_admin."
	none := []string{}
	for _, c := range []struct {
		sections string
		rules    []string
		message  string
	}{
		{`"permissions":{"allow":["mcp:jira/*"]}`, []string{"allow jira_* *"}, ""},
		{`"mcp":{"required":[` + pair + `]},"permissions":{"allow":["mcp:jira/*"]}`, none, "would allow more. " + both},
		{`"mcp":{"allow":[{"name":"jira"},{"name":"jira.admin"}]},"permissions":{"allow":["mcp:jira/*"]}`, none, "the server jira.admin."},
		{`"mcp":{"deny":[{"name":"jira_admin"}]},"permissions":{"allow":["mcp:jira/*"]}`, []string{"allow jira_* *"}, ""},
		{`"permissions":{"allow":["mcp:jira/*"],"deny":["mcp:jira_admin/drop"]}`, []string{"deny jira_admin_drop *"}, "would allow more. " + both},
		{`"permissions":{"allow":["mcp:jira/*","mcp:jira_admin/*"]}`, []string{"allow jira_* *", "allow jira_admin_* *"}, ""},
		{`"mcp":{"required":[` + pair + `]},"permissions":{"allow":["mcp:jira/get"]}`, []string{"allow jira_get *"}, ""},
		{`"mcp":{"required":[` + pair + `]},"permissions":{"allow":["mcp:jira/admin_x"]}`, none, "would allow more. " + both},
		{`"mcp":{"required":[` + pair + `]},"permissions":{"allow":["mcp:jira_admin/x"]}`, none, "the server jira."},
		{`"permissions":{"allow":["mcp:jira_admin/*","shell:ls"],"deny":["mcp:jira/*"]}`, []string{"allow shell ls", "deny jira_* *"}, "mcp:jira/* applies to more than it says. " + both},
		// a__ is how the names of a_'s tools start, and no whole one.
		{`"mcp":{"required":[{"name":"a","url":"https://a"},{"name":"a_","url":"https://b"}]},"permissions":{"allow":["mcp:a/_"]}`, []string{"allow a__ *"}, ""},
		{`"permissions":{"allow":["mcp:*/foo"]}`, none, "also matches x_foo."},
		{`"permissions":{"ask":["mcp:*/foo"]}`, []string{"ask *_foo *"}, "also matches x_foo."},
	} {
		r := mustCompile(t, emit.Machine, c.sections)
		assert.Equal(t, c.rules, r.rules(SettingsFile, "permissions"), c.sections)
		if c.message != "" {
			assert.Contains(t, r.messages, c.message, c.sections)
		} else {
			assert.NotContains(t, r.messages, "It also matches", c.sections)
		}
	}
}

// A policy can have thousands of rules, and each is compared with every
// server that the policy names. Comparing them one by one takes minutes.
func TestManyMCPRules(t *testing.T) {
	const n = 4500
	var allow, deny []string
	for i := range n {
		allow = append(allow, fmt.Sprintf(`"mcp:s%d/*"`, i))
		deny = append(deny, fmt.Sprintf(`"mcp:s%d/drop"`, i))
	}
	r := mustCompile(t, emit.Machine, `"permissions":{"allow":[`+strings.Join(allow, ",")+`],"deny":[`+strings.Join(deny, ",")+`]}`)
	assert.Len(t, r.rules(SettingsFile, "permissions"), 2*n)
}

// Compile refuses these before they get here. A mistake there must not turn
// into settings without the rule or the credential.
func TestRefusesUnchecked(t *testing.T) {
	section := agentpolicy.Section{Enforcement: agentpolicy.Lock}
	for want, p := range map[string]agentpolicy.Policy{
		"nope": {Permissions: &agentpolicy.Permissions{Section: section, Deny: []string{"nope"}}},
		"magic": {
			Gateway:    &agentpolicy.Gateway{Section: section, BaseURLs: map[string]string{"openai": "https://gw"}},
			Credential: &agentpolicy.Credential{Section: section, Mode: "magic"},
		},
	} {
		in := input(emit.Machine)
		in.Policy = &p
		assert.ErrorContains(t, Emitter{}.Emit(in, &emit.Output{}), want)
	}
}

// A lock on MCP servers or permissions in the machine's file blocks plugins.
// Otherwise they stay, with a warning if something is locked, or if OpenCode
// takes it so.
func TestPlugins(t *testing.T) {
	const deny = "deny plugin.use *"
	const blocked, open = "block every OpenCode plugin", "do not block OpenCode plugins"
	const listed = "a plugin can add tools that are not in the list"
	for _, c := range []struct {
		delivery emit.Delivery
		sections string
		message  string
	}{
		{emit.Machine, `"permissions":{"enforcement":"lock","deny":["shell:rm *"]}`, blocked},
		{emit.Machine, `"permissions":{"enforcement":"lock","ask":["shell:rm *"]}`, blocked},
		{emit.Machine, `"mcp":{"enforcement":"lock","deny":[{"name":"a"}]}`, blocked},
		{emit.Machine, `"permissions":{"enforcement":"lock","allow":["shell:rm *"]}`, open}, // no lock is written
		{emit.Machine, gw, ""},
		{emit.User, `"permissions":{"enforcement":"lock","deny":["shell:rm *"]}`, open},
		{emit.Served, `"mcp":{"enforcement":"lock","allow":[]}`, open},
		{emit.User, `"mcp":{"enforcement":"lock","allow":[]}`, open},
		{emit.Machine, `"mcp":{"allow":[]},"permissions":{"deny":["shell:rm *"]}`, listed},
		{emit.Machine, `"mcp":{"deny":[{"name":"a"}]}`, listed},
		{emit.Machine, `"mcp":{"allow":[]},"permissions":{"enforcement":"lock","deny":["shell:rm *"]}`, blocked},
		{emit.Machine, `"mcp":{"deny":[{"command":["x"]}]}`, ""}, // no list is written
		{emit.Served, `"mcp":{"allow":[]}`, ""},
		{emit.User, `"mcp":{"allow":[]}`, ""},
		{emit.Machine, `"permissions":{"deny":["shell:rm *"]}`, ""},
	} {
		r := mustCompile(t, c.delivery, c.sections)
		rules := append(r.rules(SettingsFile, "policies"), r.rules(ServedSettingsFile, "policies")...)
		if c.message == blocked {
			assert.Contains(t, rules, deny, c.sections)
		} else {
			assert.NotContains(t, rules, deny, c.sections)
		}
		for _, m := range []string{blocked, open, listed} {
			assert.Equal(t, m == c.message, strings.Contains(r.messages, m), "%s %s: %s", c.delivery, c.sections, m)
		}
	}
}

func TestTranslate(t *testing.T) {
	for _, c := range []struct {
		rule      string
		asPolicy  bool
		resources []string // nil: left out
		wider     bool
	}{
		{"read:**/.env", true, []string{".env", "*/.env"}, false},
		{"read:**/*.pem", true, []string{"*.pem", "*/*.pem"}, false},
		{"read:**/id_*", true, []string{"id_*", "*/id_*"}, true},
		{"read:*.go", true, []string{"*.go"}, true},
		{"read:**", true, []string{"*"}, false},
		{"read:*/**", true, []string{"*"}, false},
		{"read:a/*/**", true, []string{"a/*/*", "a/*"}, true},
		{"read:/*/**", true, []string{"/*/*", "/*"}, true},
		{"read:**/secrets/**", true, []string{"secrets/*", "secrets", "*/secrets/*", "*/secrets"}, false},
		{"read:a/**/b", true, []string{"a/b", "a/*/b"}, false},
		{"read:a/**/**/b", true, []string{"a/b", "a/*/b"}, false},
		{"read:a/a", true, []string{"a/a"}, false},
		{"read:/**", true, []string{"/*"}, false},
		{"read:~/.ssh/**", true, []string{".ssh/*", ".ssh", "*/.ssh/*", "*/.ssh"}, true},
		{"read:~/.ssh/**", false, []string{"~/.ssh/*", "~/.ssh"}, false},
		{"read:~/**/a", true, []string{"a", "*/a", "*/*/a"}, true},
		{"read:~/**", true, nil, false},
		{"read:~/*/**", true, nil, false},
		{"read:~/**", false, []string{"~/*", "~"}, false},
		{"read:~", true, nil, false},
		{"read:a/**/b/**/c/**/d/**", true, nil, false},
		{"shell:curl * | sh", true, nil, false},
		{"mcp:*/delete_*", true, []string{"*"}, true},
		{"mcp:*/foo", false, []string{"*"}, true},
		{"mcp:*/*foo", false, []string{"*"}, false},
		{"mcp:*/*a_b", false, []string{"*"}, true},
		{"mcp:*/*foo*", false, []string{"*"}, true},
		{"mcp:*/*a*b", false, []string{"*"}, true},
		{"mcp:jira_eu/get", true, []string{"*"}, false},
		{"mcp:jira.eu/get", true, []string{"*"}, true},
		{"mcp:jira/get.x", false, []string{"*"}, true},
		{"mcp:*/*", true, nil, false},
		{"mcp:*/directory", true, nil, false},
		// OpenCode's own tools
		{"mcp:external/directory", true, []string{"*"}, true},
		{"mcp:external/*", false, []string{"*"}, true},
		{"mcp:external/files", false, []string{"*"}, false},
		{"mcp:generate/image", false, []string{"*"}, true},
		{"mcp:opencode/*", true, []string{"*"}, true},
	} {
		r, err := permission.Parse(c.rule)
		require.NoError(t, err)
		got, problem := translate(r, c.asPolicy)
		assert.Equal(t, c.resources, got.resources, c.rule)
		assert.Equal(t, c.resources == nil, problem != "", c.rule)
		assert.Equal(t, c.wider, got.wider != "", c.rule)
	}
}

// OpenCode has no sandbox. That only matters if the policy wants one.
func TestNoSandbox(t *testing.T) {
	for mode, code := range map[string]emit.WarningCode{"workspace_write": emit.WarnNotEnforced, "off": emit.WarnUnsupported} {
		r := mustCompile(t, emit.Machine, `"sandbox":{"mode":"`+mode+`"}`)
		assert.Equal(t, []emit.WarningCode{code}, r.warnings["sandbox.mode"], mode)
	}
}

func TestEmptyLists(t *testing.T) {
	emittest.EmptyLists(t, registry(t), input(emit.Machine), input(emit.Served), input(emit.User))
}

// Every field is in the settings or in a warning, and so is a lock.
func TestWritten(t *testing.T) {
	emittest.Written(t, registry(t), emittest.Exceptions{Refusals: []string{"no base URL in a format that OpenCode uses", emittest.Unenforced}}, []emit.Input{input(emit.Machine), input(emit.Served), input(emit.User)}...)
}
